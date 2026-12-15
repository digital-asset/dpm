// Copyright (c) 2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package utils_test

import (
	"os"
	"testing"

	"daml.com/x/assistant/pkg/utils"
	"github.com/stretchr/testify/require"
)

func TestExpandEnv(t *testing.T) {
	t.Setenv("DPM_TEST_VALUE", "path with spaces")
	t.Setenv("DPM_TEST_EMPTY", "")
	t.Setenv("DPM_TEST_NESTED", "${DPM_TEST_VALUE}")
	t.Setenv("DPM_TEST_MISSING", "")
	require.NoError(t, os.Unsetenv("DPM_TEST_MISSING"))
	for _, tc := range []struct{ name, input, want, errorText string }{
		{"literal", "sdk-version: 3.4.11", "sdk-version: 3.4.11", ""},
		{"both forms", "$DPM_TEST_VALUE/${DPM_TEST_VALUE}", "path with spaces/path with spaces", ""},
		{"empty", "before${DPM_TEST_EMPTY}after", "beforeafter", ""},
		{"not recursive", "$DPM_TEST_NESTED", "${DPM_TEST_VALUE}", ""},
		{"unset", "$DPM_TEST_MISSING", "", "[DPM_TEST_MISSING]"},
		{"repeated unset", "$DPM_TEST_MISSING/${DPM_TEST_MISSING}", "", "[DPM_TEST_MISSING DPM_TEST_MISSING]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := []byte(tc.input)
			got, err := utils.ExpandEnv(input, "example.yaml")
			if tc.errorText != "" {
				require.EqualError(t, err, "environment variables used in example.yaml are not set: "+tc.errorText)
				require.Empty(t, got)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.want, string(got))
			}
			require.Equal(t, tc.input, string(input))
		})
	}
}
