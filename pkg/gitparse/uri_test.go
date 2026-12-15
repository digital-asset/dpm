package gitparse

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The URI that a dependency is given has to lead back to the same source.
func TestGitSourceFromURI_roundTrips(t *testing.T) {
	for _, raw := range []string{
		"git:github.com/org/repo#main?path=packages/foo.dar",
		"git:github.com/org/repo#feature/a?path=foo.dar",
		"git:github.com/org/repo#pkg@1.0.0?path=foo.dar",
		"git:github.com/org/repo#@scope/pkg@1.0.0?path=foo.dar",
		"git:gitlab.com/group/sub/repo#v1.0.0?path=a b/foo.dar",
		"git:github.com/org/repo?release=v1.0.0&asset=pkg-1.0.0.dar",
		"git:github.com/org/repo?release=pkg@1.0.0&asset=pkg-1.0.0.dar",
		"git:github.com/org/repo?release=release/1.0&asset=pkg-1.0.0.dar",
	} {
		t.Run(raw, func(t *testing.T) {
			dep, err := ParseGitDependency(raw)
			require.NoError(t, err)

			got, err := GitSourceFromURI(dep.FullUrl)
			require.NoError(t, err)
			assert.Equal(t, dep.Git, got)

			// and so does the one it gets when it is locked
			pinned := dep.Git
			if !pinned.Release {
				pinned.Ref = strings.Repeat("a", 40)
			}
			uri, err := PinnedGitURI(dep.FullUrl, dep.Git, pinned.Ref)
			require.NoError(t, err)
			got, err = GitSourceFromURI(uri)
			require.NoError(t, err)
			assert.Equal(t, pinned, got)
		})
	}
}
