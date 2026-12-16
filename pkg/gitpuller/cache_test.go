package gitpuller

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pullPinnedFileRepoDar(t *testing.T, contents string) (*assistantconfig.Config, *damlpackage.ParsedDarDependency, *PulledGitDar) {
	t.Helper()
	t.Setenv("DPM_TEST_ALLOW_FILE_GIT", "true")

	cloneURL := testutil.InitGitRepo(t, "loyalty.dar", []byte(contents))
	dep := mustGitDep(t, "git:"+cloneURL+"#main?path=loyalty.dar")

	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	return config, dep.WithGitRef(pulled.ResolvedRef), pulled
}

func releaseDep(t *testing.T, contents string) (*assistantconfig.Config, *damlpackage.ParsedDarDependency) {
	t.Helper()
	const (
		tag   = "v1.0.0"
		asset = "pkg-1.0.0.dar"
	)
	host := testutil.GitHubReleaseServer(t, true,
		testutil.GitHubReleaseAsset{Name: asset, Body: []byte(contents)},
	)
	cloneURL, err := url.Parse("http://" + host + "/org/repo")
	require.NoError(t, err)

	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())

	return config, &damlpackage.ParsedDarDependency{
		Git: gitparse.GitSource{CloneURL: cloneURL, Ref: tag, DarPath: asset, Release: true},
	}
}

func assertCachedDar(t *testing.T, pulled *PulledGitDar, contents string) {
	t.Helper()
	got, err := os.ReadFile(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, contents, string(got))

	recorded, err := os.ReadFile(pulled.DarFilePath + digestFileSuffix)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, strings.TrimSpace(string(recorded)))

	digest, err := FileDigest(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, digest)
}

func TestStoreDar_recordsDigestNextToDar(t *testing.T) {
	_, _, pulled := pullPinnedFileRepoDar(t, "fake dar contents")

	assert.True(t, strings.HasPrefix(pulled.Digest, "sha256:"))
	assertCachedDar(t, pulled, "fake dar contents")
}

func TestGitDarPuller_refetchesTamperedPinnedRepoCache(t *testing.T) {
	const darContents = "fake dar contents"
	config, pinned, pulled := pullPinnedFileRepoDar(t, darContents)
	require.True(t, DarIsCached(config, pinned))

	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))
	require.False(t, DarIsCached(config, pinned), "a DAR that differs from its recorded digest must not count as cached")
	require.ErrorIs(t, CheckCachedDar(config, pinned), ErrCachedDarUnverified)

	recovered, err := New(config).PullDar(t.Context(), pinned)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, recovered.Digest)
	assertCachedDar(t, recovered, darContents)
	assert.True(t, DarIsCached(config, pinned))
}

func TestGitDarPuller_refetchesPinnedRepoCacheWithoutDigest(t *testing.T) {
	const darContents = "fake dar contents"
	config, pinned, pulled := pullPinnedFileRepoDar(t, darContents)

	// a cache written before digests were recorded
	require.NoError(t, os.Remove(pulled.DarFilePath+digestFileSuffix))
	require.False(t, DarIsCached(config, pinned), "a DAR without a recorded digest must not count as cached")
	require.ErrorIs(t, CheckCachedDar(config, pinned), ErrCachedDarUnverified)

	recovered, err := New(config).PullDar(t.Context(), pinned)
	require.NoError(t, err)
	assertCachedDar(t, recovered, darContents)

	// the digest is recorded now, so the next pull reuses the cache without the repository
	workPath, err := config.GitWorkPathForRepo(pinned.Git.CloneURL)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(workPath))
	_, err = New(config).PullDar(t.Context(), pinned)
	require.NoError(t, err)
	assert.NoFileExists(t, workPath)
}

