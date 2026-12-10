package update

import (
	"context"
	"strings"
	"testing"

	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/gitpuller"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/stretchr/testify/require"
)

func TestCheckGitDependency_releaseDep(t *testing.T) {
	config := testutil.MkConfig(t)

	parsed, err := gitparse.ParseGitDependency("git:github.com/org/repo?release=v1.0.0&asset=pkg-1.0.0.dar")
	require.NoError(t, err)
	dep := damlpackage.FromGit(parsed)
	require.True(t, dep.Git.Release)

	ctx := context.Background()

	err = checkGitDependency(ctx, config, dep)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not installed")

	cached, err := config.CachePathForGitRelease(dep.Git.CloneURL, dep.Git.Ref, dep.Git.DarPath)
	require.NoError(t, err)
	_, err = gitpuller.StoreDar(cached, strings.NewReader("release dar"))
	require.NoError(t, err)

	require.NoError(t, checkGitDependency(ctx, config, dep))
}

func TestCheckGitDependency_unexpandedRelease(t *testing.T) {
	config := testutil.MkConfig(t)

	parsed, err := gitparse.ParseGitDependency("git:github.com/org/repo?release=v1.0.0")
	require.NoError(t, err)
	dep := damlpackage.FromGit(parsed)
	require.True(t, dep.Git.Release)

	err = checkGitDependency(context.Background(), config, dep)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no asset")
}
