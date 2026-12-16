package gitpuller

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testRepo struct {
	t        *testing.T
	dir      string
	repo     *git.Repository
	cloneURL string
}

// newTestRepo creates an empty local repository. With partialFetch it serves
// filtered fetches and objects by id, as a git hosting service does.
func newTestRepo(t *testing.T, partialFetch bool) *testRepo {
	t.Helper()
	t.Setenv("DPM_TEST_ALLOW_FILE_GIT", "true")

	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	require.NoError(t, err)
	r := &testRepo{t: t, dir: dir, repo: repo, cloneURL: testutil.FileCloneURL(dir)}
	if partialFetch {
		testutil.AllowPartialFetch(t, r.cloneURL)
	}
	return r
}

// commit writes files (repo-relative path to contents), commits them and moves main there.
func (r *testRepo) commit(files map[string]string) plumbing.Hash {
	r.t.Helper()
	w, err := r.repo.Worktree()
	require.NoError(r.t, err)
	for rel, contents := range files {
		abs := filepath.Join(r.dir, filepath.FromSlash(rel))
		require.NoError(r.t, os.MkdirAll(filepath.Dir(abs), 0o755))
		require.NoError(r.t, os.WriteFile(abs, []byte(contents), 0o644))
		_, err = w.Add(rel)
		require.NoError(r.t, err)
	}
	commit, err := w.Commit("commit", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@test"},
	})
	require.NoError(r.t, err)
	require.NoError(r.t, r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), commit)))
	return commit
}

// symlink adds a symlink to the next commit.
func (r *testRepo) symlink(target, name string) {
	r.t.Helper()
	require.NoError(r.t, os.Symlink(target, filepath.Join(r.dir, name)))
	w, err := r.repo.Worktree()
	require.NoError(r.t, err)
	_, err = w.Add(name)
	require.NoError(r.t, err)
}

func (r *testRepo) dep(ref, darPath string) *damlpackage.ParsedDarDependency {
	r.t.Helper()
	return mustGitDep(r.t, "git:"+r.cloneURL+"#"+ref+"?path="+darPath)
}

func newTestConfig(t *testing.T) *assistantconfig.Config {
	t.Helper()
	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())
	return config
}

func repoWasCloned(t *testing.T, config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) bool {
	t.Helper()
	workBase, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(workBase, "repo"))
	return err == nil
}

func requireDar(t *testing.T, pulled *PulledGitDar, contents string) {
	t.Helper()
	got, err := os.ReadFile(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, contents, string(got))
	digest, err := verifyCachedDar(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, digest)
}

func requireNothingCached(t *testing.T, config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency, commit plumbing.Hash) {
	t.Helper()
	cachedDar, err := config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, commit.String())
	require.NoError(t, err)
	assert.NoFileExists(t, cachedDar)
}

func TestGitDarPuller_fetchesOnlyTheDar(t *testing.T) {
	repo := newTestRepo(t, true)
	first := repo.commit(map[string]string{
		"daml/dars/loyalty.dar": "first dar",
		"README.md":             "not needed",
	})
	second := repo.commit(map[string]string{"daml/dars/loyalty.dar": "second dar"})

	require.NoError(t, repo.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewTagReferenceName("v1"), first)))
	_, err := repo.repo.CreateTag("v1-annotated", first, &git.CreateTagOptions{
		Tagger:  &object.Signature{Name: "test", Email: "test@test"},
		Message: "v1",
	})
	require.NoError(t, err)

	cases := []struct {
		name, ref, contents string
		commit              plumbing.Hash
	}{
		{"branch", "main", "second dar", second},
		{"default branch", "HEAD", "second dar", second},
		{"commit that is not a branch tip", first.String(), "first dar", first},
		{"lightweight tag", "v1", "first dar", first},
		{"annotated tag", "v1-annotated", "first dar", first},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := newTestConfig(t)
			dep := repo.dep(tc.ref, "daml/dars/loyalty.dar")

			pulled, err := New(config).PullDar(t.Context(), dep)
			require.NoError(t, err)

			assert.Equal(t, tc.commit.String(), pulled.ResolvedRef)
			requireDar(t, pulled, tc.contents)
			expected, err := config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, tc.commit.String())
			require.NoError(t, err)
			assert.Equal(t, expected, pulled.DarFilePath)
			assert.False(t, repoWasCloned(t, config, dep), "the repository must not be cloned")
		})
	}
}

