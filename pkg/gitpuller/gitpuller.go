package gitpuller

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/githubrelease"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/utils"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"
	"github.com/gofrs/flock"
)

type refKind int

const (
	refKindBranch refKind = iota
	refKindTag
)

type GitDarPuller struct {
	config *assistantconfig.Config
}

type PulledGitDar struct {
	ResolvedRef string
	DarFilePath string
	Digest      string
}

func New(config *assistantconfig.Config) *GitDarPuller {
	return &GitDarPuller{config: config}
}

// DarIsCached reports whether the local cache already contains the .dar for this
// dependency and it matches the digest recorded when it was cached.
func DarIsCached(config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) bool {
	return CheckCachedDar(config, dep) == nil
}

// PullGitDarResult holds the outcome of resolving a git dependency.
type PullGitDarResult struct {
	Pinned *damlpackage.ParsedDarDependency
	Pulled *PulledGitDar
}

// PullGitDar pulls the dar and validates or computes commit pins.
func PullGitDar(ctx context.Context, config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) (*PullGitDarResult, error) {
	pulled, err := New(config).PullDar(ctx, dep)
	if err != nil {
		return nil, err
	}

	if !gitparse.GitRefIsMutable(dep.Git.Ref) && dep.Git.Ref != pulled.ResolvedRef {
		return nil, gitparse.GitPinMismatchError(dep.Git, pulled.ResolvedRef)
	}

	var pinned *damlpackage.ParsedDarDependency
	if gitparse.GitRefIsMutable(dep.Git.Ref) && !dep.Git.Release {
		pinned = dep.WithGitRef(pulled.ResolvedRef)
	}

	return &PullGitDarResult{Pinned: pinned, Pulled: pulled}, nil
}

func (p *GitDarPuller) PullDar(ctx context.Context, dep *damlpackage.ParsedDarDependency) (*PulledGitDar, error) {
	return p.pullDar(ctx, dep, "")
}

// pullDar caches the .dar of a git dependency. Unless expectedDigest is empty, a .dar
// with another digest is neither reused nor stored. The check of the cached copy, the fetch
// and the store all happen under the lock of the repository, so that concurrent
// dpm runs neither fetch the same .dar twice nor replace each other's copy.
func (p *GitDarPuller) pullDar(ctx context.Context, dep *damlpackage.ParsedDarDependency, expectedDigest string) (*PulledGitDar, error) {
	if dep == nil || dep.Git.CloneURL == nil {
		return nil, fmt.Errorf("invalid git dependency: missing clone URL")
	}
	if dep.Git.Release {
		_, _ = fmt.Fprintf(os.Stderr, "Resolving git release: downloading %s\n", gitparse.DescribeGitFetch(dep.Git))
		return p.pullReleaseDar(ctx, dep, expectedDigest)
	}

	commitSHA := dep.Git.Ref
	mutable := gitparse.GitRefIsMutable(dep.Git.Ref)
	if mutable {
		_, _ = fmt.Fprintf(os.Stderr, "Resolving git dependency: fetching %s\n", gitparse.DescribeGitFetch(dep.Git))

		var err error
		commitSHA, err = resolveRemoteCommit(ctx, dep.Git.CloneURL.String(), dep.Git.Ref)
		if err != nil {
			return nil, fetchFailedError(dep, err)
		}
	}

	cachedDar, err := p.config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, commitSHA)
	if err != nil {
		return nil, err
	}
	// a verified copy needs no lock
	if digest, err := verifyExpectedDar(cachedDar, expectedDigest); err == nil {
		return &PulledGitDar{ResolvedRef: commitSHA, DarFilePath: cachedDar, Digest: digest}, nil
	}

	if !mutable {
		_, _ = fmt.Fprintf(os.Stderr, "Resolving git dependency: fetching %s\n", gitparse.DescribeGitFetch(dep.Git))
	}

	unlock, workBase, err := p.lockRepoOf(ctx, dep)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// another dpm may have stored the dar while this one waited for the lock
	if digest, ok := reuseCachedDar(cachedDar, expectedDigest); ok {
		return &PulledGitDar{ResolvedRef: commitSHA, DarFilePath: cachedDar, Digest: digest}, nil
	}

	contents, commitSHA, err := p.openDar(ctx, dep, workBase, commitSHA)
	if err != nil {
		return nil, err
	}
	defer func() { _ = contents.Close() }()

	return p.storeRepoDar(dep, commitSHA, contents, expectedDigest)
}

