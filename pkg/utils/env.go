// Copyright (c) 2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package utils

import (
	"fmt"
	"os"
)

// ExpandEnv expands $VAR and ${VAR} references using the process environment.
// Unset variables are rejected; explicitly empty values are allowed. Source
// names the configuration file in errors. Contents are never modified in place.
func ExpandEnv(contents []byte, source string) ([]byte, error) {
	var undefinedVars []string
	out := os.Expand(string(contents), func(key string) string {
		value, ok := os.LookupEnv(key)
		if !ok {
			undefinedVars = append(undefinedVars, key)
		}
		return value
	})
	if len(undefinedVars) > 0 {
		return []byte{}, fmt.Errorf("environment variables used in %s are not set: %v", source, undefinedVars)
	}
	return []byte(out), nil
}
