// Copyright (c) 2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versions

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/sdkmanifest"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/stretchr/testify/require"
	"oras.land/oras-go/v2"
)

func TestShowComponentsWithoutInstalling(t *testing.T) {
	_, reg := testutil.StartRegistry(t)
	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	// Publish only the manifest. Component binaries deliberately do not exist.
	manifest := filepath.Join(t.TempDir(), "sdk.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte(`apiVersion: digitalasset.com/v1
kind: SdkManifest
spec:
  version: 1.2.3
  edition: open-source
  components:
    damlc:
      version: 4.5.6
    custom:
      uri: oci://example.com/custom:stable
  assistant:
    version: 1.0.0
`), 0600))
	testutil.PushAssembly(t, testutil.Context(t), sdkmanifest.OpenSource, reg, "1.2.3", manifest)
	for _, tag := range []string{"1.2.3", "latest"} {
		t.Run(tag, func(t *testing.T) {
			cmd := Cmd(config)
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetArgs([]string{"--show-components", tag, "-o", "json"})
			require.NoError(t, cmd.Execute())
			var result sdkComponents
			require.NoError(t, json.Unmarshal(out.Bytes(), &result))
			require.Equal(t, "1.2.3", result.SDKVersion)
			require.Equal(t, "4.5.6", result.Components["damlc"].Version)
			require.Equal(t, "1.0.0", result.Components["dpm"].Version)
			require.Equal(t, "oci://example.com/custom:stable", *result.Components["custom"].URI)
			require.NoFileExists(t, filepath.Join(config.InstalledSdkManifestsPath, "open-source", "1.2.3.yaml"))
		})
	}

	// Resolve the active SDK from project files without an environment override
	// or installed SDK. Also exercise inheritance from a multi-package root.
	t.Setenv(assistantconfig.DpmSdkVersionEnvVar, "")
	require.NoError(t, os.Unsetenv(assistantconfig.DpmSdkVersionEnvVar))
	for _, source := range []string{"package", "multi-package", "inherited", "package-precedence"} {
		t.Run(source, func(t *testing.T) {
			root := t.TempDir()
			cwd := root
			if source != "package" {
				parentVersion := "1.2.3"
				if source == "package-precedence" {
					parentVersion = "9.9.9"
				}
				require.NoError(t, os.WriteFile(filepath.Join(root, "multi-package.yaml"), []byte("sdk-version: "+parentVersion+"\npackages: []\n"), 0600))
			}
			if source != "multi-package" {
				if source != "package" {
					cwd = filepath.Join(root, "child")
					require.NoError(t, os.Mkdir(cwd, 0700))
				}
				version := "1.2.3"
				if source == "inherited" {
					version = ""
				}
				require.NoError(t, os.WriteFile(filepath.Join(cwd, "daml.yaml"), []byte("sdk-version: '"+version+"'\nname: test\nversion: 0.0.1\nsource: daml\ndependencies: []\n"), 0600))
			}
			t.Chdir(cwd)
			for _, args := range [][]string{{"--show-components", "-o", "json"}, {"--show-components", "active", "-o", "json"}} {
				cmd := Cmd(config)
				var out bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetArgs(args)
				require.NoError(t, cmd.Execute())
				var result sdkComponents
				require.NoError(t, json.Unmarshal(out.Bytes(), &result))
				require.Equal(t, "1.2.3", result.SDKVersion)
				require.NoFileExists(t, filepath.Join(config.InstalledSdkManifestsPath, "open-source", "1.2.3.yaml"))
			}
		})
	}
	t.Setenv(assistantconfig.DpmSdkVersionEnvVar, "1.2.3")
	for _, args := range [][]string{
		{"--show-components"}, {"--show-components", "active"},
		{"--show-components=1.2.3", "-o", "table"},
		{"--show-components", "latest", "-o", "table"},
	} {
		cmd := Cmd(config)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		require.NoError(t, cmd.Execute())
		require.Contains(t, out.String(), "SDK version: 1.2.3")
		require.Contains(t, out.String(), "4.5.6")
		require.Contains(t, out.String(), "oci://example.com/custom:stable")
	}
	t.Setenv(assistantconfig.DpmSdkVersionEnvVar, "")
	emptyCmd := Cmd(config)
	emptyCmd.SetArgs([]string{"--show-components"})
	require.ErrorIs(t, emptyCmd.Execute(), ErrNoActiveSdk)
	cmd := Cmd(config)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--show-components", "9.9.9"})
	require.Error(t, cmd.Execute())
	require.Empty(t, out.String())
	// Reject a registry artifact whose declared SDK version does not match its tag.
	testutil.PushAssembly(t, testutil.Context(t), sdkmanifest.OpenSource, reg, "2.0.0", manifest)
	cmd = Cmd(config)
	out.Reset()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--show-components", "2.0.0", "--output", "json"})
	require.ErrorContains(t, cmd.Execute(), "unexpected version")
	require.Empty(t, out.String())
}

func TestShowComponentsInvalidArguments(t *testing.T) {
	for _, args := range [][]string{
		{"--show-components", "1.2.3", "2.3.4"},
		{"--show-components", "1.2.3", "--all"},
		{"--show-components", "1.2.3", "--active"},
		{"--show-components", "1.2.3", "--output", "xml"},
		{"--show-components", "all"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			cmd := Cmd(nil) // Invalid input must fail before accessing configuration or the network.
			cmd.SetArgs(args)
			require.Error(t, cmd.Execute())
		})
	}
}

// A floating tag must inspect its own artifact, even when the immutable version
// tag points to a different, valid manifest.
func TestShowComponentsValidatesSelectedArtifact(t *testing.T) {
	manifest := filepath.Join(t.TempDir(), "sdk.yaml")
	write := func(version string) {
		require.NoError(t, os.WriteFile(manifest, []byte("apiVersion: digitalasset.com/v1\nkind: SdkManifest\nspec:\n  version: "+version+"\n  edition: open-source\n  components:\n    damlc:\n      version: 4.5.6\n"), 0600))
	}
	for _, badVersion := range []string{"9.9.9", "1.2.3+unexpected"} {
		_, reg := testutil.StartRegistry(t)
		config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
		require.NoError(t, err)
		write(badVersion)
		testutil.PushAssembly(t, testutil.Context(t), sdkmanifest.OpenSource, reg, "1.2.3", manifest)
		remote := testutil.GetRemote(reg)
		repoName, err := sdkmanifest.OpenSource.SdkManifestsRepo()
		require.NoError(t, err)
		repo, err := remote.Repo(repoName)
		require.NoError(t, err)
		badDesc, err := repo.Resolve(testutil.Context(t), "latest")
		require.NoError(t, err)
		write("1.2.3")
		_, goodReg := testutil.StartRegistry(t)
		testutil.PushAssembly(t, testutil.Context(t), sdkmanifest.OpenSource, goodReg, "1.2.3", manifest)
		goodRepo, err := testutil.GetRemote(goodReg).Repo(repoName)
		require.NoError(t, err)
		_, err = oras.Copy(testutil.Context(t), goodRepo, "1.2.3", repo, "1.2.3", oras.DefaultCopyOptions)
		require.NoError(t, err)
		t.Setenv(assistantconfig.OciRegistryEnvVar, strings.TrimPrefix(reg.URL, "http://"))
		require.NoError(t, repo.Tag(testutil.Context(t), badDesc, "latest"))
		cmd := Cmd(config)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--show-components", "latest", "-o", "json"})
		require.ErrorContains(t, cmd.Execute(), "unexpected version")
		require.Empty(t, out.String())
	}
}
