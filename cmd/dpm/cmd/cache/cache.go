// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"fmt"
	"path/filepath"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/builtincommand"
	"daml.com/x/assistant/pkg/cacheprune"
	"github.com/spf13/cobra"
)

func Cmd(config *assistantconfig.Config) *cobra.Command {
	cmd := &cobra.Command{
		Use:   string(builtincommand.Cache),
		Short: "manage dpm's local cache",
	}
	cmd.AddCommand(pruneCmd(config))
	cmd.AddCommand(pruneNonSdkCmd(config))
	return cmd
}

func pruneCmd(config *assistantconfig.Config) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "prune-all",
		Short: "remove everything in the cache directory except dpm itself",
		Long: `Removes everything in the cache directory except dpm itself. This includes all installed SDKs, components, dars and OCI layers.
Use --dry-run to see what would be removed.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			return RunPrune(cmd, config, cacheprune.Mode{All: true, DryRun: dryRun})
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "only print what would be removed")
	return cmd
}

func pruneNonSdkCmd(config *assistantconfig.Config) *cobra.Command {
	var dryRun, dars, all bool

	cmd := &cobra.Command{
		Use:   "prune-non-sdk",
		Short: "remove cached content that is no longer referenced by installed SDK versions",
		Long: `Removes cached content that is no longer needed:

  - raw OCI layers in the oci-layout cache (the extracted copies are what dpm actually uses)
  - components that no installed SDK references (e.g. left over from uninstalled SDK versions)

With --dars, also removes cached dars (including those fetched from git).
With --all, removes everything in the cache except the dpm binary itself, including all installed SDKs.

Components and dars that your projects depend on are not tracked by SDK manifests, so they are removed too;
'dpm install' restores them. Use --dry-run to see what would be removed.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			return RunPrune(cmd, config, cacheprune.Mode{
				OciLayers:  true,
				Components: true,
				Dars:       dars,
				All:        all,
				DryRun:     dryRun,
			})
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "only print what would be removed")
	cmd.Flags().BoolVar(&dars, "dars", false, "also remove cached dars")
	cmd.Flags().BoolVar(&all, "all", false, "remove everything in the cache except dpm itself")
	return cmd
}

// RunPrune prunes the cache and reports what was removed
func RunPrune(cmd *cobra.Command, config *assistantconfig.Config, mode cacheprune.Mode) error {
	res, err := cacheprune.Run(cmd.Context(), config, mode)
	if err != nil {
		return err
	}

	verb := "removed"
	if mode.DryRun {
		verb = "would remove"
	}
	for _, e := range res.Removed {
		rel, err := filepath.Rel(config.CachePath, e.Path)
		if err != nil {
			rel = e.Path
		}
		cmd.Printf("%s %s (%s)\n", verb, rel, humanSize(e.Size))
	}
	cmd.Printf("%s %d entries, %s\n", verb, len(res.Removed), humanSize(res.BytesFreed()))
	return nil
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
