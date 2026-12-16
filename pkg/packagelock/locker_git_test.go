package packagelock

import (
	"context"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/gitpuller"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	shaMain   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaStable = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fooLine   = "git:github.com/org/repo#main?path=packages/foo.dar"
	barLine   = "git:github.com/org/repo#main?path=packages/bar.dar"
)

func TestGitDependencyForUpdate_reusesSinglePin(t *testing.T) {
	main := gitDep(t, fooLine)
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaMain), []*Dar{gitDar(main)})

	got, err := gitDependencyForUpdate(main, reuse)
	require.NoError(t, err)
	assert.Equal(t, shaMain, got.Git.Ref)
	assert.Equal(t, "main", main.Git.Ref)
}

func TestGitDependencyForUpdate_reusesPinForDuplicateRef(t *testing.T) {
	main := gitDep(t, fooLine)
	withGitSuffix := gitDep(t, "git:github.com/org/repo.git#main?path=packages/foo.dar")
	expected := []*Dar{gitDar(main), gitDar(withGitSuffix)}
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaMain), expected)

	for _, dep := range []*damlpackage.ParsedDarDependency{main, withGitSuffix} {
		got, err := gitDependencyForUpdate(dep, reuse)
		require.NoError(t, err)
		assert.Equal(t, shaMain, got.Git.Ref)
	}
}

func TestGitDependencyForUpdate_reusesPinsForDifferentPaths(t *testing.T) {
	foo := gitDep(t, fooLine)
	bar := gitDep(t, barLine)
	expected := []*Dar{gitDar(foo), gitDar(bar)}
	lock := &PackageLock{Dars: []*Dar{
		lockedDar(t, fooLine, shaMain),
		lockedDar(t, barLine, shaStable),
	}}
	reuse := gitPinReuseFrom(lock, expected)

	gotFoo, err := gitDependencyForUpdate(foo, reuse)
	require.NoError(t, err)
	gotBar, err := gitDependencyForUpdate(bar, reuse)
	require.NoError(t, err)
	assert.Equal(t, shaMain, gotFoo.Git.Ref)
	assert.Equal(t, shaStable, gotBar.Git.Ref)
}

func TestGitDependencyForUpdate_rejectsTwoLockedSHAs(t *testing.T) {
	main := gitDep(t, fooLine)
	lock := &PackageLock{Dars: []*Dar{
		lockedDar(t, fooLine, shaMain),
		lockedDar(t, "git:github.com/org/repo#stable?path=packages/foo.dar", shaStable),
	}}
	reuse := gitPinReuseFrom(lock, []*Dar{gitDar(main)})

	_, err := gitDependencyForUpdate(main, reuse)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "packages/foo.dar")
	assert.Contains(t, err.Error(), "github.com/org/repo")
	assert.Contains(t, err.Error(), "daml.yaml")
	assert.Equal(t, "main", main.Git.Ref)
}

func TestGitDependencyForUpdate_rejectsTwoRefsSharingOnePin(t *testing.T) {
	main := gitDep(t, fooLine)
	stable := gitDep(t, "git:github.com/org/repo#stable?path=packages/foo.dar")
	expected := []*Dar{gitDar(main), gitDar(stable)}
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaMain), expected)

	_, err := gitDependencyForUpdate(main, reuse)
	require.Error(t, err)
	assert.Contains(t, err.Error(), fooLine)
	assert.Contains(t, err.Error(), "packages/foo.dar")
	assert.Contains(t, err.Error(), "github.com/org/repo")
}

func TestGitDependencyForUpdate_rejectsMutableRefBesidePinnedRef(t *testing.T) {
	main := gitDep(t, fooLine)
	pinned := main.WithGitRef(shaStable)
	expected := []*Dar{gitDar(main), gitDar(pinned)}
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaStable), expected)

	_, err := gitDependencyForUpdate(main, reuse)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "packages/foo.dar")

	got, err := gitDependencyForUpdate(pinned, reuse)
	require.NoError(t, err)
	assert.Equal(t, shaStable, got.Git.Ref)
}

func TestGitDependencyForUpdate_resolvesDistinctRefsWhenLockHasNoPin(t *testing.T) {
	main := gitDep(t, fooLine)
	stable := gitDep(t, "git:github.com/org/repo#stable?path=packages/foo.dar")
	expected := []*Dar{gitDar(main), gitDar(stable)}
	reuse := gitPinReuseFrom(nil, expected)

	gotMain, err := gitDependencyForUpdate(main, reuse)
	require.NoError(t, err)
	gotStable, err := gitDependencyForUpdate(stable, reuse)
	require.NoError(t, err)
	assert.Equal(t, "main", gotMain.Git.Ref)
	assert.Equal(t, "stable", gotStable.Git.Ref)
}