func TestGitDarPuller_refetchesTamperedReleaseCache(t *testing.T) {
	const darContents = "release dar contents"
	config, dep := releaseDep(t, darContents)

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	assertCachedDar(t, pulled, darContents)
	require.True(t, DarIsCached(config, dep))

	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))
	require.False(t, DarIsCached(config, dep))

	recovered, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, recovered.Digest)
	assertCachedDar(t, recovered, darContents)
}

// The assets of a release can be replaced, so a download that differs from the
// recorded digest is refused, whether the cached file was altered or removed.
func TestGitDarPuller_refusesReleaseAssetChangedUpstream(t *testing.T) {
	spoilers := map[string]func(t *testing.T, cachedDar string){
		"altered": func(t *testing.T, cachedDar string) {
			require.NoError(t, os.WriteFile(cachedDar, []byte("tampered"), 0o644))
		},
		"removed": func(t *testing.T, cachedDar string) {
			require.NoError(t, os.Remove(cachedDar))
		},
	}
	for name, spoil := range spoilers {
		t.Run(name, func(t *testing.T) {
			config, dep := releaseDep(t, "replaced upstream")
			cachedDar, err := cachedDarPath(config, dep)
			require.NoError(t, err)
			recorded, err := StoreDar(cachedDar, strings.NewReader("release dar contents"))
			require.NoError(t, err)
			spoil(t, cachedDar)

			_, err = New(config).PullDar(t.Context(), dep)
			require.ErrorContains(t, err, "changed upstream")
			assert.Contains(t, err.Error(), gitparse.FormatGitYamlLine(dep.Git))
			assert.Contains(t, err.Error(), recorded)
			assert.False(t, DarIsCached(config, dep))
			kept, err := os.ReadFile(cachedDar + digestFileSuffix)
			require.NoError(t, err)
			assert.Equal(t, recorded, strings.TrimSpace(string(kept)), "the recorded digest is kept")

			// what the error says accepts the new file
			require.NoError(t, os.RemoveAll(cachedDar))
			require.NoError(t, os.Remove(cachedDar+digestFileSuffix))
			pulled, err := New(config).PullDar(t.Context(), dep)
			require.NoError(t, err)
			assertCachedDar(t, pulled, "replaced upstream")
		})
	}
}

// An older dpm cached assets without a digest. They are replaced by what the release
// has now, and a difference is reported.
func TestGitDarPuller_warnsWhenReplacingReleaseCacheWithoutDigest(t *testing.T) {
	for name, tc := range map[string]struct {
		cached string
		warns  bool
	}{
		"same contents":      {"release dar contents", false},
		"different contents": {"older dar contents", true},
		"empty file":         {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			config, dep := releaseDep(t, "release dar contents")
			cachedDar, err := cachedDarPath(config, dep)
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(cachedDar), 0o755))
			require.NoError(t, os.WriteFile(cachedDar, []byte(tc.cached), 0o644))

			stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			require.NoError(t, err)
			original := os.Stderr
			os.Stderr = stderr
			pulled, err := New(config).PullDar(t.Context(), dep)
			os.Stderr = original
			require.NoError(t, stderr.Close())
			require.NoError(t, err)

			assertCachedDar(t, pulled, "release dar contents")
			printed, err := os.ReadFile(stderr.Name())
			require.NoError(t, err)
			assert.Equal(t, tc.warns, strings.Contains(string(printed), "differs from the cached copy"))
		})
	}
}

func TestFetchMissingReleaseAssets_refetchesReleaseCacheWithoutDigest(t *testing.T) {
	const darContents = "release dar contents"
	config, dep := releaseDep(t, darContents)
	deps := []*damlpackage.ParsedDarDependency{dep}

	n, err := FetchMissingReleaseAssets(t.Context(), config, deps)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	cachedPath, err := config.CachePathForGitRelease(dep.Git.CloneURL, dep.Git.Ref, dep.Git.DarPath)
	require.NoError(t, err)
	require.NoError(t, os.Remove(cachedPath+digestFileSuffix))

	n, err = FetchMissingReleaseAssets(t.Context(), config, deps)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "a release asset without a recorded digest is downloaded again")

	n, err = FetchMissingReleaseAssets(t.Context(), config, deps)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "and only once")
}

