// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versions

import (
	"encoding/json"
	"errors"
	"fmt"

	"daml.com/x/assistant/pkg/packagelock"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/assistantconfig/assistantremote"
	"daml.com/x/assistant/pkg/builtincommand"
	"daml.com/x/assistant/pkg/ocilister"
	"daml.com/x/assistant/pkg/versions"
	"github.com/Masterminds/semver/v3"
	"github.com/samber/lo"
	"github.com/spf13/cobra"
)

var ErrNoActiveSdk = fmt.Errorf("no SDK version is active")

func Cmd(config *assistantconfig.Config) *cobra.Command {
	var all, activeOnly bool
	var output, showComponents string

	cmd := &cobra.Command{
		Use:   string(builtincommand.Version) + " [version-or-tag]",
		Short: "show sdk versions",
		Long: `show sdk versions

	note that the active version in the output may or may not be installed.

Use --show-components <version-or-tag> to inspect the current platform's SDK
manifest without installing the SDK. Omit the version to inspect the active SDK.
Output defaults to table; use -o json for JSON. This may cache OCI metadata.
`,
		Aliases: []string{string(builtincommand.Versions)},
		Args: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("show-components") {
				return cobra.MaximumNArgs(1)(cmd, args)
			}
			return cobra.NoArgs(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("show-components") {
				if output != "table" && output != "json" {
					return fmt.Errorf("output format not supported: %s", output)
				}
				tag := showComponents
				if len(args) == 1 {
					if tag != "active" {
						return fmt.Errorf("specify only one SDK version or tag")
					}
					tag = args[0]
				}
				if tag == "all" {
					return fmt.Errorf("--show-components inspects one SDK; specify a version, tag, or active (use --all to list available SDK versions)")
				}
				if tag == "" || tag == "active" {
					active, err := getActiveVersion(config)
					if err != nil {
						return err
					}
					if active == nil {
						return ErrNoActiveSdk
					}
					tag = active.String()
				}
				cmd.SilenceUsage = true
				return showSdkComponents(cmd, config, tag, output)
			}
			var activeVersion *semver.Version
			installedVersions := []*semver.Version{}
			remoteVersions := map[*semver.Version][]string{}

			// get remote versions if applicable
			if all && !activeOnly {
				client, err := assistantremote.NewFromConfig(config)
				if err != nil {
					return err
				}

				edition, err := config.Edition.Get()
				if err != nil {
					return err
				}

				remoteVersions, err = ocilister.ListSDKVersions(cmd.Context(), edition, client)
				if err != nil {
					return err
				}
			}

			// get installed versions
			installedSDKs, err := assistantconfig.GetInstalledSDKsForEdition(config)
			if err == nil {
				v, err := getActiveVersion(config)
				if err != nil {
					return fmt.Errorf("error determining or parsing active SDK version, %w", err)
				}
				activeVersion = v

				installedVersions = lo.Map(installedSDKs, func(v *assistantconfig.InstalledSdkVersion, _ int) *semver.Version {
					return v.Version
				})
			}

			if activeOnly {
				if activeVersion == nil {
					cmd.SilenceUsage = true
					return ErrNoActiveSdk
				} else {
					if assistantconfig.DpmLockfileEnabled() {
						// check for existance of lockfile, if none then create one
						// TODO: Only creates for daml.yamls, ensure one is created for multi-package.yaml once that's implemented
						op := packagelock.CheckOnly
						locker := packagelock.New(config, op)
						_, err := locker.EnsureLockfiles(cmd.Context())
						if errors.Is(err, packagelock.ErrLockfileOutOfSync) {
							cmd.PrintErr("No lockfile associated with existing active version, creating...\n")
							op = packagelock.Regular
							createLock := packagelock.New(config, op)
							_, err = createLock.EnsureLockfiles(cmd.Context())
							if err != nil {
								return err
							}
						}
					}
					cmd.Println(activeVersion.String())
				}
				return nil
			}

			// assemble versions information
			v := versions.New(activeVersion, installedVersions, remoteVersions)

			// output
			switch output {
			case "table":
				cmd.Println(v.Table())
			case "json":
				data, err := json.MarshalIndent(v, "", "    ")
				if err != nil {
					return err
				}

				cmd.Println(string(data))
			default:
				return fmt.Errorf("output format not supported: %s", output)
			}

			return nil
		},
	}

	cmd.Flags().BoolVarP(&activeOnly, "active", "s", false, "display the active sdk version only")
	cmd.Flags().BoolVarP(&all, "all", "A", false, "display remote versions")
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: json, table")
	cmd.Flags().StringVar(&showComponents, "show-components", "active", "inspect one SDK's components without installing it (version, tag, or active; current platform)")
	cmd.Flags().Lookup("show-components").NoOptDefVal = "active"
	cmd.MarkFlagsMutuallyExclusive("show-components", "all")
	cmd.MarkFlagsMutuallyExclusive("show-components", "active")
	return cmd
}

/*
	GetActiveVersion

returns nil
- when we're in package context, and sdk-version is null or "" in both daml.yaml and multi-package.yaml
- or when DPM_SDK_VERSION=""
- or when outside daml package context and there aren't any sdks installed
*/
func getActiveVersion(config *assistantconfig.Config) (*semver.Version, error) {
	damlPackagePath, _, err := assistantconfig.GetDamlPackageAbsolutePath()
	if err != nil {
		return nil, err
	}

	v, _, err := versions.GetActiveVersion(config, damlPackagePath)
	if errors.Is(err, assistantconfig.ErrNoSdkInstalled) || errors.Is(err, assistantconfig.ErrTargetSdkNotInstalled) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return v, nil
}
