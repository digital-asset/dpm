package gitpuller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/utils"
)

// digestFileSuffix names the file next to a cached .dar that records its digest.
const digestFileSuffix = ".digest"

var (
	// ErrDarNotCached reports that the cache has no .dar for a dependency.
	ErrDarNotCached = errors.New("dar is not cached")
	// ErrCachedDarUnverified reports a cached .dar with a missing or different recorded digest.
	ErrCachedDarUnverified = errors.New("cached dar failed verification")
)

// StoreDar writes r to cachedDar and records its digest next to it. Every .dar
// entering the git cache goes through here. The digest is published before the
// .dar, so a reader that takes no lock never finds a new .dar next to the digest
// of an older one.
func StoreDar(cachedDar string, r io.Reader) (string, error) {
	return storeDar(cachedDar, r, nil)
}

// storeDar is StoreDar with a say in what gets stored: when accept returns an error
// for the digest of r, the cache is left as it was and that error is returned.
func storeDar(cachedDar string, r io.Reader, accept func(digest string) error) (string, error) {
	if err := utils.EnsureDirs(filepath.Dir(cachedDar)); err != nil {
		return "", err
	}
	staged, err := os.CreateTemp(filepath.Dir(cachedDar), ".staged-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(staged.Name()) }()

	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(staged, h), r)
	if closeErr := staged.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}

	digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if accept != nil {
		if err := accept(digest); err != nil {
			return "", err
		}
	}
	if err := recordDigest(cachedDar, digest); err != nil {
		return "", err
	}
	if err := utils.AtomicCopyFile(staged.Name(), cachedDar); err != nil {
		return "", err
	}
	return digest, nil
}

func recordDigest(cachedDar, digest string) error {
	return utils.AtomicWriteFile(DigestFile(cachedDar), strings.NewReader(digest+"\n"))
}

func storeDarFile(cachedDar, sourceDar string, accept func(digest string) error) (string, error) {
	in, err := os.Open(sourceDar)
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	return storeDar(cachedDar, in, accept)
}

// acceptSameReleaseAsset accepts a downloaded release asset unless the cache has
// recorded another digest for it. A commit always has the same files, but the assets
// of a release can be replaced, and the digest recorded first is what tells. A copy
// without one (cached by an older dpm) can't tell which file is right, so it is
// replaced with a warning.
func acceptSameReleaseAsset(dep *damlpackage.ParsedDarDependency, cachedDar string) func(digest string) error {
	return func(digest string) error {
		digestFile := DigestFile(cachedDar)
		recorded, err := os.ReadFile(digestFile)
		if errors.Is(err, os.ErrNotExist) {
			if info, err := os.Stat(cachedDar); err != nil || info.Size() == 0 {
				return nil
			}
			if cached, err := FileDigest(cachedDar); err == nil && cached != digest {
				_, _ = fmt.Fprintf(os.Stderr, "Warning: git release asset %q differs from the cached copy it replaces: its digest was %s and is now %s\n",
					gitparse.FormatGitYamlLine(dep.Git), cached, digest)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("couldn't read the recorded digest of %q: %w", gitparse.FormatGitYamlLine(dep.Git), err)
		}
		expected := strings.TrimSpace(string(recorded))
		if digest == expected {
			return nil
		}
		return fmt.Errorf(
			"git release asset %q changed upstream since it was cached: its digest was %s and is now %s; "+
				"to accept the new file, delete %s and %s and run 'dpm install package'",
			gitparse.FormatGitYamlLine(dep.Git), expected, digest, cachedDar, digestFile,
		)
	}
}

// verifyCachedDar returns the digest of cachedDar after checking it against the
// digest recorded by StoreDar. A .dar cached without a recorded digest is unverified.
func verifyCachedDar(cachedDar string) (string, error) {
	info, err := os.Stat(cachedDar)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", ErrDarNotCached
	}
	recorded, err := os.ReadFile(DigestFile(cachedDar))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: no recorded digest for %s", ErrCachedDarUnverified, cachedDar)
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrCachedDarUnverified, err)
	}
	digest, err := FileDigest(cachedDar)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrCachedDarUnverified, err)
	}
	if expected := strings.TrimSpace(string(recorded)); digest != expected {
		return "", fmt.Errorf("%w: %s has digest %s but its recorded digest is %s", ErrCachedDarUnverified, cachedDar, digest, expected)
	}
	return digest, nil
}

