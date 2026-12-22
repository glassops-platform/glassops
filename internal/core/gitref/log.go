package gitref

import (
	"fmt"
	"strconv"
	"strings"
)

// LoggedCommit is one commit of a range, as git records it.
type LoggedCommit struct {
	SHA     string
	Parents []string
	Message string
}

// logFields is how many fields readLog asks git for on each commit.
const logFields = 3

// RangeLog returns the commits in base..commit, newest first and at most limit of them. Both
// arguments must be full commit ids. Every field ends with a NUL, which a commit message cannot
// hold, so no message can pass for another field or another commit.
func RangeLog(run Runner, dir, base, commit string, limit int) ([]LoggedCommit, error) {
	if err := checkSHA("base", base); err != nil {
		return nil, err
	}
	return readLog(run, dir, limit, base+".."+commit, commit)
}

// CommitLog returns the one commit named.
func CommitLog(run Runner, dir, commit string) ([]LoggedCommit, error) {
	return readLog(run, dir, 1, commit, commit)
}

func readLog(run Runner, dir string, limit int, revs, commit string) ([]LoggedCommit, error) {
	if err := checkSHA("commit", commit); err != nil {
		return nil, err
	}
	out, err := run(dir, "log", "-z", "--no-show-signature", "--no-color", "--encoding=UTF-8",
		"--max-count="+strconv.Itoa(limit), "--format=%H%x00%P%x00%B", revs, "--")
	if err != nil {
		return nil, fmt.Errorf("git log %s: %w", revs, err)
	}
	if out == "" {
		return nil, nil
	}
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(fields)%logFields != 0 {
		return nil, fmt.Errorf("git log %s: the output has %d fields, not a multiple of %d", revs, len(fields), logFields)
	}
	commits := make([]LoggedCommit, 0, len(fields)/logFields)
	for i := 0; i < len(fields); i += logFields {
		if err := checkSHA("commit", fields[i]); err != nil {
			return nil, fmt.Errorf("git log %s: %w", revs, err)
		}
		commits = append(commits, LoggedCommit{SHA: fields[i], Parents: strings.Fields(fields[i+1]), Message: fields[i+2]})
	}
	return commits, nil
}

// FirstParents returns the commits of log on the first-parent line that starts at commit, newest
// first. These are the commits that landed on the branch, one for each merge.
func FirstParents(log []LoggedCommit, commit string) []string {
	bySHA := make(map[string]LoggedCommit, len(log))
	for _, c := range log {
		bySHA[c.SHA] = c
	}
	var out []string
	for sha := commit; ; {
		c, ok := bySHA[sha]
		if !ok {
			return out
		}
		out = append(out, sha)
		if len(c.Parents) == 0 {
			return out
		}
		sha = c.Parents[0]
	}
}

// IsShallow reports whether the clone at dir lacks part of its history.
func IsShallow(run Runner, dir string) (bool, error) {
	out, err := run(dir, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return false, fmt.Errorf("git rev-parse --is-shallow-repository: %w", err)
	}
	return strings.TrimSpace(out) == "true", nil
}
