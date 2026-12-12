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
			cmd.SetArgs([]string{"--show-components", tag})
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
		{"--show-components"},
		{"--show-components", "1.2.3", "2.3.4"},
		{"--show-components", "1.2.3", "--all"},
		{"--show-components", "1.2.3", "--active"},
		{"--show-components", "1.2.3", "--output", "table"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			cmd := Cmd(nil) // Invalid input must fail before accessing configuration or the network.
			cmd.SetArgs(args)
			require.Error(t, cmd.Execute())
		})
	}
}
