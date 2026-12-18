// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cacheprune

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// builds a cache laid out like ~/.dpm/cache
func fixture(t *testing.T) string {
	t.Helper()
	c := t.TempDir()
	write(t, filepath.Join(c, "oci-layout", "oci-layout"), `{"imageLayoutVersion":"1.0.0"}`)
	write(t, filepath.Join(c, "oci-layout", "index.json"), `{"schemaVersion":2,"manifests":[{"digest":"sha256:aa"}]}`)
	write(t, filepath.Join(c, "oci-layout", "blobs", "sha256", "aa"), "blob-a")
	write(t, filepath.Join(c, "oci-layout", "blobs", "sha256", "bb"), "blob-b")
	write(t, filepath.Join(c, "components", "dpm", "1.0.0", "dpm"), "bin")
	write(t, filepath.Join(c, "components", "dpm", "0.9.0", "dpm"), "old-bin")
	write(t, filepath.Join(c, "components", "damlc", "3.4.0", "damlc"), "damlc-new")
	write(t, filepath.Join(c, "components", "damlc", "3.3.0", "damlc"), "damlc-old")
	write(t, filepath.Join(c, "components", "reg.io_5000", "org", "comp", "1.0.0", "f"), "nested")
	write(t, filepath.Join(c, "dars", "abc123", "foo.dar"), "dar")
	write(t, filepath.Join(c, "git", "github.com", "org", "repo", "ref", "x.dar"), "gitdar")
	write(t, filepath.Join(c, "sdk", "open-source", "3.4.0.yaml"), "manifest")
	write(t, filepath.Join(c, "index.json"), `{"schema":"cache-index/v1","components":{}}`)
	return c
}

func TestPrune_OciLayersOnly(t *testing.T) {
	c := fixture(t)
	res, err := Prune(Options{CachePath: c, OciLayers: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 2 {
		t.Fatalf("expected 2 blobs removed, got %+v", res.Removed)
	}
	if exists(filepath.Join(c, "oci-layout", "blobs", "sha256", "aa")) {
		t.Error("blob should be gone")
	}
	// layout stays valid and extracted content is untouched
	for _, p := range []string{"oci-layout/oci-layout", "oci-layout/index.json", "oci-layout/blobs/sha256", "components/damlc/3.4.0/damlc", "dars/abc123/foo.dar"} {
		if !exists(filepath.Join(c, filepath.FromSlash(p))) {
			t.Errorf("%s should still exist", p)
		}
	}
	b, _ := os.ReadFile(filepath.Join(c, "oci-layout", "index.json"))
	if string(b) != emptyOciIndex {
		t.Errorf("index.json should be reset, got %s", b)
	}
}

func TestPrune_ComponentsKeepsReferencedIncludingNested(t *testing.T) {
	c := fixture(t)
	keep := []string{
		filepath.Join(c, "components", "dpm", "1.0.0"),
		filepath.Join(c, "components", "damlc", "3.4.0"),
		filepath.Join(c, "components", "reg.io_5000", "org", "comp", "1.0.0"),
	}
	res, err := Prune(Options{CachePath: c, Components: true, KeepPaths: keep})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 2 {
		t.Fatalf("expected exactly the 2 stale versions removed, got %+v", res.Removed)
	}
	for _, k := range keep {
		if !exists(k) {
			t.Errorf("%s should be kept", k)
		}
	}
	for _, gone := range []string{"components/dpm/0.9.0", "components/damlc/3.3.0"} {
		if exists(filepath.Join(c, filepath.FromSlash(gone))) {
			t.Errorf("%s should be removed", gone)
		}
	}
	// dars untouched unless asked
	if !exists(filepath.Join(c, "dars", "abc123", "foo.dar")) {
		t.Error("dars must not be removed without Dars")
	}
}

func TestPrune_ComponentWithNoKeptVersionIsRemovedEntirely(t *testing.T) {
	c := fixture(t)
	_, err := Prune(Options{CachePath: c, Components: true, KeepPaths: []string{filepath.Join(c, "components", "dpm", "1.0.0")}})
	if err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(c, "components", "damlc")) || exists(filepath.Join(c, "components", "reg.io_5000")) {
		t.Error("components with no referenced version should be removed completely")
	}
}

func TestPrune_Dars(t *testing.T) {
	c := fixture(t)
	if _, err := Prune(Options{CachePath: c, Dars: true}); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(c, "dars", "abc123")) || exists(filepath.Join(c, "git", "github.com")) {
		t.Error("dars and git dars should be removed")
	}
	if !exists(filepath.Join(c, "components", "damlc", "3.4.0")) {
		t.Error("components must not be removed")
	}
}