// storeRepoDar caches contents as the .dar of dep at a commit.
func (p *GitDarPuller) storeRepoDar(dep *damlpackage.ParsedDarDependency, commitSHA string, contents io.Reader, expectedDigest string) (*PulledGitDar, error) {
	cachedDar, err := p.config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, commitSHA)
	if err != nil {
		return nil, err
	}

	buffered := bufio.NewReader(contents)
	if _, err := buffered.Peek(1); errors.Is(err, io.EOF) {
		return nil, fmt.Errorf(
			"dar file %q at commit %s in %s is empty; ensure the repository contains a non-empty pre-built .dar at that path",
			dep.Git.DarPath, commitSHA, dep.Git.CloneURL,
		)
	}
	digest, err := storeDar(cachedDar, buffered, acceptExpectedDigest(dep, expectedDigest))
	if err != nil {
		return nil, fmt.Errorf("failed to cache dar from git: %w", err)
	}
	return &PulledGitDar{ResolvedRef: commitSHA, DarFilePath: cachedDar, Digest: digest}, nil
}

// openDar opens the .dar of dep at a commit, cloning the repository only if it
// can't be fetched on its own. If the repository can't be reached, a clone that
// already has the commit is used. It returns the commit the contents are from: a
// clone resolves a branch or tag again, so it may have moved since.
// The caller holds the lock of the repository, whose work directory is workBase.
func (p *GitDarPuller) openDar(ctx context.Context, dep *damlpackage.ParsedDarDependency, workBase, commitSHA string) (io.ReadCloser, string, error) {
	contents, err := fetchDarOnly(ctx, dep, commitSHA)
	if err == nil {
		return contents, commitSHA, nil
	}
	if ctx.Err() != nil {
		return nil, "", fetchFailedError(dep, ctx.Err())
	}
	var cloneRequired *cloneRequiredError
	if !errors.As(err, &cloneRequired) {
		var fetchFailed *fetchError
		if errors.As(err, &fetchFailed) && p.cloneHasCommit(dep) {
			return p.openDarFromClone(ctx, dep, workBase)
		}
		return nil, "", err
	}
	if !errors.Is(err, errPartialFetchUnsupported) {
		_, _ = fmt.Fprintf(os.Stderr, "Couldn't fetch only the dar file, cloning the repository instead: %v\n", err)
	}
	return p.openDarFromClone(ctx, dep, workBase)
}

// cloneHasCommit reports whether dep is pinned to a commit that an existing clone
// of its repository has, so that its .dar can be read without the network.
func (p *GitDarPuller) cloneHasCommit(dep *damlpackage.ParsedDarDependency) bool {
	if !plumbing.IsHash(dep.Git.Ref) {
		return false
	}
	workBase, err := p.config.GitWorkPathForRepo(dep.Git.CloneURL)
	if err != nil {
		return false
	}
	repo, err := git.PlainOpen(filepath.Join(workBase, "repo"))
	if err != nil {
		return false
	}
	_, err = repo.CommitObject(plumbing.NewHash(dep.Git.Ref))
	return err == nil
}