// The trees of a commit are fetched once: a second dar at the same commit only
// needs its own file, even from a server that stopped serving filtered fetches.
func TestGitDarPuller_fetchesTreesOncePerCommit(t *testing.T) {
	repo := newTestRepo(t, true)
	commit := repo.commit(map[string]string{
		"dars/first.dar":  "first dar",
		"dars/second.dar": "second dar",
	})
	config := newTestConfig(t)
	puller := New(config)

	first, err := puller.PullDar(t.Context(), repo.dep(commit.String(), "dars/first.dar"))
	require.NoError(t, err)
	requireDar(t, first, "first dar")

	testutil.SetUploadPackConfig(t, repo.cloneURL, "allowFilter = false")
	dep := repo.dep(commit.String(), "dars/second.dar")
	second, err := puller.PullDar(t.Context(), dep)
	require.NoError(t, err)

	requireDar(t, second, "second dar")
	assert.False(t, repoWasCloned(t, config, dep), "the repository must not be cloned")
}

// Fetching the trees downloads neither file contents nor history.
func TestFetchCommitTrees_leavesOutFileContentsAndHistory(t *testing.T) {
	repo := newTestRepo(t, true)
	repo.commit(map[string]string{"dars/loyalty.dar": "first dar"})
	commit := repo.commit(map[string]string{"dars/loyalty.dar": "second dar"})

	objects, err := fetchCommitTrees(t.Context(), repo.cloneURL, commit)
	require.NoError(t, err)

	assert.Empty(t, objects.Blobs, "file contents must not be fetched")
	assert.Len(t, objects.Trees, 2, "expected the root tree and dars/ of one commit")
	assert.Len(t, objects.Commits, 1, "parent commits must not be fetched")
	assert.Contains(t, objects.Commits, commit)
}

func TestGitDarPuller_partialFetchMatchesClone(t *testing.T) {
	repo := newTestRepo(t, false)
	commit := repo.commit(map[string]string{"daml/dars/loyalty.dar": "dar contents"})
	dep := repo.dep("main", "daml/dars/loyalty.dar")

	cloneConfig := newTestConfig(t)
	cloned, err := PullGitDar(t.Context(), cloneConfig, dep)
	require.NoError(t, err)
	require.True(t, repoWasCloned(t, cloneConfig, dep))

	testutil.AllowPartialFetch(t, repo.cloneURL)
	partialConfig := newTestConfig(t)
	partial, err := PullGitDar(t.Context(), partialConfig, dep)
	require.NoError(t, err)
	require.False(t, repoWasCloned(t, partialConfig, dep))

	assert.Equal(t, cloned.Pulled.Digest, partial.Pulled.Digest)
	assert.Equal(t, commit.String(), partial.Pulled.ResolvedRef)
	assert.Equal(t, cloned.Pulled.ResolvedRef, partial.Pulled.ResolvedRef)
	assert.Equal(t, cloned.Pinned.Git.Ref, partial.Pinned.Git.Ref)

	partialRel, err := filepath.Rel(partialConfig.CachePath, partial.Pulled.DarFilePath)
	require.NoError(t, err)
	cloneRel, err := filepath.Rel(cloneConfig.CachePath, cloned.Pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, cloneRel, partialRel)
}