func TestPrune_DryRunDeletesNothing(t *testing.T) {
	c := fixture(t)
	res, err := Prune(Options{CachePath: c, All: true, DryRun: true,
		KeepPaths: []string{filepath.Join(c, "components", "dpm", "1.0.0")}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted || len(res.Removed) == 0 || res.BytesFreed() == 0 {
		t.Fatalf("dry run should report but not delete: %+v", res)
	}
	for _, p := range []string{"oci-layout/blobs/sha256/aa", "components/damlc/3.3.0/damlc", "dars/abc123/foo.dar", "sdk/open-source/3.4.0.yaml"} {
		if !exists(filepath.Join(c, filepath.FromSlash(p))) {
			t.Errorf("%s was deleted in a dry run", p)
		}
	}
}

func TestPrune_AllKeepsOnlyDpm(t *testing.T) {
	c := fixture(t)
	write(t, filepath.Join(c, "something-unknown", "f"), "x")
	dpm := filepath.Join(c, "components", "dpm", "1.0.0")
	if _, err := Prune(Options{CachePath: c, All: true, KeepPaths: []string{dpm}}); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(dpm, "dpm")) {
		t.Fatal("dpm itself must survive")
	}
	for _, gone := range []string{
		"components/dpm/0.9.0", "components/damlc", "dars/abc123", "git/github.com",
		"sdk/open-source/3.4.0.yaml", "oci-layout/blobs/sha256/aa", "something-unknown",
	} {
		if exists(filepath.Join(c, filepath.FromSlash(gone))) {
			t.Errorf("%s should be removed", gone)
		}
	}
	// skeleton needed by config.EnsureDirs / oci store stays
	for _, kept := range []string{"sdk/open-source", "oci-layout/oci-layout", "oci-layout/index.json", "index.json"} {
		if !exists(filepath.Join(c, filepath.FromSlash(kept))) {
			t.Errorf("%s should remain", kept)
		}
	}
}

func TestPrune_RejectsKeepPathOutsideCache(t *testing.T) {
	c := fixture(t)
	if _, err := Prune(Options{CachePath: c, Components: true, KeepPaths: []string{filepath.Dir(c)}}); err == nil {
		t.Fatal("expected error")
	}
}

func TestPrune_RejectsRelativeCachePath(t *testing.T) {
	if _, err := Prune(Options{CachePath: "cache", All: true}); err == nil {
		t.Fatal("expected error")
	}
	if _, err := Prune(Options{CachePath: "", All: true}); err == nil {
		t.Fatal("expected error")
	}
}

func TestPrune_DoesNotFollowSymlinks(t *testing.T) {
	c := fixture(t)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "precious"), "keep me")
	if err := os.Symlink(outside, filepath.Join(c, "components", "evil")); err != nil {
		t.Skip("symlinks unsupported")
	}
	if _, err := Prune(Options{CachePath: c, Components: true}); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(outside, "precious")) {
		t.Fatal("pruning followed a symlink out of the cache")
	}
}

func TestPrune_RejectsSymlinkedRoots(t *testing.T) {
	for _, root := range []string{"components", "dars", "git"} {
		for _, opts := range []Options{{Components: true, Dars: true}, {All: true}} {
			c := t.TempDir()
			outside := t.TempDir()
			write(t, filepath.Join(outside, "precious"), "keep me")
			link := filepath.Join(c, root)
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Skip("symlinks unsupported")
			}
			opts.CachePath = c
			if _, err := Prune(opts); err == nil {
				t.Fatalf("%s: expected error for symlinked root", root)
			}
			if !exists(filepath.Join(outside, "precious")) {
				t.Fatalf("%s: pruning followed a symlinked root out of the cache", root)
			}
		}
	}
}

func TestRemoveDirs(t *testing.T) {
	c := fixture(t)
	res, err := RemoveDirs(c, []string{
		filepath.Join(c, "components", "damlc", "3.3.0"),
		filepath.Join(c, "components", "does-not", "exist"),
	}, KindComponent)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 1 {
		t.Fatalf("got %+v", res.Removed)
	}
	if exists(filepath.Join(c, "components", "damlc", "3.3.0")) || !exists(filepath.Join(c, "components", "damlc", "3.4.0")) {
		t.Error("only the requested dir should be removed")
	}
	if _, err := RemoveDirs(c, []string{filepath.Dir(c)}, KindComponent); err == nil {
		t.Error("dirs outside the cache must be refused")
	}
	if _, err := RemoveDirs(c, []string{c}, KindComponent); err == nil {
		t.Error("the cache root itself must be refused")
	}
}

func TestRemoveDirs_RejectsSymlinkedParent(t *testing.T) {
	c := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(outside, "comp", "1.0.0", "precious"), "keep me")
	if err := os.Symlink(outside, filepath.Join(c, "components")); err != nil {
		t.Skip("symlinks unsupported")
	}
	target := filepath.Join(c, "components", "comp", "1.0.0")
	if _, err := RemoveDirs(c, []string{target}, KindComponent); err == nil {
		t.Fatal("expected error for symlinked parent")
	}
	if !exists(filepath.Join(outside, "comp", "1.0.0", "precious")) {
		t.Fatal("removal followed a symlink out of the cache")
	}
}
