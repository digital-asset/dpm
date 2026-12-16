package packagelock

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/gitpuller"
	"daml.com/x/assistant/pkg/utils/stringset"
)

func addGitDarToDiffableMap(m map[string]stringset.StringSet, u *url.URL) {
	k := gitparse.GitLockKey(u)
	if _, ok := m[k]; !ok {
		m[k] = make(stringset.StringSet)
	}
	m[k].Add(gitparse.GitRefFromURI(u))
}

// LocateGitDars points every locked git .dar at its file in the local cache and checks
// the ones that have a digest against it. The path in the lockfile is not used: it may
// have been written on another machine, or for another DPM_HOME.
func (l *PackageLock) LocateGitDars(config *assistantconfig.Config) error {
	for _, d := range l.Dars {
		if d == nil || d.URI == nil || d.URI.Scheme != "git" {
			continue
		}
		cachedDar, err := cachedGitDarPath(config, d.URI)
		if err != nil {
			return fmt.Errorf("git dependency %q in %s: %w", d.URI.String(), assistantconfig.DpmLockFileName, err)
		}
		d.Path = cachedDar
		if d.Digest != "" {
			if err := verifyLockedGitDar(d); err != nil {
				return err
			}
		}
	}
	return nil
}

func cachedGitDarPath(config *assistantconfig.Config, uri *url.URL) (string, error) {
	git, err := gitparse.GitSourceFromURI(uri)
	if err != nil {
		return "", err
	}
	cachedDar, err := gitpuller.CachedDarPath(config, git)
	if err != nil {
		return "", err
	}
	return filepath.Abs(cachedDar)
}

func verifyLockedGitDar(d *Dar) error {
	relock := fmt.Sprintf("delete %s and run 'dpm versions --active' with %s=true",
		assistantconfig.DpmLockFileName, assistantconfig.DpmLockfileEnabledEnvVar)

	digest, err := gitpuller.FileDigest(d.Path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf(
			"git dependency %q is locked in %s but not installed. Run 'dpm install package'; "+
				"if that doesn't install it, daml.yaml has changed since it was locked: %s",
			d.URI.String(), assistantconfig.DpmLockFileName, relock,
		)
	}
	if err != nil {
		return fmt.Errorf("git dependency %q: couldn't read locked dar: %w", d.URI.String(), err)
	}
	if digest != d.Digest {
		return fmt.Errorf(
			"git dependency %q has digest %s but %s expects %s. Delete %s and %s and run 'dpm install package' to fetch it again; "+
				"if this error comes back, the file has changed upstream, and to accept the new one, %s",
			d.URI.String(), digest, assistantconfig.DpmLockFileName, d.Digest,
			d.Path, gitpuller.DigestFile(d.Path), relock,
		)
	}
	return nil
}

// gitDigestKey identifies a locked git .dar by repository, path and resolved ref.
func gitDigestKey(u *url.URL) string {
	git, err := gitparse.GitSourceFromURI(u)
	if err != nil {
		return u.String()
	}
	return fmt.Sprintf("%s release=%t ref=%q path=%q", git.CloneURL, git.Release, git.Ref, git.DarPath)
}

func gitRefIgnorableForSync(key, ref string) bool {
	return strings.HasPrefix(key, "git://") && gitparse.GitRefIsMutable(ref)
}
