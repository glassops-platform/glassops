package gitref

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// fullSHA is what a commit id must look like to be passed to git as an argument. It keeps a
// value that came from the environment from being read as an option.
var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func checkSHA(name, v string) error {
	if !fullSHA.MatchString(v) {
		return fmt.Errorf("%s %q is not a full commit id", name, v)
	}
	return nil
}

// ShowPrefix returns the path of dir below the repository root, with a trailing slash, such as
// "packages/core/". It is "" when dir is the root.
func ShowPrefix(run Runner, dir string) (string, error) {
	out, err := run(dir, "rev-parse", "--show-prefix")
	if err != nil {
		return "", fmt.Errorf("git rev-parse --show-prefix: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// ChangedFiles returns the files that differ between the trees of base and commit, as paths
// from the repository root. It is the net change, so a file edited and then reverted between
// the two is not listed. Renames are off, so a moved file is listed at both its old and its
// new path. Both arguments must be full commit ids.
func ChangedFiles(run Runner, dir, base, commit string) ([]string, error) {
	if err := checkSHA("base", base); err != nil {
		return nil, err
	}
	if err := checkSHA("commit", commit); err != nil {
		return nil, err
	}
	out, err := run(dir, "diff", "--name-only", "--no-renames", "-z", base, commit)
	if err != nil {
		return nil, fmt.Errorf("git diff %s %s: %w", base, commit, err)
	}
	return splitNUL(out), nil
}

// FilesAt returns every file in the tree of commit, as paths from the repository root.
func FilesAt(run Runner, dir, commit string) ([]string, error) {
	if err := checkSHA("commit", commit); err != nil {
		return nil, err
	}
	out, err := run(dir, "ls-tree", "-r", "--full-tree", "--name-only", "-z", commit)
	if err != nil {
		return nil, fmt.Errorf("git ls-tree %s: %w", commit, err)
	}
	return splitNUL(out), nil
}

// ReadAt returns the content of the file at repoPath, a path from the repository root, in the
// tree of commit. found is false when the commit has no such file, which is not an error.
func ReadAt(run Runner, dir, commit, repoPath string) (content string, found bool, err error) {
	if err := checkSHA("commit", commit); err != nil {
		return "", false, err
	}
	if repoPath == "" || strings.HasPrefix(repoPath, "-") || strings.HasPrefix(repoPath, ":") {
		return "", false, fmt.Errorf("cannot read %q from a commit", repoPath)
	}
	listed, err := run(dir, "ls-tree", "--full-tree", "--name-only", commit, "--", repoPath)
	if err != nil {
		return "", false, fmt.Errorf("git ls-tree %s %s: %w", commit, repoPath, err)
	}
	if strings.TrimSpace(listed) == "" {
		return "", false, nil
	}
	out, err := run(dir, "show", commit+":"+repoPath)
	if err != nil {
		return "", false, fmt.Errorf("git show %s:%s: %w", commit, repoPath, err)
	}
	return out, true, nil
}

// RemoteHasDeployedTag asks remote, with git ls-remote, whether it holds the deployed tag of
// target. It makes one network call.
func RemoteHasDeployedTag(run Runner, dir, remote, target string) (bool, error) {
	tag, err := DeployedTag(target)
	if err != nil {
		return false, err
	}
	if remote == "" {
		remote = DefaultRemote
	}
	if strings.HasPrefix(remote, "-") {
		return false, errors.New("remote name starts with -")
	}
	ref := "refs/tags/" + tag
	out, err := run(dir, "ls-remote", "--tags", remote, ref)
	if err != nil {
		return false, fmt.Errorf("git ls-remote %s %s: %w", remote, ref, err)
	}
	return strings.TrimSpace(out) != "", nil
}

func splitNUL(s string) []string {
	var out []string
	for _, p := range strings.Split(s, "\x00") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
