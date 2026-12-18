// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package cacheprune removes content from the dpm cache directory (~/.dpm/cache) that is no longer needed.
//
// This file is the filesystem-only core: it knows the cache layout but nothing about SDK manifests.
// Callers (see roots.go) compute which component directories must survive and pass them in as KeepPaths.
package cacheprune

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	ociLayoutDir   = "oci-layout"
	componentsDir  = "components"
	darsDir        = "dars"
	gitDir         = "git"
	sdkDir         = "sdk"
	cacheIndexFile = "index.json"

	emptyOciIndex = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`
)

// Kind describes what a removed entry was.
type Kind string

const (
	KindOciLayers Kind = "oci-layers"
	KindComponent Kind = "component"
	KindDar       Kind = "dar"
	KindSdk       Kind = "sdk-manifest"
	KindOther     Kind = "other"
)

type Options struct {
	// CachePath is the absolute path of the dpm cache dir (assistantconfig.Config.CachePath)
	CachePath string

	// KeepPaths are absolute paths, inside CachePath, that must never be removed.
	// Typically the component dirs of installed SDKs and of the running dpm binary.
	KeepPaths []string

	// OciLayers removes the raw OCI blobs from cache/oci-layout.
	// Safe: they are only a download cache, the extracted copies live under cache/components and cache/dars.
	OciLayers bool
	// Components removes cache/components entries that aren't covered by KeepPaths.
	Components bool
	// Dars removes cached dars (cache/dars and cache/git). They are restored by `dpm install`.
	Dars bool
	// All removes everything in the cache except what KeepPaths covers (this includes installed SDK manifests).
	// It implies OciLayers, Components and Dars.
	All bool

	DryRun bool
}

type Entry struct {
	Path string
	Kind Kind
	Size int64
}

type Result struct {
	Removed []Entry
	// whether the entries were actually deleted (false for a dry run)
	Deleted bool
}

func (r *Result) BytesFreed() int64 {
	var n int64
	for _, e := range r.Removed {
		n += e.Size
	}
	return n
}

// Prune removes cache content according to opts.
func Prune(opts Options) (*Result, error) {
	cache, err := cleanAbs(opts.CachePath)
	if err != nil {
		return nil, fmt.Errorf("invalid cache path: %w", err)
	}
	keep := make([]string, 0, len(opts.KeepPaths))
	for _, k := range opts.KeepPaths {
		k, err := cleanAbs(k)
		if err != nil {
			return nil, fmt.Errorf("invalid keep path: %w", err)
		}
		if !within(cache, k) {
			return nil, fmt.Errorf("keep path %q is outside the cache %q", k, cache)
		}
		keep = append(keep, k)
	}

	p := &pruner{cache: cache, keep: keep, dryRun: opts.DryRun, res: &Result{Deleted: !opts.DryRun}}

	if opts.All {
		opts.OciLayers, opts.Components, opts.Dars = true, true, true
	}

	if opts.OciLayers {
		if err := p.pruneOciLayers(); err != nil {
			return nil, err
		}
	}
	if opts.Components {
		if err := p.pruneTree(filepath.Join(cache, componentsDir), KindComponent); err != nil {
			return nil, err
		}
	}
	if opts.Dars {
		for _, d := range []string{darsDir, gitDir} {
			if err := p.pruneTree(filepath.Join(cache, d), KindDar); err != nil {
				return nil, err
			}
		}
	}
	if opts.All {
		if err := p.pruneAllRemaining(); err != nil {
			return nil, err
		}
	}

	sort.Slice(p.res.Removed, func(i, j int) bool { return p.res.Removed[i].Path < p.res.Removed[j].Path })
	return p.res, nil
}

// RemoveDirs deletes exactly the given dirs, each of which must be inside the cache. Missing dirs are skipped.
func RemoveDirs(cachePath string, dirs []string, kind Kind) (*Result, error) {
	cache, err := cleanAbs(cachePath)
	if err != nil {
		return nil, fmt.Errorf("invalid cache path: %w", err)
	}
	p := &pruner{cache: cache, res: &Result{Deleted: true}}
	for _, d := range dirs {
		d, err := cleanAbs(d)
		if err != nil {
			return nil, err
		}
		if _, err := os.Lstat(d); os.IsNotExist(err) {
			continue
		}
		if err := p.remove(d, kind); err != nil {
			return nil, err
		}
	}
	sort.Slice(p.res.Removed, func(i, j int) bool { return p.res.Removed[i].Path < p.res.Removed[j].Path })
	return p.res, nil
}

type pruner struct {
	cache  string
	keep   []string
	dryRun bool
	res    *Result
}

// pruneTree deletes everything under root except the keep paths and the dirs leading to them.
// This works regardless of how deep component dirs are nested (cache/components/<url path>/<version>).
func (p *pruner) pruneTree(root string, kind Kind) error {
	entries, err := p.readDir(root)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(root, e.Name())
		switch {
		case p.isKept(path):
			continue
		case p.hasKeptDescendant(path) && e.Type()&fs.ModeSymlink == 0 && e.IsDir():
			if err := p.pruneTree(path, kind); err != nil {
				return err
			}
		default:
			if err := p.remove(path, kind); err != nil {
				return err
			}
		}
	}
	return nil
}

// pruneOciLayers empties cache/oci-layout/blobs but leaves the layout valid (oci-layout marker + index.json),
// so that the oras oci.Store used by the puller keeps working.
func (p *pruner) pruneOciLayers() error {
	layout := filepath.Join(p.cache, ociLayoutDir)
	blobs := filepath.Join(layout, "blobs")
	algs, err := p.readDir(blobs) // e.g. blobs/sha256
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, alg := range algs {
		algPath := filepath.Join(blobs, alg.Name())
		if !alg.IsDir() {
			if err := p.remove(algPath, KindOciLayers); err != nil {
				return err
			}
			continue
		}
		layers, err := p.readDir(algPath)
		if err != nil {
			return err
		}
		for _, l := range layers {
			if err := p.remove(filepath.Join(algPath, l.Name()), KindOciLayers); err != nil {
				return err
			}
		}
	}
	if p.dryRun {
		return nil
	}
	// nothing in dpm tags the layout, but make sure no tag can dangle now that the blobs are gone
	if _, err := os.Stat(filepath.Join(layout, cacheIndexFile)); err == nil {
		if err := os.WriteFile(filepath.Join(layout, cacheIndexFile), []byte(emptyOciIndex), 0o644); err != nil {
			return err
		}
	}
	return os.MkdirAll(filepath.Join(blobs, "sha256"), 0o755)
}

// pruneAllRemaining handles the rest of the cache root for All:
// installed-SDK manifests (edition dirs are kept), and any unknown top-level entries.
// cache/index.json and cache/oci-layout are left in place (the caller reconciles index.json).
func (p *pruner) pruneAllRemaining() error {
	entries, err := p.readDir(p.cache)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(p.cache, e.Name())
		switch e.Name() {
		case ociLayoutDir, cacheIndexFile, componentsDir, darsDir, gitDir:
			continue // handled above, or must stay
		case sdkDir:
			editions, err := p.readDir(path)
			if err != nil {
				return err
			}
			for _, ed := range editions {
				if ed.Name() == ".lock" {
					continue
				}
				edPath := filepath.Join(path, ed.Name())
				if !ed.IsDir() {
					if err := p.remove(edPath, KindSdk); err != nil {
						return err
					}
					continue
				}
				manifests, err := p.readDir(edPath)
				if err != nil {
					return err
				}
				for _, m := range manifests {
					if err := p.remove(filepath.Join(edPath, m.Name()), KindSdk); err != nil {
						return err
					}
				}
			}
		default:
			if p.isKept(path) {
				continue
			}
			if p.hasKeptDescendant(path) && e.IsDir() {
				if err := p.pruneTree(path, KindOther); err != nil {
					return err
				}
				continue
			}
			if err := p.remove(path, KindOther); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *pruner) remove(path string, kind Kind) error {
	if !within(p.cache, path) || path == p.cache {
		return fmt.Errorf("refusing to remove %q: not inside the cache %q", path, p.cache)
	}
	if err := p.checkParentInsideCache(path); err != nil {
		return err
	}
	size, err := sizeOf(path)
	if err != nil {
		return err
	}
	p.res.Removed = append(p.res.Removed, Entry{Path: path, Kind: kind, Size: size})
	if p.dryRun {
		return nil
	}
	return os.RemoveAll(path)
}

func (p *pruner) isKept(path string) bool {
	for _, k := range p.keep {
		if k == path {
			return true
		}
	}
	return false
}

func (p *pruner) hasKeptDescendant(path string) bool {
	prefix := path + string(filepath.Separator)
	for _, k := range p.keep {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func cleanAbs(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not an absolute path", path)
	}
	return filepath.Clean(path), nil
}

func within(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// sizeOf sums regular-file sizes below path without following symlinks.
func sizeOf(path string) (int64, error) {
	var total int64
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// checkParentInsideCache ensures path's parent resolves (through any symlinked ancestors) to a location
// inside the real cache dir. path itself may be a symlink: removing it only unlinks it.
func (p *pruner) checkParentInsideCache(path string) error {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if os.IsNotExist(err) {
		return nil // nothing to remove through a missing parent
	} else if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(p.cache)
	if err != nil {
		return err
	}
	if !within(root, parent) {
		return fmt.Errorf("refusing to remove %q: parent resolves outside the cache", path)
	}
	return nil
}

// readDir lists dir only if it is a real directory inside the cache. It refuses symlinks
// (including symlinked ancestors), so pruning can never enumerate or delete outside the cache.
func (p *pruner) readDir(dir string) ([]os.DirEntry, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err // callers keep their os.IsNotExist handling
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return nil, fmt.Errorf("refusing to prune %q: not a regular directory (symlink?)", dir)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(p.cache)
	if err != nil {
		return nil, err
	}
	if !within(root, resolved) {
		return nil, fmt.Errorf("refusing to prune %q: resolves outside the cache", dir)
	}
	return os.ReadDir(dir)
}