func TestGitDependencyForUpdate_leavesPinnedYAMLRef(t *testing.T) {
	pinned := gitDep(t, fooLine).WithGitRef(shaMain)
	other := gitDep(t, fooLine).WithGitRef(shaStable)
	expected := []*Dar{gitDar(pinned), gitDar(other)}
	lock := &PackageLock{Dars: []*Dar{
		lockedDar(t, fooLine, shaMain),
		lockedDar(t, fooLine, shaStable),
	}}
	reuse := gitPinReuseFrom(lock, expected)

	got, err := gitDependencyForUpdate(pinned, reuse)
	require.NoError(t, err)
	assert.Same(t, pinned, got)
}

func TestGitDependencyForUpdate_keepsDuplicateLockedSHA(t *testing.T) {
	main := gitDep(t, fooLine)
	lock := &PackageLock{Dars: []*Dar{
		lockedDar(t, fooLine, shaMain),
		lockedDar(t, fooLine, shaMain),
	}}
	reuse := gitPinReuseFrom(lock, []*Dar{gitDar(main)})

	got, err := gitDependencyForUpdate(main, reuse)
	require.NoError(t, err)
	assert.Equal(t, shaMain, got.Git.Ref)
}

func TestGitDependencyForUpdate_nilDependency(t *testing.T) {
	got, err := gitDependencyForUpdate(nil, newGitPinReuse())
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestGitPinsFromExistingLock_missingFile(t *testing.T) {
	reuse := gitPinsFromExistingLock(filepath.Join(t.TempDir(), "missing.yaml"))
	assert.Empty(t, reuse.pins)
	assert.Empty(t, reuse.ambiguous)
}

func TestResolveGitDar_rejectsAmbiguousPinBeforeFetch(t *testing.T) {
	main := gitDep(t, fooLine)
	stable := gitDep(t, "git:github.com/org/repo#stable?path=packages/foo.dar")
	expected := []*Dar{gitDar(main), gitDar(stable)}
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaMain), expected)

	err := (&Locker{}).resolveGitDar(context.Background(), gitDar(main), reuse)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pin each ref to a commit SHA in daml.yaml")
	assert.Equal(t, "main", main.Git.Ref)
}

func TestLocateGitDars(t *testing.T) {
	const releaseLine = "git:github.com/org/repo?release=pkg@1.0.0&asset=pkg-1.0.0.dar"

	for name, raw := range map[string]string{"path": fooLine, "release": releaseLine} {
		t.Run(name, func(t *testing.T) {
			config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
			require.NoError(t, err)
			dep := gitDep(t, raw)
			if !dep.Git.Release {
				dep = dep.WithGitRef(shaMain)
			}
			uri, err := gitparse.PinnedGitURI(dep.FullUrl, dep.Git, dep.Git.Ref)
			require.NoError(t, err)
			darPath, err := gitpuller.CachedDarPath(config, dep.Git)
			require.NoError(t, err)
			digest, err := gitpuller.StoreDar(darPath, strings.NewReader("dar contents"))
			require.NoError(t, err)

			ociURI, err := url.Parse("oci://example.com/foo/bar:1.0.0")
			require.NoError(t, err)
			oci := &Dar{URI: ociURI, Path: "not-touched"}
			withoutDigest := lockedDar(t, barLine, shaMain)
			locked := &Dar{URI: uri, Digest: digest, Path: "/home/someone/else/.dpm/cache/git/foo.dar"}
			lock := &PackageLock{Dars: []*Dar{oci, withoutDigest, locked}}

			require.NoError(t, lock.LocateGitDars(config))
			assert.Equal(t, darPath, locked.Path, "the path of another machine is replaced")
			assert.Equal(t, "not-touched", oci.Path)
			assert.NotEmpty(t, withoutDigest.Path)

			require.NoError(t, os.WriteFile(darPath, []byte("tampered"), 0o644))
			tampered, err := gitpuller.FileDigest(darPath)
			require.NoError(t, err)
			err = lock.LocateGitDars(config)
			require.Error(t, err)
			for _, want := range []string{uri.String(), digest, tampered, darPath, gitpuller.DigestFile(darPath), "dpm install package", "dpm versions --active"} {
				assert.Contains(t, err.Error(), want)
			}

			require.NoError(t, os.Remove(darPath))
			err = lock.LocateGitDars(config)
			require.ErrorContains(t, err, "not installed")
			assert.Contains(t, err.Error(), "dpm install package")
			assert.Contains(t, err.Error(), "dpm versions --active")
		})
	}
}

// The locked URI comes from a file, so it must not reach outside of the cache.
func TestLocateGitDars_rejectsUnusableURI(t *testing.T) {
	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)

	for _, raw := range []string{
		"git://github.com/org/repo?path=foo.dar",
		"git://github.com/org/repo@" + shaMain,
		"git://github.com/org/repo@" + shaMain + "?path=..%2F..%2Ffoo.dar",
		"git://github.com/org/..@" + shaMain + "?path=foo.dar",
		"git://github.com/org/repo@..%2F..?path=foo.dar",
	} {
		uri, err := url.Parse(raw)
		require.NoError(t, err)
		lock := &PackageLock{Dars: []*Dar{{URI: uri, Path: "/etc/passwd"}}}
		assert.ErrorContains(t, lock.LocateGitDars(config), raw)
	}
}