func TestPullDarExpecting_acceptsMatchingDigest(t *testing.T) {
	config, pinned, pulled := pullPinnedFileRepoDar(t, "fake dar contents")

	again, err := New(config).PullDarExpecting(t.Context(), pinned, pulled.Digest)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, again.Digest)
}

func TestPullDarExpecting_refetchesCacheThatDiffersFromExpectedDigest(t *testing.T) {
	const darContents = "fake dar contents"
	config, pinned, pulled := pullPinnedFileRepoDar(t, darContents)

	// the DAR and its recorded digest were both replaced, so only the expected digest can tell
	_, err := StoreDar(pulled.DarFilePath, strings.NewReader("tampered"))
	require.NoError(t, err)
	require.True(t, DarIsCached(config, pinned))

	recovered, err := New(config).PullDarExpecting(t.Context(), pinned, pulled.Digest)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, recovered.Digest)
	assertCachedDar(t, recovered, darContents)
}

func TestPullDarExpecting_keepsCacheWhenFetchedDarStillDiffers(t *testing.T) {
	expected := "sha256:" + strings.Repeat("0", 64)
	requireMismatch := func(t *testing.T, config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency, fetched string) {
		t.Helper()
		cachedDar, err := cachedDarPath(config, dep)
		require.NoError(t, err)
		_, err = StoreDar(cachedDar, strings.NewReader("already cached"))
		require.NoError(t, err)

		_, err = New(config).PullDarExpecting(t.Context(), dep, expected)
		require.Error(t, err)
		assert.Contains(t, err.Error(), gitparse.FormatGitYamlLine(dep.Git))
		assert.Contains(t, err.Error(), expected)
		assert.Contains(t, err.Error(), fetched)
		assert.Contains(t, err.Error(), assistantconfig.DpmLockFileName)

		digest, err := verifyCachedDar(cachedDar)
		require.NoError(t, err)
		assertCachedDar(t, &PulledGitDar{DarFilePath: cachedDar, Digest: digest}, "already cached")
	}

	t.Run("clone", func(t *testing.T) {
		config, pinned, pulled := pullPinnedFileRepoDar(t, "fake dar contents")
		requireMismatch(t, config, pinned, pulled.Digest)
	})
	t.Run("partial fetch", func(t *testing.T) {
		repo := newTestRepo(t, true)
		commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
		config := newTestConfig(t)
		dep := repo.dep(commit.String(), "loyalty.dar")
		pulled, err := New(config).PullDar(t.Context(), dep)
		require.NoError(t, err)
		requireMismatch(t, config, dep, pulled.Digest)
		assert.False(t, repoWasCloned(t, config, dep))
	})
	t.Run("release asset", func(t *testing.T) {
		config, dep := releaseDep(t, "release dar contents")
		pulled, err := New(config).PullDar(t.Context(), dep)
		require.NoError(t, err)
		requireMismatch(t, config, dep, pulled.Digest)
	})
}

// A .dar that can't be trusted on its own is still the right one if it has the
// expected digest, even when upstream no longer serves it.
func TestPullDarExpecting_reusesUnverifiedCacheWithExpectedDigest(t *testing.T) {
	spoilers := map[string]func(t *testing.T, digestFile string){
		"cached without a digest": func(t *testing.T, digestFile string) {
			require.NoError(t, os.Remove(digestFile))
		},
		"wrong recorded digest": func(t *testing.T, digestFile string) {
			require.NoError(t, os.WriteFile(digestFile, []byte("sha256:wrong"), 0o644))
		},
	}
	for name, spoil := range spoilers {
		t.Run(name, func(t *testing.T) {
			config, dep := releaseDep(t, "replaced upstream")
			cachedDar, err := cachedDarPath(config, dep)
			require.NoError(t, err)
			expected, err := StoreDar(cachedDar, strings.NewReader("release dar contents"))
			require.NoError(t, err)
			spoil(t, cachedDar+digestFileSuffix)
			require.False(t, DarIsCached(config, dep))

			pulled, err := New(config).PullDarExpecting(t.Context(), dep, expected)
			require.NoError(t, err)
			assert.Equal(t, expected, pulled.Digest)
			assertCachedDar(t, pulled, "release dar contents")
			assert.True(t, DarIsCached(config, dep))
		})
	}
}

