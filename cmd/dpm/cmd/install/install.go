// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"fmt"

	cachecmd "daml.com/x/assistant/cmd/dpm/cmd/cache"
	installPackage "daml.com/x/assistant/cmd/dpm/cmd/install/package"
	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/assistantconfig/assistantremote"
	"daml.com/x/assistant/pkg/builtincommand"
	"daml.com/x/assistant/pkg/cacheprune"
	ociconsts "daml.com/x/assistant/pkg/oci"
	"daml.com/x/assistant/pkg/ociindex"
	"daml.com/x/assistant/pkg/sdkinstall"
	"github.com/spf13/cobra"
)

func Cmd(config *assistantconfig.Config) *cobra.Command {
	var pruneAll bool

	cmd := &cobra.Command{
		Use:   fmt.Sprintf("%s [version or tag]", string(builtincommand.Install)),
		Short: "install project's dependencies or specific dpm-sdk version",
		Long: `
When called with no arguments, this behaves an an alias for 'dpm install package'.
When an sdk-version argument is passed, it installs that sdk-version.

With --prune-all, everything in the cache directory (installed SDKs, components, dars, OCI layers)
is first removed, except for dpm itself. If a version is passed, or you are in a project, installation then proceeds as usual.
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			if pruneAll {
				if len(args) > 1 {
					return fmt.Errorf("expected at most a single optional [dpm-sdk version or tag] argument")
				}
				cmd.SilenceUsage = true
				if err := cachecmd.RunPrune(cmd, config, cacheprune.Mode{All: true}); err != nil {
					return err
				}
				if len(args) == 0 {
					_, hasMulti, err := assistantconfig.GetMultiPackageAbsolutePath()
					if err != nil {
						return err
					}
					_, hasPackage, err := assistantconfig.GetDamlPackageAbsolutePath()
					if err != nil {
						return err
					}
					if !hasMulti && !hasPackage {
						return nil // nothing further to install outside of a project
					}
				}
			}

			if len(args) == 0 {
				return installPackage.InstallPackage(config, cmd)
			}

			if len(args) > 1 {
				return fmt.Errorf("expected at most a single optional [dpm-sdk version or tag] argument")
			}

			cmd.SilenceUsage = true

			client, err := assistantremote.NewFromConfig(config)
			if err != nil {
				return err
			}

			cmd.Println("resolving sdk version...")
			repoName, err := config.SdkManifestsRepo()
			if err != nil {
				return err
			}

			artifact := &ociconsts.SdkManifestArtifact{
				SdkManifestsRepo: repoName,
			}
			sdkVersion, err := ociindex.ResolveTag(ctx, client, artifact, args[0])
			if err != nil {
				return err
			}
			cmd.Printf("resolved to %s\n", sdkVersion.String())

			modifiedConfig := config
			modifiedConfig.AutoInstall = true
			if _, err := sdkinstall.InstallSdkVersion(ctx, config, sdkVersion); err != nil {
				return err
			}

			cmd.Println("Successfully installed SDK " + sdkVersion.String())
			return nil
		},
	}

	cmd.Flags().BoolVar(&pruneAll, "prune-all", false, "remove everything in the cache directory except dpm itself before installing")
	cmd.AddCommand(installPackage.Cmd(config))
	return cmd
}