// The release tags v%2F1 and v/1 are different, so they don't share a locked digest.
func TestGitDigestKey_tellsEscapedRefsApart(t *testing.T) {
	keys := map[string]string{}
	for _, tag := range []string{"v%252F1", "v%2F1"} {
		dep := gitDep(t, "git:github.com/org/repo?release="+tag+"&asset=foo.dar")
		uri, err := gitparse.PinnedGitURI(dep.FullUrl, dep.Git, dep.Git.Ref)
		require.NoError(t, err)
		keys[gitDigestKey(uri)] = dep.Git.Ref
	}
	assert.ElementsMatch(t, []string{"v%2F1", "v/1"}, slices.Collect(maps.Values(keys)))
}

func TestResolveGitDar_checksLockedDigest(t *testing.T) {
	t.Setenv("DPM_TEST_ALLOW_FILE_GIT", "true")

	const darContents = "fake dar contents"
	cloneURL := testutil.InitGitRepo(t, "packages/foo.dar", []byte(darContents))
	main := gitDep(t, "git:"+cloneURL+"#main?path=packages/foo.dar")

	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())
	locker := New(config, Regular)

	first := gitDar(main)
	require.NoError(t, locker.resolveGitDar(t.Context(), first, newGitPinReuse()))
	require.True(t, strings.HasPrefix(first.Digest, "sha256:"))
	lock := &PackageLock{Dars: []*Dar{first}}

	t.Run("replaces a cached dar that differs from the lock", func(t *testing.T) {
		_, err := gitpuller.StoreDar(first.Path, strings.NewReader("tampered"))
		require.NoError(t, err)

		again := gitDar(main)
		require.NoError(t, locker.resolveGitDar(t.Context(), again, gitPinReuseFrom(lock, []*Dar{again})))
		assert.Equal(t, first.Digest, again.Digest)
		got, err := os.ReadFile(again.Path)
		require.NoError(t, err)
		assert.Equal(t, darContents, string(got))
	})

	t.Run("fails when the fetched dar differs from the lock", func(t *testing.T) {
		wrong := "sha256:" + strings.Repeat("0", 64)
		stale := &PackageLock{Dars: []*Dar{{URI: first.URI, Path: first.Path, Digest: wrong}}}

		again := gitDar(main)
		err := locker.resolveGitDar(t.Context(), again, gitPinReuseFrom(stale, []*Dar{again}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "packages/foo.dar")
		assert.Contains(t, err.Error(), wrong)
		assert.Contains(t, err.Error(), first.Digest)
	})
}

func TestResolveGitDar_checksLockedReleaseDigest(t *testing.T) {
	const asset = "pkg-1.0.0.dar"
	host := testutil.GitHubReleaseServer(t, true, testutil.GitHubReleaseAsset{Name: asset, Body: []byte("replaced upstream")})
	release := gitDep(t, "git:http://"+host+"/org/repo?release=v1.0.0&asset="+asset)

	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())

	uri, err := gitparse.PinnedGitURI(release.FullUrl, release.Git, release.Git.Ref)
	require.NoError(t, err)
	wrong := "sha256:" + strings.Repeat("0", 64)
	lock := &PackageLock{Dars: []*Dar{{URI: uri, Digest: wrong}}}

	d := gitDar(release)
	err = New(config, Regular).resolveGitDar(t.Context(), d, gitPinReuseFrom(lock, []*Dar{d}))
	require.ErrorContains(t, err, wrong)
	assert.Contains(t, err.Error(), assistantconfig.DpmLockFileName)
}

func gitPinReuseFrom(lock *PackageLock, expected []*Dar) gitPinReuse {
	reuse := gitPinsFromLock(lock)
	reuse.disallowSharedMutablePins(expected)
	return reuse
}

func gitDep(t *testing.T, raw string) *damlpackage.ParsedDarDependency {
	t.Helper()
	parsed, err := gitparse.ParseGitDependency(raw)
	require.NoError(t, err)
	return damlpackage.FromGit(parsed)
}

func gitDar(dep *damlpackage.ParsedDarDependency) *Dar {
	return &Dar{URI: dep.FullUrl, Dependency: dep}
}

func lockWith(t *testing.T, raw, sha string) *PackageLock {
	t.Helper()
	return &PackageLock{Dars: []*Dar{lockedDar(t, raw, sha)}}
}

func lockedDar(t *testing.T, raw, sha string) *Dar {
	t.Helper()
	return &Dar{URI: gitDep(t, raw).WithGitRef(sha).FullUrl}
}
