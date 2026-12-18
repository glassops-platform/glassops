package gitref

import (
	"slices"
	"strings"
	"testing"
)

func TestShowPrefix(t *testing.T) {
	g := &fakeGit{answers: map[string]string{"rev-parse --show-prefix": "apps/core/\n"}}
	if got, err := ShowPrefix(g.run, "/repo/apps/core"); err != nil || got != "apps/core/" {
		t.Fatalf("got %q, %v", got, err)
	}
	g = &fakeGit{answers: map[string]string{"rev-parse --show-prefix": "\n"}}
	if got, err := ShowPrefix(g.run, "/repo"); err != nil || got != "" {
		t.Fatalf("root: got %q, %v", got, err)
	}
	if _, err := ShowPrefix((&fakeGit{answers: map[string]string{}}).run, "/x"); err == nil {
		t.Fatal("a git failure was not an error")
	}
}

func TestChangedFiles(t *testing.T) {
	key := "diff --name-only --no-renames -z " + baseSHA + " " + headSHA
	g := &fakeGit{answers: map[string]string{key: "a/b.txt\x00glassops.yaml\x00dir with space/c.txt\x00"}}
	got, err := ChangedFiles(g.run, "/repo", baseSHA, headSHA)
	if err != nil || !slices.Equal(got, []string{"a/b.txt", "glassops.yaml", "dir with space/c.txt"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	g = &fakeGit{answers: map[string]string{key: ""}}
	if got, err := ChangedFiles(g.run, "/repo", baseSHA, headSHA); err != nil || len(got) != 0 {
		t.Fatalf("empty diff: %v, %v", got, err)
	}
	if _, err := ChangedFiles((&fakeGit{answers: map[string]string{}}).run, "/repo", baseSHA, headSHA); err == nil {
		t.Fatal("a git failure was not an error")
	}
}

func TestGitHelpersRefuseAnythingButAFullSHA(t *testing.T) {
	g := &fakeGit{answers: map[string]string{}}
	for _, bad := range []string{"", "HEAD", "--output=x", "abc123", strings.Repeat("A", 40), headSHA + "0"} {
		if _, err := ChangedFiles(g.run, "/r", bad, headSHA); err == nil {
			t.Errorf("ChangedFiles accepted base %q", bad)
		}
		if _, err := ChangedFiles(g.run, "/r", baseSHA, bad); err == nil {
			t.Errorf("ChangedFiles accepted commit %q", bad)
		}
		if _, err := FilesAt(g.run, "/r", bad); err == nil {
			t.Errorf("FilesAt accepted %q", bad)
		}
		if _, _, err := ReadAt(g.run, "/r", bad, "glassops.yaml"); err == nil {
			t.Errorf("ReadAt accepted %q", bad)
		}
	}
	if len(g.calls) != 0 {
		t.Fatalf("git ran for a bad commit id: %v", g.calls)
	}
}

func TestFilesAt(t *testing.T) {
	g := &fakeGit{answers: map[string]string{"ls-tree -r --full-tree --name-only -z " + headSHA: "a\x00b/c\x00"}}
	got, err := FilesAt(g.run, "/repo", headSHA)
	if err != nil || !slices.Equal(got, []string{"a", "b/c"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestReadAt(t *testing.T) {
	ls := "ls-tree --full-tree --name-only " + headSHA + " -- glassops.yaml"
	g := &fakeGit{answers: map[string]string{ls: "glassops.yaml\n", "show " + headSHA + ":glassops.yaml": "version: 1\n"}}
	got, found, err := ReadAt(g.run, "/repo", headSHA, "glassops.yaml")
	if err != nil || !found || got != "version: 1\n" {
		t.Fatalf("got %q found=%v err=%v", got, found, err)
	}
	// A file the commit does not have is not an error.
	g = &fakeGit{answers: map[string]string{ls: ""}}
	if _, found, err := ReadAt(g.run, "/repo", headSHA, "glassops.yaml"); err != nil || found {
		t.Fatalf("missing file: found=%v err=%v", found, err)
	}
	// A git failure is.
	g = &fakeGit{answers: map[string]string{}}
	if _, _, err := ReadAt(g.run, "/repo", headSHA, "glassops.yaml"); err == nil {
		t.Fatal("a git failure was not an error")
	}
	for _, bad := range []string{"", "-x", ":(top)x"} {
		if _, _, err := ReadAt(g.run, "/repo", headSHA, bad); err == nil {
			t.Errorf("ReadAt accepted path %q", bad)
		}
	}
}

func TestRemoteHasDeployedTag(t *testing.T) {
	key := "ls-remote --tags origin refs/tags/glassops/deployed/qa"
	g := &fakeGit{answers: map[string]string{key: tagSHA + "\trefs/tags/glassops/deployed/qa\n"}}
	if has, err := RemoteHasDeployedTag(g.run, "/repo", "", "qa"); err != nil || !has {
		t.Fatalf("has=%v err=%v", has, err)
	}
	g = &fakeGit{answers: map[string]string{key: ""}}
	if has, err := RemoteHasDeployedTag(g.run, "/repo", "origin", "qa"); err != nil || has {
		t.Fatalf("has=%v err=%v", has, err)
	}
	if _, err := RemoteHasDeployedTag((&fakeGit{answers: map[string]string{}}).run, "/repo", "", "qa"); err == nil {
		t.Fatal("a git failure was not an error")
	}
	g = &fakeGit{answers: map[string]string{}}
	if _, err := RemoteHasDeployedTag(g.run, "/repo", "", "../x"); err == nil {
		t.Fatal("a bad target was accepted")
	}
	if _, err := RemoteHasDeployedTag(g.run, "/repo", "--upload-pack=x", "qa"); err == nil {
		t.Fatal("a remote that starts with - was accepted")
	}
	if len(g.calls) != 0 {
		t.Fatalf("git ran: %v", g.calls)
	}
}
