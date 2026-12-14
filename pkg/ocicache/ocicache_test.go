// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ocicache

import (
	"testing"

	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content/memory"
)

func TestInstallTarget_DoesNotCacheByDefault(t *testing.T) {
	t.Setenv(KeepLayersEnvVar, "")
	var src oras.ReadOnlyTarget = memory.New()

	got, err := InstallTarget(src, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got != src {
		t.Fatal("expected the source to be returned unwrapped")
	}
}

func TestInstallTarget_CachesWhenOptedIn(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE"} {
		t.Run(v, func(t *testing.T) {
			t.Setenv(KeepLayersEnvVar, v)
			var src oras.ReadOnlyTarget = memory.New()

			got, err := InstallTarget(src, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if got == src {
				t.Fatal("expected the source to be wrapped with the oci-layout cache")
			}
		})
	}
}
