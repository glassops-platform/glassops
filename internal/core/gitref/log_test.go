package gitref

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const logArgs = "log -z --no-show-signature --no-color --encoding=UTF-8 --max-count=9 --format=%H%x00%P%x00%B "

func TestRangeLogParses(t *testing.T) {
	parent := strings.Repeat("c", 40)
	key := logArgs + baseSHA + ".." + headSHA + " --"
	run := func(out string) ([]LoggedCommit, error) {
		return RangeLog((&fakeGit{answers: map[string]string{key: out}}).run, "/r", baseSHA, headSHA, 9)
	}
	got, err := run(headSHA + "\x00" + parent + " " + baseSHA + "\x00merge\n\nbody\n\x00" + parent + "\x00\x00\x00")
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	if got[0].SHA != headSHA || !slices.Equal(got[0].Parents, []string{parent, baseSHA}) || got[0].Message != "merge\n\nbody\n" {
		t.Fatalf("%+v", got[0])
	}
	if got[1].SHA != parent || len(got[1].Parents) != 0 || got[1].Message != "" {
		t.Fatalf("%+v", got[1])
	}
	if got, err := run(""); err != nil || len(got) != 0 {
		t.Fatalf("empty range: %+v, %v", got, err)
	}
	for _, bad := range []string{headSHA + "\x00" + parent + "\x00", "nonsense\x00\x00m\x00", headSHA + "\x00\x00m\x00extra\x00"} {
		if got, err := run(bad); err == nil {
			t.Errorf("%q parsed as %+v", bad, got)
		}
	}
}

func TestLogRefusesAnythingButAFullSHA(t *testing.T) {
	g := &fakeGit{answers: map[string]string{}}
	for _, bad := range []string{"", "HEAD", "--output=x", "abc123"} {
		if _, err := RangeLog(g.run, "/r", bad, headSHA, 9); err == nil {
			t.Errorf("RangeLog accepted base %q", bad)
		}
		if _, err := RangeLog(g.run, "/r", baseSHA, bad, 9); err == nil {
			t.Errorf("RangeLog accepted commit %q", bad)
		}
		if _, err := CommitLog(g.run, "/r", bad); err == nil {
			t.Errorf("CommitLog accepted %q", bad)
		}
	}
	if len(g.calls) != 0 {
		t.Fatalf("git was called: %v", g.calls)
	}
}

func TestFirstParents(t *testing.T) {
	log := []LoggedCommit{
		{SHA: "m2", Parents: []string{"m1", "b2"}}, {SHA: "b2", Parents: []string{"b1"}},
		{SHA: "m1", Parents: []string{"base", "a1"}}, {SHA: "b1", Parents: []string{"base"}}, {SHA: "a1", Parents: []string{"base"}},
	}
	if got := FirstParents(log, "m2"); !slices.Equal(got, []string{"m2", "m1"}) {
		t.Fatalf("%v", got)
	}
	if got := FirstParents(log, "other"); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if got := FirstParents([]LoggedCommit{{SHA: "root"}}, "root"); !slices.Equal(got, []string{"root"}) {
		t.Fatalf("%v", got)
	}
}

// Real git, with messages that try to pass for another field, another commit or git's own output.
func TestLogWithRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.Output()
		return string(out), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := git(dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	must("init", "-q", "-b", "main")
	must("config", "log.showSignature", "true")
	messages := []string{
		"base", "a %x00 b\n\n%H\n\x1f\x1e " + strings.Repeat("a", 40), "é ünïcode\n\nX: y", "commit " + headSHA + "\n\nCo-Authored-By: Claude <noreply@anthropic.com>",
	}
	var shas []string
	for _, m := range messages {
		must("commit", "-q", "--allow-empty", "--no-gpg-sign", "--cleanup=verbatim", "-m", m)
		shas = append(shas, must("rev-parse", "HEAD"))
	}
	got, err := RangeLog(git, dir, shas[0], shas[3], 9)
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v, %v", got, err)
	}
	for i, c := range got {
		want := 3 - i
		if c.SHA != shas[want] || strings.TrimSpace(c.Message) != messages[want] || !slices.Equal(c.Parents, shas[want-1:want]) {
			t.Fatalf("commit %d: %+v", want, c)
		}
	}
	if got, err := RangeLog(git, dir, shas[0], shas[3], 2); err != nil || len(got) != 2 {
		t.Fatalf("limit: %d commits, %v", len(got), err)
	}
	if got, err := RangeLog(git, dir, shas[3], shas[3], 9); err != nil || len(got) != 0 {
		t.Fatalf("the same commit: %+v, %v", got, err)
	}
	if got, err := CommitLog(git, dir, shas[0]); err != nil || len(got) != 1 || got[0].SHA != shas[0] || len(got[0].Parents) != 0 {
		t.Fatalf("one commit: %+v, %v", got, err)
	}
	if shallow, err := IsShallow(git, dir); err != nil || shallow {
		t.Fatalf("shallow %v, %v", shallow, err)
	}
}
