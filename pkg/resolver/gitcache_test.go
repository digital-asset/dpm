package resolver

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/gitpuller"
	"daml.com/x/assistant/pkg/packagelock"
	"daml.com/x/assistant/pkg/schema"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/goccy/go-yaml"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gitCacheResolver(t *testing.T, raw string) (*DeepResolver, *damlpackage.ParsedDarDependency, string) {
	t.Helper()
	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())

	parsed, err := gitparse.ParseGitDependency(raw)
	require.NoError(t, err)
	dep := damlpackage.FromGit(parsed)

	var cached string
	if dep.Git.Release {
		cached, err = config.CachePathForGitRelease(dep.Git.CloneURL, dep.Git.Ref, dep.Git.DarPath)
	} else {
		cached, err = config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, dep.Git.Ref)
	}
	require.NoError(t, err)
	_, err = gitpuller.StoreDar(cached, strings.NewReader("dar contents"))
	require.NoError(t, err)

	return &DeepResolver{config: config}, dep, cached
}

// resolveDar is what `dpm build` and `dpm resolve` use to locate git .dars.
func TestResolveDar_verifiesCachedGitDar(t *testing.T) {
	for name, raw := range map[string]string{
		"path":    "git:github.com/org/repo#" + strings.Repeat("a", 40) + "?path=packages/foo.dar",
		"release": "git:github.com/org/repo?release=v1.0.0&asset=pkg-1.0.0.dar",
	} {
		t.Run(name, func(t *testing.T) {
			d, dep, cached := gitCacheResolver(t, raw)

			paths, err := d.resolveDar(dep)
			require.NoError(t, err)
			assert.Equal(t, []string{cached}, paths)

			t.Run("tampered dar", func(t *testing.T) {
				require.NoError(t, os.WriteFile(cached, []byte("tampered"), 0o644))

				_, err := d.resolveDar(dep)
				require.ErrorIs(t, err, gitpuller.ErrCachedDarUnverified)
				assert.False(t, isDarNotInstalled(err))
				assert.Contains(t, err.Error(), gitparse.FormatGitYamlLine(dep.Git))
				assert.Contains(t, err.Error(), "dpm install package")
			})

			t.Run("dar without recorded digest", func(t *testing.T) {
				require.NoError(t, os.Remove(cached+".digest"))

				_, err := d.resolveDar(dep)
				require.ErrorIs(t, err, gitpuller.ErrCachedDarUnverified)
			})

			t.Run("missing dar", func(t *testing.T) {
				require.NoError(t, os.Remove(cached))

				_, err := d.resolveDar(dep)
				require.Error(t, err)
				assert.True(t, isDarNotInstalled(err))
			})
		})
	}
}

// With the lockfile enabled, resolution takes .dars from dpm.lock, so it must find
// them in the local cache and check them against the locked digests before handing them to the compiler.
func TestRunDeepResolution_verifiesLockedGitDarDigest(t *testing.T) {
	t.Setenv(assistantconfig.DpmLockfileEnabledEnvVar, "true")
	t.Setenv(assistantconfig.EditionEnvVar, "enterprise")

	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)

	packagePath := t.TempDir()
	require.NoError(t, os.CopyFS(packagePath, os.DirFS(testutil.TestdataPath(t, "daml-package-sdk-only"))))

	uri, err := url.Parse("git://github.com/org/repo@" + strings.Repeat("a", 40) + "?path=packages%2Ffoo.dar")
	require.NoError(t, err)
	git, err := gitparse.GitSourceFromURI(uri)
	require.NoError(t, err)
	darPath, err := gitpuller.CachedDarPath(config, git)
	require.NoError(t, err)
	digest, err := gitpuller.StoreDar(darPath, strings.NewReader("dar contents"))
	require.NoError(t, err)
	lock, err := yaml.Marshal(&packagelock.PackageLock{
		ManifestMeta: schema.ManifestMeta{APIVersion: packagelock.PackageLockAPIVersion, Kind: packagelock.PackageLockKind},
		Dars:         []*packagelock.Dar{{URI: uri, Digest: digest, Path: "/home/someone/else/.dpm/foo.dar"}},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(packagePath, assistantconfig.DpmLockFileName), lock, 0o644))

	withResolver(t, packagePath, func(resolver *DeepResolver) {
		resolver.config.CachePath = config.CachePath

		result, err := resolver.RunDeepResolution(testutil.Context(t))
		require.NoError(t, err)
		pkg := lo.Values(result.Packages)[0]
		require.Empty(t, pkg.Errors)
		assert.Equal(t, []string{darPath}, pkg.GetResolvedDependencies())

		require.NoError(t, os.WriteFile(darPath, []byte("tampered"), 0o644))

		result, err = resolver.RunDeepResolution(testutil.Context(t))
		require.NoError(t, err)
		pkg = lo.Values(result.Packages)[0]
		require.Len(t, pkg.Errors, 1)
		assert.Contains(t, pkg.Errors[0].Error(), digest)
		assert.Contains(t, pkg.Errors[0].Error(), assistantconfig.DpmLockFileName)
		assert.Empty(t, pkg.GetResolvedDependencies())
	})
}

func TestRunDeepResolution_reportsMalformedLock(t *testing.T) {
	t.Setenv(assistantconfig.DpmLockfileEnabledEnvVar, "true")
	t.Setenv(assistantconfig.EditionEnvVar, "enterprise")

	packagePath := t.TempDir()
	require.NoError(t, os.CopyFS(packagePath, os.DirFS(testutil.TestdataPath(t, "daml-package-sdk-only"))))
	require.NoError(t, os.WriteFile(filepath.Join(packagePath, assistantconfig.DpmLockFileName), []byte("<<<<<<< HEAD\n"), 0o644))

	withResolver(t, packagePath, func(resolver *DeepResolver) {
		result, err := resolver.RunDeepResolution(testutil.Context(t))
		require.NoError(t, err)
		pkg := lo.Values(result.Packages)[0]
		require.Len(t, pkg.Errors, 1)
		assert.Contains(t, pkg.Errors[0].Error(), assistantconfig.DpmLockFileName)
	})
}
