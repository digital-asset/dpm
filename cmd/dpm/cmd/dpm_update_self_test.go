  ⎿  // Copyright (c) 2017-2026 Digital Asset (Switzerland) GmbH and/or its
     affiliates. All rights reserved.
     // SPDX-License-Identifier: Apache-2.0

     package cmd

     import (
             "fmt"
             "testing"

             "daml.com/x/assistant/pkg/assistantconfig"
             "daml.com/x/assistant/pkg/sdkmanifest"
             "daml.com/x/assistant/pkg/testutil"
             "github.com/stretchr/testify/assert"
             "github.com/stretchr/testify/require"
     )

     func (suite *MainSuite) TestDpmUpdateSelf() {
             t := suite.T()
             ctx := testutil.Context(t)
             _, reg := testutil.StartRegistry(t)

             oldVersion, newVersion := "4.5.6", "5.0.0"
             testutil.PushComponent(t, ctx, reg, sdkmanifest.AssistantName,
     oldVersion, testutil.TestdataPath(t, "assistant-binary", testutil.OS))
             newBin := copyAssistant(t, testutil.TestdataPath(t,
     "assistant-binary", testutil.OS), newVersion)
             testutil.PushComponent(t, ctx, reg, sdkmanifest.AssistantName,
     newVersion, newBin, "latest")

             run := func(t *testing.T, args ...string) error {
                     return createStdTestRootCmd(t, args...).Execute()
             }
             freshHome := func(t *testing.T) string {
                     home := t.TempDir()
                     t.Setenv(assistantconfig.DpmHomeEnvVar, home)
                     return home
             }

             t.Run("update self installs latest without an sdk", func(t
     *testing.T) {
                     home := freshHome(t)
                     require.NoError(t, run(t, "update", "self"))
                     verifyAssistantVersion(t, home, newVersion)
             })

             t.Run("update dpm:<tag>", func(t *testing.T) {
                     home := freshHome(t)
                     require.NoError(t, run(t, "update", "dpm:latest"))
                     verifyAssistantVersion(t, home, newVersion)

                     require.NoError(t, run(t, "update", "dpm:"+oldVersion))
                     verifyAssistantVersion(t, home, oldVersion)
             })

             t.Run("update full oci path", func(t *testing.T) {
                     home := freshHome(t)
                     uri := fmt.Sprintf("oci://%s/components/dpm:%s",
     testutil.GetRemote(reg).Registry, oldVersion)
                     require.NoError(t, run(t, "update", uri))
                     verifyAssistantVersion(t, home, oldVersion)
             })

             t.Run("unknown tag fails without touching the install", func(t
     *testing.T) {
                     home := freshHome(t)
                     require.NoError(t, run(t, "update", "dpm:"+oldVersion))
                     assert.Error(t, run(t, "update", "dpm:9.9.9"))
                     verifyAssistantVersion(t, home, oldVersion)
             })

             t.Run("rejects non-dpm oci path", func(t *testing.T) {
                     freshHome(t)
                     uri := fmt.Sprintf("oci://%s/components/meep:1.2.3",
     testutil.GetRemote(reg).Registry)
                     assert.ErrorContains(t, run(t, "update", uri), "does not
     refer to a \"dpm\" repository")
             })
     }