// openDarFromClone opens the .dar of dep in a clone of the repository, and returns
// the commit it is from. The caller holds the lock of the repository until it has
// closed the file.
func (p *GitDarPuller) openDarFromClone(ctx context.Context, dep *damlpackage.ParsedDarDependency, workBase string) (io.ReadCloser, string, error) {
	repo, commitSHA, err := p.cloneOrOpen(ctx, workBase, dep.Git.CloneURL.String(), dep.Git.Ref)
	if err != nil {
		return nil, "", fetchFailedError(dep, err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		return nil, "", err
	}

	sourceDar, err := gitparse.JoinRepoRelativeDarPath(worktree.Filesystem.Root(), dep.Git.DarPath)
	if err != nil {
		return nil, "", fmt.Errorf("git dependency %q: %w", dep.Git.DarPath, err)
	}
	if _, err := os.Lstat(sourceDar); errors.Is(err, os.ErrNotExist) {
		return nil, "", darNotFoundError(dep, commitSHA)
	}
	if err := damlpackage.RejectSymlinkOutsideRoot(worktree.Filesystem.Root(), sourceDar); err != nil {
		return nil, "", fmt.Errorf("git dependency %q: %w", dep.Git.DarPath, err)
	}
	sourceDar, err = restoreWorktreeDar(repo, commitSHA, dep.Git.DarPath, worktree.Filesystem.Root(), sourceDar)
	if err != nil {
		return nil, "", fmt.Errorf("git dependency %q: %w", dep.Git.DarPath, err)
	}
	info, err := os.Stat(sourceDar)
	if err != nil {
		return nil, "", err
	}
	if info.IsDir() {
		return nil, "", darIsDirectoryError(dep, commitSHA)
	}

	file, err := os.Open(sourceDar)
	if err != nil {
		return nil, "", err
	}
	return file, commitSHA, nil
}

// fetchError is a failure to get something from the repository, as opposed to the
// repository not having a usable .dar at the path.
type fetchError struct {
	dep *damlpackage.ParsedDarDependency
	err error
}

func (e *fetchError) Error() string {
	return fmt.Sprintf("failed to fetch git repository %s (ref %q): %v", e.dep.Git.CloneURL, e.dep.Git.Ref, e.err)
}
func (e *fetchError) Unwrap() error { return e.err }

func fetchFailedError(dep *damlpackage.ParsedDarDependency, err error) error {
	return &fetchError{dep: dep, err: err}
}

func darNotFoundError(dep *damlpackage.ParsedDarDependency, commitSHA string) error {
	return fmt.Errorf(
		"dar file %q not found at commit %s in %s; ensure the repository contains a pre-built .dar at that path",
		dep.Git.DarPath, commitSHA, dep.Git.CloneURL,
	)
}

func darIsDirectoryError(dep *damlpackage.ParsedDarDependency, commitSHA string) error {
	return fmt.Errorf("dar path %q at commit %s in %s is a directory, expected a .dar file", dep.Git.DarPath, commitSHA, dep.Git.CloneURL)
}

func (p *GitDarPuller) pullReleaseDar(ctx context.Context, dep *damlpackage.ParsedDarDependency, expectedDigest string) (*PulledGitDar, error) {
	asset := strings.TrimSpace(dep.Git.DarPath)
	if asset == "" {
		return nil, fmt.Errorf(
			"git release %q has no asset; run dpm update to expand release dependencies",
			dep.Git.Ref,
		)
	}

	cachedDar, err := p.config.CachePathForGitRelease(dep.Git.CloneURL, dep.Git.Ref, asset)
	if err != nil {
		return nil, err
	}
	if err := utils.EnsureDirs(filepath.Dir(cachedDar)); err != nil {
		return nil, err
	}

	// a verified copy needs no lock
	if digest, err := verifyExpectedDar(cachedDar, expectedDigest); err == nil {
		return &PulledGitDar{ResolvedRef: dep.Git.Ref, DarFilePath: cachedDar, Digest: digest}, nil
	}

	unlock, _, err := p.lockRepoOf(ctx, dep)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// another dpm may have stored the dar while this one waited for the lock
	if digest, ok := reuseCachedDar(cachedDar, expectedDigest); ok {
		return &PulledGitDar{ResolvedRef: dep.Git.Ref, DarFilePath: cachedDar, Digest: digest}, nil
	}

	downloadDir, err := os.MkdirTemp(filepath.Dir(cachedDar), ".download-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(downloadDir) }()

	darPath, err := githubrelease.DownloadAsset(ctx, dep.Git.CloneURL, dep.Git.Ref, asset, downloadDir)
	if err != nil {
		return nil, fmt.Errorf("failed to download release asset %q (release %q): %w", asset, dep.Git.Ref, err)
	}
	accept := acceptSameReleaseAsset(dep, cachedDar)
	if expectedDigest != "" {
		// the caller knows better than the cache which digest is the right one
		accept = acceptExpectedDigest(dep, expectedDigest)
	}
	digest, err := storeDarFile(cachedDar, darPath, accept)
	if err != nil {
		return nil, err
	}

	return &PulledGitDar{
		ResolvedRef: dep.Git.Ref,
		DarFilePath: cachedDar,
		Digest:      digest,
	}, nil
}

// lockRepoOf locks the work directory of the dependency's repository, which also
// guards its cached dars, and returns that directory.
func (p *GitDarPuller) lockRepoOf(ctx context.Context, dep *damlpackage.ParsedDarDependency) (unlock func(), workBase string, err error) {
	workBase, err = p.config.GitWorkPathForRepo(dep.Git.CloneURL)
	if err != nil {
		return nil, "", err
	}
	if err := utils.EnsureDirs(workBase); err != nil {
		return nil, "", err
	}
	unlock, err = lockRepo(ctx, workBase)
	return unlock, workBase, err
}

// lockRepo exclusively locks the shared clone directory until the returned
// function runs. The lock is also released if the process exits.
func lockRepo(ctx context.Context, workBase string) (func(), error) {
	fileLock := flock.New(filepath.Join(workBase, ".lock"))
	if _, err := fileLock.TryLockContext(ctx, 50*time.Millisecond); err != nil {
		return nil, fmt.Errorf("failed to lock git repository work directory: %w", err)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			_ = fileLock.Unlock()
		})
	}, nil
}