// The expected digest decides, even when the cache recorded another one.
func TestPullDarExpecting_replacesReleaseAssetWithExpectedOne(t *testing.T) {
	config, dep := releaseDep(t, "release dar contents")
	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	_, err = StoreDar(pulled.DarFilePath, strings.NewReader("tampered"))
	require.NoError(t, err)

	recovered, err := New(config).PullDarExpecting(t.Context(), dep, pulled.Digest)
	require.NoError(t, err)
	assertCachedDar(t, recovered, "release dar contents")
}

// A cached .dar that can't be trusted is only replaced once a new copy has
// arrived: when the fetch fails, the file is still there.
func TestGitDarPuller_keepsUnverifiedDarWhenFetchFails(t *testing.T) {
	cases := []struct {
		name     string
		spoil    func(t *testing.T, cachedDar string)
		contents string
	}{
		{"tampered", func(t *testing.T, cachedDar string) {
			require.NoError(t, os.WriteFile(cachedDar, []byte("tampered"), 0o644))
		}, "tampered"},
		{"cached without a digest", func(t *testing.T, cachedDar string) {
			require.NoError(t, os.Remove(cachedDar+digestFileSuffix))
		}, "dar contents"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newTestRepo(t, true)
			commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
			config := newTestConfig(t)
			dep := repo.dep(commit.String(), "loyalty.dar")

			pulled, err := New(config).PullDar(t.Context(), dep)
			require.NoError(t, err)
			tc.spoil(t, pulled.DarFilePath)
			require.False(t, DarIsCached(config, dep))

			// the repository is gone, so nothing can be fetched
			require.NoError(t, os.RemoveAll(repo.dir))
			_, err = New(config).PullDar(t.Context(), dep)
			require.Error(t, err)

			got, err := os.ReadFile(pulled.DarFilePath)
			require.NoError(t, err)
			assert.Equal(t, tc.contents, string(got))
			assert.False(t, DarIsCached(config, dep), "the file is kept, not trusted")
		})
	}
}

func TestGitDarPuller_keepsUnverifiedReleaseDarWhenDownloadFails(t *testing.T) {
	config, dep := releaseDep(t, "release dar contents")

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))

	// without the test host, the http clone URL of the fake server is refused
	t.Setenv("DPM_TEST_GITHUB_RELEASE_HOST", "")
	_, err = New(config).PullDar(t.Context(), dep)
	require.Error(t, err)

	got, err := os.ReadFile(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, "tampered", string(got))
	assert.False(t, DarIsCached(config, dep), "the file is kept, not trusted")
}

