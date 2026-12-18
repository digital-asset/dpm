// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uninstall

import (
	"fmt"
	"os"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/builtincommand"
	"daml.com/x/assistant/pkg/cacheprune"
	"daml.com/x/assistant/pkg/sdkmanifest"
	"github.com/Masterminds/semver/v3"
	"github.com/spf13/cobra"
)

func Cmd(config *assistantconfig.Config) *cobra.Command {
	cmd := &cobra.Command{
		Use:   fmt.Sprintf("%s <version>", string(builtincommand.UnInstall)),
		Short: "uninstall a dpm-sdk version, including any components not used by other sdk versions",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fmt.Errorf("expected a single argument <dpm-sdk version>")
			}
			cmd.SilenceUsage = true

			v, err := semver.NewVersion(args[0])
			if err != nil {
				return fmt.Errorf("invalid sdk version. %w", err)
			}

			sdk, err := assistantconfig.GetInstalledSdkVersion(config, v)
			if err != nil {
				return err
			}

			// read before deleting, so we know which components belonged to it
			manifest, readErr := sdkmanifest.ReadSdkManifest(sdk.ManifestPath)

			if err := os.Remove(sdk.ManifestPath); err != nil {
				return err
			}

			// remove this version's components that aren't part of other sdk versions
			if readErr != nil {
				cmd.PrintErrf("warning: couldn't read the sdk manifest, so its components weren't removed from the cache: %v\n", readErr)
			} else if res, err := cacheprune.PruneSdkComponents(cmd.Context(), config, manifest); err != nil {
				cmd.PrintErrf("warning: failed to remove the sdk's components from the cache: %v\n", err)
			} else if len(res.Removed) > 0 {
				cmd.Printf("removed %d unused components from the cache\n", len(res.Removed))
			}

			cmd.Println("successfully uninstalled sdk version " + v.String())
			return nil
		},
	}

	return cmd
}