func (p *GitDarPuller) cloneOrOpen(ctx context.Context, workBase, cloneURL, ref string) (*git.Repository, string, error) {
	repoPath := filepath.Join(workBase, "repo")
	if _, err := os.Stat(filepath.Join(repoPath, ".git")); err == nil {
		repo, err := git.PlainOpen(repoPath)
		if err != nil {
			return nil, "", err
		}
		if !strings.HasPrefix(cloneURL, "file://") {
			if plumbing.IsHash(ref) {
				if err := p.ensureCommitPresent(ctx, repo, cloneURL, ref); err != nil {
					return nil, "", err
				}
			} else if err := p.fetchRef(ctx, repo, cloneURL, ref); err != nil {
				return nil, "", err
			}
		}
		commitSHA, err := resolveCommit(repo, ref)
		if err != nil {
			return nil, "", err
		}
		if err := checkoutCommit(repo, commitSHA); err != nil {
			return nil, "", err
		}
		return repo, commitSHA, nil
	}

	cloneOpts := &git.CloneOptions{URL: cloneURL, Depth: 1}
	if !plumbing.IsHash(ref) && ref != "HEAD" {
		kind, err := resolveRefType(ctx, cloneURL, ref)
		if err != nil {
			return nil, "", err
		}
		cloneOpts.SingleBranch = true
		switch kind {
		case refKindBranch:
			cloneOpts.ReferenceName = plumbing.NewBranchReferenceName(ref)
		case refKindTag:
			cloneOpts.ReferenceName = plumbing.NewTagReferenceName(ref)
		}
	}

	repo, err := git.PlainCloneContext(ctx, repoPath, false, cloneOpts)
	if err != nil {
		_ = os.RemoveAll(repoPath)
		return nil, "", err
	}
	if !strings.HasPrefix(cloneURL, "file://") && plumbing.IsHash(ref) {
		if err := p.ensureCommitPresent(ctx, repo, cloneURL, ref); err != nil {
			return nil, "", err
		}
	}

	commitSHA, err := resolveCommit(repo, ref)
	if err != nil {
		return nil, "", err
	}
	if err := checkoutCommit(repo, commitSHA); err != nil {
		return nil, "", err
	}

	return repo, commitSHA, nil
}

// resolveRemoteCommit returns the commit a remote branch or tag points at (like
// git ls-remote). A tag wins over a branch of the same name, as it does when
// resolveCommit resolves the name in a clone. HEAD is the remote's default branch.
func resolveRemoteCommit(ctx context.Context, cloneURL, ref string) (string, error) {
	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{
		Name: "origin",
		URLs: []string{cloneURL},
	})

	refs, err := remote.ListContext(ctx, &git.ListOptions{PeelingOption: git.AppendPeeled})
	if err != nil {
		return "", fmt.Errorf("couldn't list remote refs for %q: %w", ref, err)
	}
	byName := make(map[plumbing.ReferenceName]*plumbing.Reference, len(refs))
	for _, r := range refs {
		byName[r.Name()] = r
	}

	// an annotated tag is listed twice: the tag object, and the commit it points at as "<tag>^{}"
	candidates := []plumbing.ReferenceName{
		plumbing.ReferenceName(plumbing.NewTagReferenceName(ref).String() + "^{}"),
		plumbing.NewTagReferenceName(ref),
		plumbing.NewBranchReferenceName(ref),
	}
	if ref == "HEAD" {
		candidates = []plumbing.ReferenceName{plumbing.HEAD}
	}
	for _, name := range candidates {
		r, ok := byName[name]
		if ok && r.Type() == plumbing.SymbolicReference {
			r, ok = byName[r.Target()]
		}
		if ok && r.Type() == plumbing.HashReference {
			return r.Hash().String(), nil
		}
	}
	return "", fmt.Errorf("couldn't find remote ref %q as branch or tag", ref)
}