func TestGitDarPuller_partialFetchPrefersTagOverBranchLikeClone(t *testing.T) {
	for _, annotated := range []bool{false, true} {
		name := "lightweight tag"
		if annotated {
			name = "annotated tag"
		}
		t.Run(name, func(t *testing.T) {
			repo := newTestRepo(t, false)
			tagged := repo.commit(map[string]string{"loyalty.dar": "tagged dar"})
			var tagOpts *git.CreateTagOptions
			if annotated {
				tagOpts = &git.CreateTagOptions{
					Tagger:  &object.Signature{Name: "test", Email: "test@test"},
					Message: "release",
				}
			}
			_, err := repo.repo.CreateTag("release", tagged, tagOpts)
			require.NoError(t, err)
			branch := repo.commit(map[string]string{"loyalty.dar": "branch dar"})
			require.NoError(t, repo.repo.Storer.SetReference(
				plumbing.NewHashReference(plumbing.NewBranchReferenceName("release"), branch)))
			dep := repo.dep("release", "loyalty.dar")

			cloneConfig := newTestConfig(t)
			cloned, err := New(cloneConfig).PullDar(t.Context(), dep)
			require.NoError(t, err)
			require.True(t, repoWasCloned(t, cloneConfig, dep))

			testutil.AllowPartialFetch(t, repo.cloneURL)
			partialConfig := newTestConfig(t)
			partial, err := New(partialConfig).PullDar(t.Context(), dep)
			require.NoError(t, err)
			require.False(t, repoWasCloned(t, partialConfig, dep))

			assert.Equal(t, tagged.String(), cloned.ResolvedRef)
			assert.Equal(t, tagged.String(), partial.ResolvedRef)
			requireDar(t, partial, "tagged dar")
		})
	}
}

func TestGitDarPuller_clonesWhenPartialFetchIsNotServed(t *testing.T) {
	cases := []struct {
		name     string
		settings []string
	}{
		{"no filter support", nil},
		// the commit and its trees are served, the request for the file is refused
		{"objects by id refused", []string{"allowFilter = true"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newTestRepo(t, false)
			if tc.settings != nil {
				testutil.SetUploadPackConfig(t, repo.cloneURL, tc.settings...)
			}
			commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
			config := newTestConfig(t)
			dep := repo.dep("main", "loyalty.dar")

			pulled, err := New(config).PullDar(t.Context(), dep)
			require.NoError(t, err)

			assert.Equal(t, commit.String(), pulled.ResolvedRef)
			requireDar(t, pulled, "dar contents")
			assert.True(t, repoWasCloned(t, config, dep))
		})
	}
}

func TestGitDarPuller_partialFetchRefetchesTamperedDar(t *testing.T) {
	repo := newTestRepo(t, true)
	commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
	config := newTestConfig(t)
	dep := repo.dep(commit.String(), "loyalty.dar")

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))

	pulledAgain, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)

	requireDar(t, pulledAgain, "dar contents")
	assert.False(t, repoWasCloned(t, config, dep))
}

// A commit that an earlier clone already has is read from it when the repository
// can't be reached. Any other commit still reports why the fetch failed.
func TestGitDarPuller_readsExistingCloneWhenOffline(t *testing.T) {
	repo := newTestRepo(t, false)
	commit := repo.commit(map[string]string{"loyalty.dar": "dar contents", "rewards.dar": "other dar contents"})
	config := newTestConfig(t)

	cloned := repo.dep(commit.String(), "loyalty.dar")
	_, err := New(config).PullDar(t.Context(), cloned)
	require.NoError(t, err)
	require.True(t, repoWasCloned(t, config, cloned))
	require.NoError(t, os.Rename(repo.dir, repo.dir+"-offline"))

	pulled, err := New(config).PullDar(t.Context(), repo.dep(commit.String(), "rewards.dar"))
	require.NoError(t, err)
	assert.Equal(t, commit.String(), pulled.ResolvedRef)
	requireDar(t, pulled, "other dar contents")

	_, err = New(config).PullDar(t.Context(), repo.dep(strings.Repeat("a", 40), "rewards.dar"))
	require.ErrorIs(t, err, transport.ErrRepositoryNotFound)
}

// When the server answers that the path is unusable, an existing clone isn't
// checked out to look for it again.
func TestGitDarPuller_keepsPathErrorWithExistingClone(t *testing.T) {
	repo := newTestRepo(t, false)
	commit := repo.commit(map[string]string{"dars.dar/loyalty.dar": "dar contents"})
	config := newTestConfig(t)

	cloned := repo.dep(commit.String(), "dars.dar/loyalty.dar")
	_, err := New(config).PullDar(t.Context(), cloned)
	require.NoError(t, err)
	workBase, err := config.GitWorkPathForRepo(cloned.Git.CloneURL)
	require.NoError(t, err)
	// a checkout would restore this file
	clonedDar := filepath.Join(workBase, "repo", "dars.dar", "loyalty.dar")
	require.NoError(t, os.Remove(clonedDar))
	testutil.AllowPartialFetch(t, repo.cloneURL)

	_, err = New(config).PullDar(t.Context(), repo.dep(commit.String(), "dars.dar/missing.dar"))
	require.ErrorContains(t, err, "not found at commit")
	_, err = New(config).PullDar(t.Context(), repo.dep(commit.String(), "dars.dar"))
	require.ErrorContains(t, err, "is a directory")
	assert.NoFileExists(t, clonedDar)
}

