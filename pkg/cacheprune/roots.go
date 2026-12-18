// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cacheprune

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/cacheindex"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/multipackage"
	"daml.com/x/assistant/pkg/sdkmanifest"
	"daml.com/x/assistant/pkg/utils"
	"github.com/samber/lo"
	"oras.land/oras-go/v2/registry"
)

// Mode selects what Run removes. See Options for the meaning of each field.
type Mode struct {
	OciLayers  bool
	Components bool
	Dars       bool
	All        bool
	DryRun     bool
}

// Run prunes the cache of config, holding the install lock so it can't race with `dpm install`.
func Run(ctx context.Context, config *assistantconfig.Config, mode Mode) (*Result, error) {
	var res *Result
	err := utils.WithInstallLock(ctx, config.InstallLocalFilePath, func() error {
		var keep []string
		var err error
		if mode.All {
			// only dpm itself survives; every SDK manifest is removed, so no component is referenced
			keep, err = dpmBinaryDirs(config)
		} else {
			keep, err = KeepPaths(config)
		}
		if err != nil {
			return err
		}

		res, err = Prune(Options{
			CachePath:  config.CachePath,
			KeepPaths:  keep,
			OciLayers:  mode.OciLayers,
			Components: mode.Components,
			Dars:       mode.Dars,
			All:        mode.All,
			DryRun:     mode.DryRun,
		})
		if err != nil {
			return err
		}
		if res.Deleted {
			return reconcileIndex(config)
		}
		return nil
	})
	return res, err
}

// PruneSdkComponents removes the components that `removed` (an SDK whose manifest has just been deleted)
// referenced and that no remaining installed SDK references. It deliberately leaves other cached content
// alone, since components installed for projects (daml.yaml) aren't tracked by any SDK manifest.
// Components used by the project in the current working directory are kept too, since they share
// cache/components/<name>/<version> with the SDK's. Other projects can restore theirs with `dpm install`.
func PruneSdkComponents(ctx context.Context, config *assistantconfig.Config, removed *sdkmanifest.SdkManifest) (*Result, error) {
	var res *Result
	err := utils.WithInstallLock(ctx, config.InstallLocalFilePath, func() error {
		keep, err := KeepPaths(config)
		if err != nil {
			return err
		}
		projectKeep, err := projectKeepPaths(config)
		if err != nil {
			return err
		}
		keep = append(keep, projectKeep...)
		keepSet := lo.SliceToMap(keep, func(k string) (string, struct{}) { return k, struct{}{} })

		comps := lo.Values(removed.Spec.Components)
		if removed.Spec.Assistant != nil {
			comps = append(comps, removed.Spec.Assistant)
		}
		var candidates []string
		for _, c := range comps {
			dirs, err := componentDirs(config, c)
			if err != nil {
				return err
			}
			for _, d := range dirs {
kept := false
				for k := range keepSet {
					if k == d || strings.HasPrefix(d, k+string(filepath.Separator)) {
						kept = true
						break
					}
				}
				if !kept {
				}
			}
		}

		res, err = RemoveDirs(config.CachePath, lo.Uniq(candidates), KindComponent)
		if err != nil {
			return err
		}
		return reconcileIndex(config)
	})
	return res, err
}

// projectKeepPaths returns the component dirs referenced by the daml.yaml and multi-package.yaml
// (including all of its packages) found from the current working directory.
func projectKeepPaths(config *assistantconfig.Config) ([]string, error) {
	var comps []*sdkmanifest.Component
	addPackage := func(path string) error {
		pkg, err := damlpackage.Read(path)
		if err != nil {
			return fmt.Errorf("not removing components, because project file %q can't be read: %w", path, err)
		}
		comps = append(comps, lo.Values(pkg.Components)...)
		return nil
	}

	multiPath, hasMulti, err := assistantconfig.GetMultiPackageAbsolutePath()
	if err != nil {
		return nil, err
	}
	if hasMulti {
		multi, err := multipackage.Read(multiPath)
		if err != nil {
			return nil, fmt.Errorf("not removing components, because project file %q can't be read: %w", multiPath, err)
		}
		comps = append(comps, lo.Values(multi.Components)...)
		for _, p := range multi.AbsolutePackages() {
			if err := addPackage(filepath.Join(p, assistantconfig.DamlPackageFilename)); err != nil {
				return nil, err
			}
		}
	}
	pkgPath, hasPkg, err := assistantconfig.GetDamlPackageAbsolutePath()
	if err != nil {
		return nil, err
	}
	if hasPkg {
		if err := addPackage(pkgPath); err != nil {
			return nil, err
		}
	}

	var dirs []string
	for _, c := range comps {
		d, err := componentKeepDirs(config, c)
		if err != nil {
			return nil, fmt.Errorf("not removing components: %w", err)
		}
		dirs = append(dirs, d...)
	}
	return dirs, nil
}