// resolveRefType classifies a remote ref as a branch or tag (like git ls-remote).
func resolveRefType(ctx context.Context, cloneURL, ref string) (refKind, error) {
	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{
		Name: "origin",
		URLs: []string{cloneURL},
	})

	refs, err := remote.ListContext(ctx, &git.ListOptions{})
	if err != nil {
		return 0, fmt.Errorf("couldn't list remote refs for %q: %w", ref, err)
	}

	branchName := plumbing.NewBranchReferenceName(ref)
	tagName := plumbing.NewTagReferenceName(ref)

	var hasBranch, hasTag bool
	for _, r := range refs {
		switch r.Name() {
		case branchName:
			hasBranch = true
		case tagName:
			hasTag = true
		}
	}

	if hasBranch {
		return refKindBranch, nil
	}
	if hasTag {
		return refKindTag, nil
	}
	return 0, fmt.Errorf("couldn't find remote ref %q as branch or tag", ref)
}

func (p *GitDarPuller) ensureCommitPresent(ctx context.Context, repo *git.Repository, cloneURL, commit string) error {
	if _, err := repo.CommitObject(plumbing.NewHash(commit)); err == nil {
		return nil
	}
	return p.fetchCommitHash(ctx, repo, cloneURL, commit)
}

func (p *GitDarPuller) fetchCommitHash(ctx context.Context, repo *git.Repository, cloneURL, commit string) error {
	remote, err := repo.Remote("origin")
	if err != nil {
		return err
	}
	spec := config.RefSpec(fmt.Sprintf("+%s:refs/dpm/pinned/%s", commit, commit))
	err = remote.FetchContext(ctx, &git.FetchOptions{
		RemoteURL: cloneURL,
		RefSpecs:  []config.RefSpec{spec},
		Depth:     1,
	})
	if !isFetchOK(err) {
		return fmt.Errorf("couldn't fetch commit %q: %w", commit, err)
	}
	return nil
}

func (p *GitDarPuller) fetchRef(ctx context.Context, repo *git.Repository, cloneURL, ref string) error {
	if plumbing.IsHash(ref) {
		return p.fetchCommitHash(ctx, repo, cloneURL, ref)
	}

	kind, err := resolveRefType(ctx, cloneURL, ref)
	if err != nil {
		return err
	}

	var spec config.RefSpec
	switch kind {
	case refKindBranch:
		spec = config.RefSpec(fmt.Sprintf("+refs/heads/%s:refs/heads/%s", ref, ref))
	case refKindTag:
		spec = config.RefSpec(fmt.Sprintf("+refs/tags/%s:refs/tags/%s", ref, ref))
	default:
		return fmt.Errorf("couldn't classify remote ref %q", ref)
	}

	remote, err := repo.Remote("origin")
	if err != nil {
		return err
	}
	err = remote.FetchContext(ctx, &git.FetchOptions{
		RemoteURL: cloneURL,
		RefSpecs:  []config.RefSpec{spec},
		Depth:     1,
	})
	if !isFetchOK(err) {
		return fmt.Errorf("couldn't fetch remote ref %q: %w", ref, err)
	}
	return nil
}

func isFetchOK(err error) bool {
	return err == nil || errors.Is(err, git.NoErrAlreadyUpToDate)
}

func resolveCommit(repo *git.Repository, ref string) (string, error) {
	if plumbing.IsHash(ref) {
		return ref, nil
	}

	hash, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return "", fmt.Errorf("couldn't resolve ref %q: %w", ref, err)
	}
	return hash.String(), nil
}

