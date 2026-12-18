package cacheprune

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/cacheindex"
	"daml.com/x/assistant/pkg/sdkmanifest"
)

func TestPruneSdkComponents_KeepsCurrentProjectComponents(t *testing.T) {
	home := t.TempDir()
	cache := filepath.Join(home, "cache")
	config := &assistantconfig.Config{
		CachePath:            cache,
		DamlHomePath:         home,
		InstallLocalFilePath: filepath.Join(home, "install.lock"),
		CacheIndex:           &cacheindex.CacheIndex{AbsolutePath: filepath.Join(cache, "index.json")},
	}
	write(t, filepath.Join(cache, "components", "shared", "1.0.0", "f"), "x")
	write(t, filepath.Join(cache, "components", "sdkonly", "1.0.0", "f"), "x")

	project := t.TempDir()
	write(t, filepath.Join(project, "daml.yaml"), "sdk-version: \"\"\nname: p\nversion: 1.0.0\ncomponents:\n  - shared:1.0.0\n")
	t.Setenv(assistantconfig.DamlPackageEnvVar, project)
	// t.Setenv registers the restore of the original value; then unset, since any present value counts as set
	t.Setenv(assistantconfig.DamlMultiPackageEnvVar, "")
	if err := os.Unsetenv(assistantconfig.DamlMultiPackageEnvVar); err != nil {
		t.Fatal(err)
	}

	manifest, err := sdkmanifest.ReadSdkManifest(writeManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PruneSdkComponents(context.Background(), config, manifest); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(cache, "components", "shared", "1.0.0")) {
		t.Fatal("component used by the current project was removed")
	}
	if exists(filepath.Join(cache, "components", "sdkonly", "1.0.0")) {
		t.Fatal("sdk-only component should have been removed")
	}
}

func writeManifest(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "1.0.0.yaml")
	write(t, p, `apiVersion: digitalasset.com/v1
kind: SdkManifest
metadata:
  name: x
  version: 1.0.0
spec:
  version: 1.0.0
  edition: open-source
  components:
    shared:
      version: 1.0.0
    sdkonly:
      version: 1.0.0
`)
	return p
}

func TestComponentDirs_MalformedUriIsAnError(t *testing.T) {
	config := &assistantconfig.Config{CachePath: t.TempDir()}
	uri := "oci://not a valid reference"
	if _, err := componentDirs(config, &sdkmanifest.Component{Name: "x", Uri: &uri}); err == nil {
		t.Fatal("expected error for malformed uri")
	}
}

func TestKeepPaths_RetainsComponentWithMissingIndexEntry(t *testing.T) {
	home := t.TempDir()
	cache := filepath.Join(home, "cache")
	config := &assistantconfig.Config{
		CachePath:                 cache,
		DamlHomePath:              home,
		InstalledSdkManifestsPath: filepath.Join(home, "sdk"),
		CacheIndex:                &cacheindex.CacheIndex{AbsolutePath: filepath.Join(cache, "index.json")},
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	write(t, filepath.Join(config.InstalledSdkManifestsPath, "open-source", "1.0.0.yaml"), `apiVersion: digitalasset.com/v1
kind: SdkManifest
metadata:
  name: x
spec:
  version: 1.0.0
  edition: open-source
  components:
    orphan:
      uri: oci://example.com/org/orphan@`+digest+"\n")
	write(t, filepath.Join(cache, "components", "orphan", "1.0.0", "f"), "x")
	write(t, filepath.Join(cache, "components", "other", "1.0.0", "f"), "x")

	keep, err := KeepPaths(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Prune(Options{CachePath: cache, KeepPaths: keep, Components: true}); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(cache, "components", "orphan", "1.0.0", "f")) {
		t.Fatal("component referenced by an installed sdk was pruned")
	}
	if exists(filepath.Join(cache, "components", "other")) {
		t.Fatal("unreferenced component should have been pruned")
	}
}