// The trees of the commit say whether the dar path is usable, so these fail
// without cloning the repository.
func TestGitDarPuller_partialFetchRejectsUnusablePaths(t *testing.T) {
	repo := newTestRepo(t, true)
	commit := repo.commit(map[string]string{
		"dars.dar/loyalty.dar": "dar contents",
		"empty.dar":            "",
	})

	cases := []struct {
		name, ref, darPath, expected string
	}{
		{"missing file", "main", "dars.dar/missing.dar", "not found at commit " + commit.String()},
		{"missing directory", "main", "missing/loyalty.dar", "not found at commit " + commit.String()},
		{"path through a file", "main", "empty.dar/loyalty.dar", "not found at commit " + commit.String()},
		{"directory", "main", "dars.dar", "is a directory, expected a .dar file"},
		{"empty file", "main", "empty.dar", "is empty"},
		{"missing ref", "no-such-ref", "dars.dar/loyalty.dar", `couldn't find remote ref "no-such-ref" as branch or tag`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := newTestConfig(t)
			dep := repo.dep(tc.ref, tc.darPath)

			_, err := New(config).PullDar(t.Context(), dep)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.expected)
			assert.False(t, repoWasCloned(t, config, dep), "the repository must not be cloned")
			requireNothingCached(t, config, dep, commit)
		})
	}
}

// The clone reports an unusable path the same way, and leaves the repository unlocked.
func TestGitDarPuller_cloneRejectsUnusablePaths(t *testing.T) {
	repo := newTestRepo(t, false)
	commit := repo.commit(map[string]string{
		"dars.dar/loyalty.dar": "dar contents",
		"empty.dar":            "",
	})
	config := newTestConfig(t)

	cases := []struct {
		name, darPath, expected string
	}{
		{"missing file", "dars.dar/missing.dar", "not found at commit " + commit.String()},
		{"directory", "dars.dar", "is a directory, expected a .dar file"},
		{"empty file", "empty.dar", "is empty"},
		{"usable file", "dars.dar/loyalty.dar", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dep := repo.dep("main", tc.darPath)
			pulled, err := New(config).PullDar(t.Context(), dep)
			require.True(t, repoWasCloned(t, config, dep))

			if tc.expected == "" {
				require.NoError(t, err)
				requireDar(t, pulled, "dar contents")
			} else {
				require.ErrorContains(t, err, tc.expected)
				requireNothingCached(t, config, dep, commit)
			}

			workBase, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			unlock, err := lockRepo(ctx, workBase)
			require.NoError(t, err, "the repository must be unlocked")
			unlock()
		})
	}
}

func TestGitDarPuller_rejectsPathOutsideRepo(t *testing.T) {
	repo := newTestRepo(t, true)
	commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})

	for _, ref := range []string{"main", commit.String()} {
		config := newTestConfig(t)
		dep := repo.dep(ref, "loyalty.dar")
		dep.Git.DarPath = "../loyalty.dar"

		_, err := New(config).PullDar(t.Context(), dep)
		require.ErrorContains(t, err, "invalid git cache dar path")
		assert.False(t, repoWasCloned(t, config, dep), "the repository must not be cloned")
	}
}