// Concurrent pulls of one .dar fetch it under the lock of its repository: each
// gets the same verified file, and a reader that takes no lock never sees a
// .dar that fails verification while it is being stored for the first time.
func TestGitDarPuller_concurrentPulls(t *testing.T) {
	for _, partialFetch := range []bool{true, false} {
		name := "clone"
		if partialFetch {
			name = "partial fetch"
		}
		t.Run(name, func(t *testing.T) {
			repo := newTestRepo(t, partialFetch)
			commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
			config := newTestConfig(t)
			dep := repo.dep(commit.String(), "loyalty.dar")

			var sawUnverified atomic.Bool
			stop := make(chan struct{})
			readerDone := make(chan struct{})
			go func() {
				defer close(readerDone)
				for {
					select {
					case <-stop:
						return
					default:
					}
					if errors.Is(CheckCachedDar(config, dep), ErrCachedDarUnverified) {
						sawUnverified.Store(true)
					}
				}
			}()

			const pulls = 8
			results := make([]*PulledGitDar, pulls)
			errs := make([]error, pulls)
			var wg sync.WaitGroup
			for i := range pulls {
				wg.Add(1)
				go func() {
					defer wg.Done()
					results[i], errs[i] = New(config).PullDar(t.Context(), dep)
				}()
			}
			wg.Wait()
			close(stop)
			<-readerDone

			for i := range pulls {
				require.NoError(t, errs[i])
				assert.Equal(t, results[0].Digest, results[i].Digest)
			}
			requireDar(t, results[0], "dar contents")
			assert.False(t, sawUnverified.Load(), "a reader saw a dar that failed verification")
		})
	}
}

// Concurrent pulls of one release asset download it once.
func TestGitDarPuller_concurrentReleasePulls(t *testing.T) {
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/releases/download/") {
			downloads.Add(1)
			_, _ = w.Write([]byte("release dar contents"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	t.Setenv("DPM_TEST_GITHUB_API_BASE", srv.URL)
	t.Setenv("DPM_TEST_GITHUB_RELEASE_HOST", host)

	config := newTestConfig(t)
	dep := mustGitDep(t, "git:http://"+host+"/org/repo?release=v1.0.0&asset=pkg-1.0.0.dar")

	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = New(config).PullDar(t.Context(), dep)
		}()
	}
	wg.Wait()

	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.EqualValues(t, 1, downloads.Load())
}

// go-git tells whether a checked-out file changed from its size and modification
// time, so the clone can hold altered contents that a checkout leaves in place.
// The file that is cached must still be the one the commit records.
func TestGitDarPuller_restoresAlteredFileOfLocalClone(t *testing.T) {
	repo := newTestRepo(t, false)
	commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
	config := newTestConfig(t)
	dep := repo.dep(commit.String(), "loyalty.dar")

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	require.True(t, repoWasCloned(t, config, dep))

	workBase, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
	require.NoError(t, err)
	clonedDar := filepath.Join(workBase, "repo", "loyalty.dar")
	info, err := os.Stat(clonedDar)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(clonedDar, []byte("DAR CONTENTS"), 0o644))
	require.NoError(t, os.Chtimes(clonedDar, info.ModTime(), info.ModTime()))
	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))

	recovered, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)

	assert.Equal(t, pulled.Digest, recovered.Digest)
	requireDar(t, recovered, "dar contents")
}

// A .dar that is a symlink in the repository is checked through the file it leads to.
func TestGitDarPuller_restoresAlteredSymlinkTargetOfLocalClone(t *testing.T) {
	repo := newTestRepo(t, false)
	repo.symlink("real.dar", "loyalty.dar")
	commit := repo.commit(map[string]string{"real.dar": "dar contents"})
	config := newTestConfig(t)
	dep := repo.dep(commit.String(), "loyalty.dar")

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	requireDar(t, pulled, "dar contents")

	workBase, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
	require.NoError(t, err)
	clonedDar := filepath.Join(workBase, "repo", "real.dar")
	info, err := os.Stat(clonedDar)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(clonedDar, []byte("DAR CONTENTS"), 0o644))
	require.NoError(t, os.Chtimes(clonedDar, info.ModTime(), info.ModTime()))
	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))

	recovered, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)

	assert.Equal(t, pulled.Digest, recovered.Digest)
	requireDar(t, recovered, "dar contents")
}