// KeepPaths returns the component dirs that must survive a prune: every component referenced by
// an installed SDK manifest (of any edition), and the dpm binary in use.
// It fails, rather than guessing, if an installed SDK manifest can't be read.
func KeepPaths(config *assistantconfig.Config) ([]string, error) {
	keep, err := dpmBinaryDirs(config)
	if err != nil {
		return nil, err
	}

	for _, edition := range []sdkmanifest.Edition{sdkmanifest.OpenSource, sdkmanifest.Enterprise, sdkmanifest.Private} {
		dir := filepath.Join(config.InstalledSdkManifestsPath, edition.String())
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			manifest, err := sdkmanifest.ReadSdkManifest(p)
			if err != nil {
				return nil, fmt.Errorf("not pruning, because installed sdk manifest %q can't be read: %w", p, err)
			}
			comps := lo.Values(manifest.Spec.Components)
			if manifest.Spec.Assistant != nil {
				comps = append(comps, manifest.Spec.Assistant)
			}
			for _, c := range comps {
				dirs, err := componentKeepDirs(config, c)
				if err != nil {
					return nil, fmt.Errorf("not pruning, because installed sdk manifest %q: %w", p, err)
				}
				keep = append(keep, dirs...)
			}
		}
	}
	return lo.Uniq(keep), nil
}

// componentDirs mirrors where the assembler installs a component (see Assembler.handleOCI / installUriComp / legacyUriComponentLookup).
// It fails, rather than guessing, if the component's location can't be determined.
func componentDirs(config *assistantconfig.Config, comp *sdkmanifest.Component) ([]string, error) {
	dirs, _, err := componentPaths(config, comp)
	return dirs, err
}

// componentKeepDirs is like componentDirs, but also returns the dirs to conservatively retain when a
// component's exact version dir can't be determined (a digest uri with no cache-index entry).
// In that case every cached version of the component is kept.
func componentKeepDirs(config *assistantconfig.Config, comp *sdkmanifest.Component) ([]string, error) {
	dirs, orphan, err := componentPaths(config, comp)
	return append(dirs, orphan...), err
}

func componentPaths(config *assistantconfig.Config, comp *sdkmanifest.Component) (dirs, orphanKeep []string, err error) {
	base := filepath.Join(config.CachePath, "components")
	dir := func(name, tag string) string {
		return filepath.Join(base, utils.UrlToFilePath(name), tag)
	}

	switch {
	case comp.LocalPath != nil:
		return nil, nil, nil
	case comp.Uri != nil:
		ref, err := registry.ParseReference(strings.TrimPrefix(*comp.Uri, "oci://"))
		if err != nil {
			return nil, nil, fmt.Errorf("component %q has an invalid uri %q: %w", comp.Name, *comp.Uri, err)
		}
		if d, err := ref.Digest(); err == nil {
			_, version, ok, err := config.CacheIndex.Get(d.String())
			if err != nil {
				return nil, nil, fmt.Errorf("component %q: reading cache index: %w", comp.Name, err)
			}
			if !ok {
				// the manifest still references it but the index doesn't know which version dir that is
				return nil, []string{dir(comp.Name, "")}, nil
			}
			return []string{dir(comp.Name, version)}, nil, nil
		}
		// legacy uri without a digest
		return []string{dir(ref.Registry+"/"+ref.Repository, ref.Reference)}, nil, nil
	case comp.Version != nil:
		return []string{dir(comp.Name, comp.Version.Value().String())}, nil, nil
	}
	return nil, nil, nil
}

// dpmBinaryDirs returns the cache/components/dpm/<version> dir(s) of the dpm that's running and of the
// one ~/.dpm/bin/dpm points to, so that pruning never deletes the binary out from under the user.
func dpmBinaryDirs(config *assistantconfig.Config) ([]string, error) {
	var bins []string
	if exe, err := os.Executable(); err == nil {
		bins = append(bins, exe)
	}
	if linked, ok := linkedDpmBinary(config); ok {
		bins = append(bins, linked)
	}

	cacheReal, err := filepath.EvalSymlinks(config.CachePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var dirs []string
	for _, b := range bins {
		realPath, err := filepath.EvalSymlinks(b)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(cacheReal, filepath.Dir(realPath))
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue // e.g. a locally built dpm outside the cache
		}
		dirs = append(dirs, filepath.Join(config.CachePath, rel))
	}
	return lo.Uniq(dirs), nil
}

// linkedDpmBinary resolves ~/.dpm/bin/dpm, which is a symlink on unix and a dpm.cmd wrapper on windows
func linkedDpmBinary(config *assistantconfig.Config) (string, bool) {
	binDir := filepath.Join(config.DamlHomePath, "bin")
	if runtime.GOOS != "windows" {
		return filepath.Join(binDir, "dpm"), true
	}
	f, err := os.Open(filepath.Join(binDir, "dpm.cmd"))
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	// the wrapper's last line is: <absolute path to dpm.exe> %*
	var target string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); strings.HasSuffix(line, " %*") {
			target = strings.TrimSuffix(line, " %*")
		}
	}
	return target, target != ""
}

// reconcileIndex drops cache-index entries whose component dir no longer exists
func reconcileIndex(config *assistantconfig.Config) error {
	return config.CacheIndex.Retain(func(_ string, c cacheindex.CacheIndexComponent) bool {
		p := filepath.Join(config.CachePath, "components", utils.UrlToFilePath(c.Name), c.Version)
		_, err := os.Stat(p)
		return err == nil
	})
}
