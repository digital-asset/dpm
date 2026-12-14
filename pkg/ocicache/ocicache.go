// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ocicache

import (
	"os"
	"strings"

	"daml.com/x/assistant/pkg/ocicache/cache"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content/oci"
)

// KeepLayersEnvVar, when set to 1 or true, makes installs keep the raw OCI blobs in cache/oci-layout
// in addition to the extracted files under cache/components and cache/dars.
const KeepLayersEnvVar = "DPM_KEEP_OCI_LAYERS"

// KeepLayers reports whether installs should keep a raw copy of the pulled OCI blobs.
// By default they don't: the extracted files are the only copy dpm uses.
func KeepLayers() bool {
	switch strings.ToLower(os.Getenv(KeepLayersEnvVar)) {
	case "1", "true":
		return true
	}
	return false
}

// InstallTarget is the source to pull from when installing a component, dar or SDK.
// Unless KeepLayers() is true it returns src untouched, so nothing is written to the oci-layout cache and each
// artifact exists on disk only once (extracted).
func InstallTarget(src oras.ReadOnlyTarget, ociLayoutCache string) (oras.ReadOnlyTarget, error) {
	if !KeepLayers() {
		return src, nil
	}
	return CachedTarget(src, ociLayoutCache)
}

// CachedTarget always caches the blobs it fetches in the oci-layout at ociLayoutCache.
// Use it where the blob cache is the point, e.g. for sdk-bundle creation and promotion.
func CachedTarget(src oras.ReadOnlyTarget, ociLayoutCache string) (oras.ReadOnlyTarget, error) {
	ociStore, err := oci.New(ociLayoutCache)
	if err != nil {
		return nil, err
	}
	return cache.New(src, ociStore), nil
}