// restoreWorktreeDar returns the checked-out file that darPath leads to, after making
// sure it has the contents that the commit records. go-git tells whether a file
// changed from its size and modification time, so a checkout can leave altered
// contents in place; such a file is removed and checked out again. A path that
// doesn't lead to a regular file of the commit (for example through a submodule)
// can't be compared, and sourceDar is returned as it is.
func restoreWorktreeDar(repo *git.Repository, commitSHA, darPath, worktreeRoot, sourceDar string) (string, error) {
	commit, err := repo.CommitObject(plumbing.NewHash(commitSHA))
	if err != nil {
		return "", err
	}
	tree, err := commit.Tree()
	if err != nil {
		return "", err
	}
	recordedPath, id, ok := recordedFile(repo, tree, darPath)
	if !ok {
		return sourceDar, nil
	}
	recordedDar := filepath.Join(worktreeRoot, filepath.FromSlash(recordedPath))

	matches, err := fileIsBlob(recordedDar, id)
	if matches {
		return recordedDar, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Remove(recordedDar); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := checkoutCommit(repo, commitSHA); err != nil {
		return "", err
	}
	matches, err = fileIsBlob(recordedDar, id)
	if err != nil {
		return "", err
	}
	if !matches {
		return "", fmt.Errorf("the local clone doesn't hold the file recorded at commit %s", commitSHA)
	}
	return recordedDar, nil
}

// maxSymlinks bounds how many symlinks recordedFile follows, as they may form a loop.
const maxSymlinks = 40

// recordedFile finds the regular file that darPath leads to in tree, following the
// symlinks that the commit records, and returns its path and blob id. Names may
// differ in case: the caller has found the file on disk, so the filesystem allows it.
func recordedFile(repo *git.Repository, tree *object.Tree, darPath string) (string, plumbing.Hash, bool) {
	pending := strings.Split(path.Clean(filepath.ToSlash(darPath)), "/")
	var walked []string
	for followed := 0; len(pending) > 0; {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if len(walked) == 0 {
				return "", plumbing.ZeroHash, false
			}
			walked = walked[:len(walked)-1]
			continue
		}

		dir := tree
		if len(walked) > 0 {
			var err error
			if dir, err = tree.Tree(path.Join(walked...)); err != nil {
				return "", plumbing.ZeroHash, false
			}
		}
		entry := findEntryIgnoringCase(dir, name)
		if entry == nil {
			return "", plumbing.ZeroHash, false
		}
		switch entry.Mode {
		case filemode.Regular, filemode.Executable:
			return path.Join(append(walked, entry.Name)...), entry.Hash, len(pending) == 0
		case filemode.Dir:
			walked = append(walked, entry.Name)
		case filemode.Symlink:
			target, err := readBlob(repo, entry.Hash)
			target = filepath.ToSlash(target) // links committed on Windows may have backslashes
			if followed++; err != nil || followed > maxSymlinks || path.IsAbs(target) {
				return "", plumbing.ZeroHash, false
			}
			pending = append(strings.Split(target, "/"), pending...)
		default:
			return "", plumbing.ZeroHash, false
		}
	}
	return "", plumbing.ZeroHash, false
}

// findEntryIgnoringCase returns the entry of dir called name, or else the only one
// whose name differs just in case.
func findEntryIgnoringCase(dir *object.Tree, name string) *object.TreeEntry {
	for i := range dir.Entries {
		if dir.Entries[i].Name == name {
			return &dir.Entries[i]
		}
	}
	var found *object.TreeEntry
	for i := range dir.Entries {
		if strings.EqualFold(dir.Entries[i].Name, name) {
			if found != nil {
				return nil
			}
			found = &dir.Entries[i]
		}
	}
	return found
}

func readBlob(repo *git.Repository, id plumbing.Hash) (string, error) {
	blob, err := repo.BlobObject(id)
	if err != nil {
		return "", err
	}
	r, err := blob.Reader()
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	contents, err := io.ReadAll(r)
	return string(contents), err
}

// fileIsBlob reports whether the file at path has the contents of the git blob id.
func fileIsBlob(path string, id plumbing.Hash) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if info.IsDir() {
		return false, nil
	}

	h := plumbing.NewHasher(plumbing.BlobObject, info.Size())
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return h.Sum() == id, nil
}

func checkoutCommit(repo *git.Repository, commitSHA string) error {
	worktree, err := repo.Worktree()
	if err != nil {
		return err
	}
	hash := plumbing.NewHash(commitSHA)
	return worktree.Checkout(&git.CheckoutOptions{Hash: hash, Force: true})
}