// On a case-insensitive filesystem a checkout also opens a .dar by a name that differs
// in case, which is checked against the file that the commit records.
func TestGitDarPuller_restoresAlteredFileNamedInAnotherCase(t *testing.T) {
	repo := newTestRepo(t, false)
	commit := repo.commit(map[string]string{"dars/loyalty.dar": "dar contents"})
	if _, err := os.Stat(filepath.Join(repo.dir, "DARS", "Loyalty.dar")); err != nil {
		t.Skip("the filesystem is case-sensitive")
	}
	config := newTestConfig(t)
	dep := repo.dep(commit.String(), "DARS/Loyalty.dar")

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)

	workBase, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
	require.NoError(t, err)
	clonedDar := filepath.Join(workBase, "repo", "dars", "loyalty.dar")
	info, err := os.Stat(clonedDar)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(clonedDar, []byte("DAR CONTENTS"), 0o644))
	require.NoError(t, os.Chtimes(clonedDar, info.ModTime(), info.ModTime()))
	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))

	recovered, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	requireDar(t, recovered, "dar contents")
}

func TestFindEntryIgnoringCase(t *testing.T) {
	dir := &object.Tree{Entries: []object.TreeEntry{{Name: "A.dar"}, {Name: "a.dar"}, {Name: "b.dar"}}}

	for name, want := range map[string]string{"a.dar": "a.dar", "A.dar": "A.dar", "B.dar": "b.dar"} {
		entry := findEntryIgnoringCase(dir, name)
		require.NotNil(t, entry, name)
		assert.Equal(t, want, entry.Name)
	}
	assert.Nil(t, findEntryIgnoringCase(dir, "a.DAR"), "either of two files could be meant")
	assert.Nil(t, findEntryIgnoringCase(dir, "c.dar"))
}

func TestRecordedFile_followsSymlinks(t *testing.T) {
	repo := newTestRepo(t, false)
	repo.symlink("real.dar", "alias.dar")
	repo.symlink("alias.dar", "chain.dar")
	repo.symlink("dars", "linked")
	repo.symlink("loop.dar", "loop.dar")
	repo.symlink("../outside.dar", "outside.dar")
	repo.symlink("missing.dar", "dangling.dar")
	// ".." is relative to where the link before it leads, not to its name
	repo.symlink("deep/dir", "far")
	repo.symlink("far/../real.dar", "up.dar")
	hash := repo.commit(map[string]string{"real.dar": "dar contents", "dars/nested.dar": "nested dar contents",
		"deep/real.dar": "deep dar contents", "deep/dir/README.md": "readme",
	})
	commit, err := repo.repo.CommitObject(hash)
	require.NoError(t, err)
	tree, err := commit.Tree()
	require.NoError(t, err)

	for darPath, want := range map[string]string{
		"real.dar":          "real.dar",
		"alias.dar":         "real.dar",
		"chain.dar":         "real.dar",
		"dars/nested.dar":   "dars/nested.dar",
		"linked/nested.dar": "dars/nested.dar",
		"up.dar":            "deep/real.dar",
		"REAL.dar":          "real.dar",
		"Linked/NESTED.dar": "dars/nested.dar",
		"loop.dar":          "",
		"outside.dar":       "",
		"dangling.dar":      "",
		"dars":              "",
		"real.dar/x.dar":    "",
	} {
		t.Run(darPath, func(t *testing.T) {
			got, id, ok := recordedFile(repo.repo, tree, darPath)
			require.Equal(t, want != "", ok)
			if ok {
				assert.Equal(t, want, got)
				entry, err := tree.FindEntry(want)
				require.NoError(t, err)
				assert.Equal(t, entry.Hash, id)
			}
		})
	}
}

// A file that can't be read is not a missing one, so it isn't reported as such.
func TestCheckCachedDar_reportsUnreadableDigest(t *testing.T) {
	config, dep := releaseDep(t, "release dar contents")
	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	require.NoError(t, os.Remove(DigestFile(pulled.DarFilePath)))
	require.NoError(t, os.Mkdir(DigestFile(pulled.DarFilePath), 0o755))

	err = CheckCachedDar(config, dep)
	require.ErrorIs(t, err, ErrCachedDarUnverified)
	assert.NotContains(t, err.Error(), "no recorded digest")
}
