// Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its affiliates. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"

	"daml.com/x/assistant/cmd/dpm/cmd/add"
	cachecmd "daml.com/x/assistant/cmd/dpm/cmd/cache"
	"daml.com/x/assistant/cmd/dpm/cmd/publish"
	"daml.com/x/assistant/cmd/dpm/cmd/tags"
	"daml.com/x/assistant/cmd/dpm/cmd/uninstall"
	"daml.com/x/assistant/cmd/dpm/cmd/update"

	"daml.com/x/assistant/cmd/dpm/cmd/bootstrap"
	componentCmd "daml.com/x/assistant/cmd/dpm/cmd/component"
	"daml.com/x/assistant/cmd/dpm/cmd/install"
	"daml.com/x/assistant/cmd/dpm/cmd/repo"
	"daml.com/x/assistant/cmd/dpm/cmd/resolve"
	"daml.com/x/assistant/cmd/dpm/cmd/versions"
	"daml.com/x/assistant/pkg/assistant"
	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/assistantversion"
	"daml.com/x/assistant/pkg/builtincommand"
	"daml.com/x/assistant/pkg/logging"
	"github.com/goccy/go-yaml"
	"github.com/samber/lo"
	"github.com/spf13/cobra"
)

const (
	builtinGroupId = "builtin"
	sdkGroupId     = "sdk"
	DpmName        = "dpm"
)

func RootCmd(ctx context.Context, da *assistant.DamlAssistant) (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use: DpmName,
	}

	defer da.SetOutputStreams(cmd)

	if len(da.OsArgs) == 0 {
		return nil, fmt.Errorf("DamlAssistant.OsArgs must contain at least one entry similar to os.Args")
	}

	cmd.SetArgs(da.OsArgs[1:])
	cmd.AddGroup(&cobra.Group{
		ID:    builtinGroupId,
		Title: "Meta Commands",
	})
	cmd.AddGroup(&cobra.Group{
		ID:    sdkGroupId,
		Title: "Dpm Commands",
	})

	if err := logging.InitLogging(); err != nil {
		return nil, err
	}

	config, err := assistantconfig.Get()
	if err != nil {
		return nil, err
	}
	if err := config.EnsureDirs(); err != nil {
		return nil, err
	}
	if lo.Contains(da.OsArgs, cobra.ShellCompRequestCmd) || lo.Contains(da.OsArgs, cobra.ShellCompNoDescRequestCmd) {
		config.AutoInstall = false // auto-install is normally disabled by default, but be explicit about it in this case still.
	}

	cmd.AddCommand(
		setCmdMetaGroup(versions.Cmd(config)),
		setCmdMetaGroup(bootstrap.Cmd(config)),
		setCmdMetaGroup(install.Cmd(config)),
		setCmdMetaGroup(uninstall.Cmd(config)),
		setCmdMetaGroup(cachecmd.Cmd(config)),
		setCmdMetaGroup(repo.Cmd(config)),
		setCmdMetaGroup(resolve.Cmd(config)),
		setCmdMetaGroup(update.Cmd(config)),
		setCmdMetaGroup(publish.Cmd()),
		setCmdMetaGroup(tags.Cmd(config)),
		setCmdMetaGroup(add.Cmd(config)),
		componentCmd.Cmd(config),
	)

	resolutionType := lo.Ternary(
		isHelp(da.OsArgs),
		assistant.ShallowResolution,
		assistant.DeepResolution,
	)

	if shouldAddSdkCommands(da.OsArgs) {
		sdkCommands, err := da.ComputeSdkCommandsFromAssemblyPlan(ctx, config, resolutionType)
		if errors.Is(err, assistantconfig.ErrNoSdkInstalled) {
			cmd.PrintErr("You currently do not have an SDK installed.\nYou may opt in to specific components by installing a specific SDK version or by using `multi-package.yaml` or `daml.yaml`, or see the docs for more info.\n")
		} else if err != nil {
			return nil, err
		} else {
			for _, c := range sdkCommands {
				c.GroupID = sdkGroupId
				c.Short = capitalizeFirst(c.Short)
			}
			cmd.AddCommand(sdkCommands...)
		}
	}

	version, err := yaml.Marshal(assistantversion.Get())
	if err != nil {
		return nil, err
	}
	cmd.Version = string(version)
	cmd.VersionTemplate()
	cmd.SetVersionTemplate("{{.Version}}")

	return cmd, nil
}

func setCmdMetaGroup(cmd *cobra.Command) *cobra.Command {
	cmd.GroupID = builtinGroupId
	cmd.Short = capitalizeFirst(cmd.Short)
	return cmd
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}

	r, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[size:]
}

func shouldAddSdkCommands(osArgs []string) bool {
	return len(osArgs) == 1 || !builtincommand.IsBuiltinCommand(osArgs)
}

func isHelp(osArgs []string) bool {
	return len(osArgs) == 1 || (len(osArgs) == 2 &&
		lo.Contains([]string{"--help", "-h", "help"}, osArgs[1]))
}