// Cloning can't fix these, so they are reported without trying.
func TestGitDarPuller_partialFetchDoesNotCloneOnFinalErrors(t *testing.T) {
	// an attempt to clone either leaves a repository in the clone directory or, when it
	// fails, removes the directory
	expectNoCloneAttempt := func(t *testing.T, config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) {
		t.Helper()
		workBase, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
		require.NoError(t, err)
		cloneDir := filepath.Join(workBase, "repo")
		require.NoError(t, os.MkdirAll(cloneDir, 0o755))
		t.Cleanup(func() {
			assert.DirExists(t, cloneDir, "cloning must not be attempted")
			assert.NoDirExists(t, filepath.Join(cloneDir, ".git"), "cloning must not be attempted")
		})
	}

	t.Run("cache is not writable", func(t *testing.T) {
		repo := newTestRepo(t, true)
		commit := repo.commit(map[string]string{"dars/loyalty.dar": "dar contents"})
		config := newTestConfig(t)
		dep := repo.dep(commit.String(), "dars/loyalty.dar")
		expectNoCloneAttempt(t, config, dep)

		cachedDar, err := config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, commit.String())
		require.NoError(t, err)
		blocked := filepath.Dir(cachedDar)
		require.NoError(t, os.MkdirAll(filepath.Dir(blocked), 0o755))
		require.NoError(t, os.WriteFile(blocked, nil, 0o644))

		_, err = New(config).PullDar(t.Context(), dep)
		require.ErrorContains(t, err, "failed to cache dar from git")
	})

	for name, ref := range map[string]string{"branch": "main", "pinned commit": strings.Repeat("a", 40)} {
		t.Run("missing repository, "+name, func(t *testing.T) {
			repo := newTestRepo(t, true)
			require.NoError(t, os.RemoveAll(filepath.Join(repo.dir, ".git")))
			config := newTestConfig(t)
			dep := repo.dep(ref, "loyalty.dar")
			expectNoCloneAttempt(t, config, dep)

			_, err := New(config).PullDar(t.Context(), dep)
			require.ErrorIs(t, err, transport.ErrRepositoryNotFound)
			require.ErrorContains(t, err, "failed to fetch git repository")
		})
	}
}

// A checkout on a case-insensitive filesystem finds a path that only differs in
// case, so that decision stays with the clone.
func TestGitDarPuller_partialFetchLeavesCaseMismatchToClone(t *testing.T) {
	repo := newTestRepo(t, true)
	repo.commit(map[string]string{"dars/loyalty.dar": "dar contents"})
	config := newTestConfig(t)
	dep := repo.dep("main", "DARS/loyalty.dar")

	// whether the clone finds the file depends on the file system
	pulled, err := New(config).PullDar(t.Context(), dep)

	assert.True(t, repoWasCloned(t, config, dep))
	if err == nil {
		requireDar(t, pulled, "dar contents")
	}
}

func TestGitDarPuller_partialFetchLeavesSymlinksToClone(t *testing.T) {
	repo := newTestRepo(t, true)
	outside := filepath.Join(t.TempDir(), "secret.dar")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(repo.dir, "loyalty.dar")))
	w, err := repo.repo.Worktree()
	require.NoError(t, err)
	_, err = w.Add("loyalty.dar")
	require.NoError(t, err)
	repo.commit(map[string]string{"README.md": "readme"})

	config := newTestConfig(t)
	dep := repo.dep("main", "loyalty.dar")
	_, err = New(config).PullDar(t.Context(), dep)
	require.Error(t, err)
	assert.True(t,
		strings.Contains(err.Error(), "symlink points outside the repository") ||
			strings.Contains(err.Error(), "failed to resolve symlink"),
		"expected symlink rejection, got: %v", err,
	)
	assert.True(t, repoWasCloned(t, config, dep))
}

func TestGitDarPuller_partialFetchStopsWhenCancelled(t *testing.T) {
	repo := newTestRepo(t, true)
	commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
	config := newTestConfig(t)
	dep := repo.dep(commit.String(), "loyalty.dar")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := New(config).PullDar(ctx, dep)

	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, repoWasCloned(t, config, dep), "the repository must not be cloned")
	requireNothingCached(t, config, dep, commit)
}

// A repository that can't send the file fails the partial fetch and then the
// clone: the error is reported and nothing is cached.
func TestGitDarPuller_partialFetchWithMissingObject(t *testing.T) {
	repo := newTestRepo(t, true)
	commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
	blob := plumbing.ComputeHash(plumbing.BlobObject, []byte("dar contents")).String()
	require.NoError(t, os.Remove(filepath.Join(repo.dir, ".git", "objects", blob[:2], blob[2:])))

	config := newTestConfig(t)
	dep := repo.dep(commit.String(), "loyalty.dar")
	_, err := New(config).PullDar(t.Context(), dep)

	require.Error(t, err)
	requireNothingCached(t, config, dep, commit)
}
