// Copyright (c) 2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"text/tabwriter"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/assistantconfig/assistantremote"
	"daml.com/x/assistant/pkg/oci"
	"daml.com/x/assistant/pkg/ociindex"
	"daml.com/x/assistant/pkg/ocipuller/remotepuller"
	"daml.com/x/assistant/pkg/sdkmanifest"
	"daml.com/x/assistant/pkg/simpleplatform"
	"github.com/opencontainers/go-digest"
	"github.com/spf13/cobra"
)

type componentInfo struct {
	Version   string  `json:"version,omitempty"`
	ImageTag  *string `json:"image-tag,omitempty"`
	URI       *string `json:"uri,omitempty"`
	LocalPath *string `json:"local-path,omitempty"`
}

type sdkComponents struct {
	SDKVersion string                   `json:"sdk-version"`
	Components map[string]componentInfo `json:"components"`
}

func showSdkComponents(cmd *cobra.Command, config *assistantconfig.Config, tag, output string) error {
	client, err := assistantremote.NewFromConfig(config)
	if err != nil {
		return err
	}
	edition, err := config.Edition.Get()
	if err != nil {
		return err
	}
	repo, err := config.SdkManifestsRepo()
	if err != nil {
		return err
	}
	index, indexBytes, err := ociindex.FetchIndex(cmd.Context(), client, repo, tag)
	if err != nil {
		return err
	}
	version, err := oci.VersionFromDescriptorAnnotations(index.Annotations)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "dpm-sdk-components-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// Fetch the manifest only; do not assemble the SDK or fetch its components.
	puller := remotepuller.New(config.OciLayoutCache, client)
	if _, err = puller.PullAssembly(cmd.Context(), edition, digest.FromBytes(indexBytes).String(), dir, simpleplatform.CurrentPlatform()); err != nil {
		return err
	}
	manifest, err := sdkmanifest.ReadSdkManifest(filepath.Join(dir, version.String()+".yaml"))
	if err != nil {
		return err
	}
	if *manifest.Spec.Edition != edition {
		return fmt.Errorf("pulled assembly has unexpected edition %q", manifest.Spec.Edition.String())
	}
	manifestVersion := manifest.Spec.Version.Value()
	if manifestVersion.String() != version.String() {
		return fmt.Errorf("pulled assembly has unexpected version %q", manifest.Spec.Version.Value().String())
	}
	result := sdkComponents{SDKVersion: version.String(), Components: map[string]componentInfo{}}
	add := func(name string, c *sdkmanifest.Component) {
		info := componentInfo{ImageTag: c.ImageTag, URI: c.Uri, LocalPath: c.LocalPath}
		if c.Version != nil {
			info.Version = c.Version.Value().String()
		}
		result.Components[name] = info
	}
	for name, c := range manifest.Spec.Components {
		add(name, c)
	}
	if manifest.Spec.Assistant != nil {
		add("dpm", manifest.Spec.Assistant)
	}
	if output == "table" {
		cmd.Printf("SDK version: %s\n\n", result.SDKVersion)
		names := make([]string, 0, len(result.Components))
		for name := range result.Components {
			names = append(names, name)
		}
		sort.Strings(names)
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		for _, name := range names {
			c := result.Components[name]
			ref := c.Version
			if c.ImageTag != nil {
				ref = *c.ImageTag
			}
			if c.URI != nil {
				ref = *c.URI
			}
			if c.LocalPath != nil {
				ref = *c.LocalPath
			}
			if _, err := fmt.Fprintf(w, "%s\t%s\n", name, ref); err != nil {
				return err
			}
		}
		return w.Flush()
	}
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
