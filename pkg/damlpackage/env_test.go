// Copyright (c) 2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package damlpackage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadEnvironmentExpansion(t *testing.T) {
	t.Setenv("DPM_TEST_SDK", "3.4.11")
	t.Setenv("DPM_TEST_EMPTY", "")
	filename := filepath.Join(t.TempDir(), "daml.yaml")
	contents := []byte("sdk-version: ${DPM_TEST_EMPTY}$DPM_TEST_SDK\ndependencies: []\n")
	require.NoError(t, os.WriteFile(filename, contents, 0600))
	got, err := Read(filename)
	require.NoError(t, err)
	require.Equal(t, "3.4.11", got.SdkVersion)
	after, err := os.ReadFile(filename)
	require.NoError(t, err)
	require.Equal(t, contents, after)

	t.Setenv("DPM_TEST_MISSING", "")
	require.NoError(t, os.Unsetenv("DPM_TEST_MISSING"))
	_, err = ReadFromContents([]byte("sdk-version: ${DPM_TEST_MISSING}\n"), filename)
	require.EqualError(t, err, "environment variables used in daml.yaml are not set: [DPM_TEST_MISSING]")
}