// DigestFile returns the file that records the digest of a cached .dar.
func DigestFile(cachedDar string) string {
	return cachedDar + digestFileSuffix
}

// CachedDarPath returns where the cache keeps the .dar of a git dependency.
func CachedDarPath(config *assistantconfig.Config, git gitparse.GitSource) (string, error) {
	if git.Release {
		return config.CachePathForGitRelease(git.CloneURL, git.Ref, git.DarPath)
	}
	return config.CachePathForGitDependency(git.CloneURL, git.DarPath, git.Ref)
}

func cachedDarPath(config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) (string, error) {
	if config == nil || dep == nil || dep.Git.CloneURL == nil {
		return "", ErrDarNotCached
	}
	return CachedDarPath(config, dep.Git)
}

// CheckCachedDar returns nil when the cache holds the .dar for this dependency and it
// matches its recorded digest. The error is ErrDarNotCached when there is no usable
// file and wraps ErrCachedDarUnverified when the file can't be trusted.
func CheckCachedDar(config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) error {
	cachedDar, err := cachedDarPath(config, dep)
	if err != nil {
		return ErrDarNotCached
	}
	_, err = verifyCachedDar(cachedDar)
	return err
}

// verifyExpectedDar is verifyCachedDar for a caller that knows which digest the .dar
// must have. An empty expectedDigest accepts any verified .dar.
func verifyExpectedDar(cachedDar, expectedDigest string) (string, error) {
	digest, err := verifyCachedDar(cachedDar)
	if err != nil {
		return "", err
	}
	if expectedDigest != "" && digest != expectedDigest {
		return "", fmt.Errorf("%w: %s has digest %s, expected %s", ErrCachedDarUnverified, cachedDar, digest, expectedDigest)
	}
	return digest, nil
}

// reuseCachedDar returns the digest of a cached .dar that passes verifyExpectedDar.
// One without a valid recorded digest is also reused if it has the expected digest,
// which is then recorded. Any other is reported and left in place: the caller fetches
// it again, and storeDar replaces it once the new copy has arrived. The caller holds
// the lock of the repository.
func reuseCachedDar(cachedDar, expectedDigest string) (string, bool) {
	digest, err := verifyExpectedDar(cachedDar, expectedDigest)
	if err == nil {
		return digest, true
	}
	if !errors.Is(err, ErrCachedDarUnverified) {
		return "", false
	}
	if expectedDigest != "" {
		if digest, digestErr := FileDigest(cachedDar); digestErr == nil && digest == expectedDigest {
			recordErr := recordDigest(cachedDar, digest)
			if recordErr == nil {
				return digest, true
			}
			err = recordErr
		}
	}
	_, _ = fmt.Fprintf(os.Stderr, "Fetching cached dar again: %v\n", err)
	return "", false
}

// acceptExpectedDigest accepts a fetched .dar only if it has expectedDigest. An empty
// one accepts any.
func acceptExpectedDigest(dep *damlpackage.ParsedDarDependency, expectedDigest string) func(digest string) error {
	return func(digest string) error {
		if expectedDigest == "" || digest == expectedDigest {
			return nil
		}
		return DigestMismatchError(gitparse.FormatGitYamlLine(dep.Git), expectedDigest, digest)
	}
}

// PullDarExpecting pulls a dar that must have expectedDigest (for example the digest
// recorded in dpm.lock). A cached copy with another digest is fetched again, and only
// replaced if the fetched one has expectedDigest. An empty expectedDigest skips the check.
func (p *GitDarPuller) PullDarExpecting(ctx context.Context, dep *damlpackage.ParsedDarDependency, expectedDigest string) (*PulledGitDar, error) {
	return p.pullDar(ctx, dep, expectedDigest)
}

// DigestMismatchError reports a git dependency whose .dar differs from the locked digest.
func DigestMismatchError(dependency, expected, got string) error {
	return fmt.Errorf(
		"git dependency %q has digest %s but %s expects %s; "+
			"if the dependency was changed on purpose, delete %s and run 'dpm versions --active' with %s=true to record the new digest",
		dependency, got, assistantconfig.DpmLockFileName, expected,
		assistantconfig.DpmLockFileName, assistantconfig.DpmLockfileEnabledEnvVar,
	)
}

// FileDigest returns the sha256 digest of the file at path, as "sha256:<hex>".
func FileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
