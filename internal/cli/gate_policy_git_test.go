package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/policy"
)

// realGit runs the real git in dir and returns its trimmed output. It fails the test on error.
func realGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeRepoFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T, root, msg string) string {
	t.Helper()
	realGit(t, root, "add", "-A", ":/")
	realGit(t, root, "commit", "-q", "--no-gpg-sign", "-m", msg)
	return realGit(t, root, "rev-parse", "HEAD")
}

// realGateHarness is a gate harness whose project dir is project, a directory inside the git
// repository at root, running the real git. It runs as a push at the repository's HEAD.
func policyGitHarness(t *testing.T, root, project, cfg string) *harness {
	t.Helper()
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, cfg)
	h.dir = filepath.Join(root, filepath.FromSlash(project))
	if err := os.MkdirAll(h.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	h.write(t, "glassops.yaml", cfg)
	writeGatePlan(t, h, providersChangeSetForgery())
	h.env["GITHUB_SHA"] = realGit(t, root, "rev-parse", "HEAD")
	h.app.Run = func(dir, name string, args ...string) ([]byte, error) {
		if name != "git" {
			return h.tools.run(name, args...)
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		return cmd.Output()
	}
	return h
}

func initRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	realGit(t, root, "init", "-q", "-b", "main")
	return root
}

// A real repository: commits, an annotated deployed tag, a file edited in the range, a rename
// out of a protected path, a file edited and reverted, and a protected path removed from the
// config.
func TestGatePolicyWithRealGit(t *testing.T) {
	root := initRepo(t)
	cfg := policyConfig("  protected_paths:\n    - data\n    - \"scripts/**/*.sh\"\n")
	writeRepoFile(t, root, "glassops.yaml", cfg)
	writeRepoFile(t, root, "data/limits.csv", "a\n")
	writeRepoFile(t, root, "src/a.txt", "a\n")
	writeRepoFile(t, root, "scripts/ci/run.sh", "echo a\n")
	writeRepoFile(t, root, "scripts/ci/notes.txt", "a\n")
	base := commitAll(t, root, "base")
	realGit(t, root, "tag", "-a", "-m", "deployed", "glassops/deployed/qa", base)

	gate := func(t *testing.T, cfg string) *harness {
		t.Helper()
		h := policyGitHarness(t, root, ".", cfg)
		if code := h.gate("--target", "qa"); code != exitcode.OK {
			t.Fatalf("exit %d, output:\n%s", code, h.out)
		}
		return h
	}

	t.Run("nothing changed is untouched", func(t *testing.T) {
		h := gate(t, cfg)
		d := readFacts(t, h)
		if v, _ := d.Get(facts.ChangePolicyTouched); v != false {
			t.Fatalf("touched = %v", v)
		}
		if b, _ := d.String(facts.ChangePolicyBase); b != base {
			t.Fatalf("base = %q, want %q", b, base)
		}
	})

	t.Run("a file edited and reverted is not touched, an unrelated edit is not touched", func(t *testing.T) {
		writeRepoFile(t, root, "data/limits.csv", "changed\n")
		commitAll(t, root, "edit")
		writeRepoFile(t, root, "data/limits.csv", "a\n")
		writeRepoFile(t, root, "src/a.txt", "b\n")
		commitAll(t, root, "revert")
		h := gate(t, cfg)
		if v, _ := readFacts(t, h).Get(facts.ChangePolicyTouched); v != false {
			t.Fatalf("touched = %v, files %v", v, readFacts(t, h).Facts[facts.ChangePolicyTouchedFiles])
		}
	})

	t.Run("a glob matches a deep file and not a sibling", func(t *testing.T) {
		writeRepoFile(t, root, "scripts/ci/run.sh", "echo b\n")
		writeRepoFile(t, root, "scripts/ci/notes.txt", "b\n")
		commitAll(t, root, "script")
		h := gate(t, cfg)
		if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Equal(files, []string{"scripts/ci/run.sh"}) {
			t.Fatalf("files = %v", files)
		}
	})

	t.Run("a rename out of a protected path counts, and so does removing the path from the config", func(t *testing.T) {
		realGit(t, root, "mv", "data/limits.csv", "src/limits.csv")
		writeRepoFile(t, root, "glassops.yaml", gateConfig)
		commitAll(t, root, "move")
		// The current config has no protected_paths, so the tag's config supplies data.
		h := gate(t, gateConfig)
		files := factStrings(t, h, facts.ChangePolicyTouchedFiles)
		for _, want := range []string{"data/limits.csv", "glassops.yaml", "scripts/ci/run.sh"} {
			if !slices.Contains(files, want) {
				t.Errorf("files %v lack %q", files, want)
			}
		}
		if slices.Contains(files, "src/limits.csv") {
			t.Errorf("the new path of a moved file is protected: %v", files)
		}
	})

	t.Run("a workflow change is touched", func(t *testing.T) {
		writeRepoFile(t, root, ".github/workflows/ci.yml", "name: ci\n")
		commitAll(t, root, "workflow")
		h := gate(t, gateConfig)
		if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Contains(files, ".github/workflows/ci.yml") {
			t.Fatalf("files = %v", files)
		}
	})

	t.Run("a repository with no tag is touched and lists the protected files", func(t *testing.T) {
		realGit(t, root, "tag", "-d", "glassops/deployed/qa")
		h := gate(t, cfg)
		d := readFacts(t, h)
		if v, _ := d.Get(facts.ChangePolicyTouched); v != true {
			t.Fatalf("touched = %v", v)
		}
		if _, ok := d.Get(facts.ChangePolicyBase); ok {
			t.Fatal("base set with no tag")
		}
		files := factStrings(t, h, facts.ChangePolicyTouchedFiles)
		for _, want := range []string{".github/workflows/ci.yml", "glassops.yaml", "scripts/ci/run.sh"} {
			if !slices.Contains(files, want) {
				t.Errorf("files %v lack %q", files, want)
			}
		}
		if slices.Contains(files, "src/a.txt") {
			t.Errorf("an unprotected file is listed: %v", files)
		}
	})
}

// The project is a subdirectory of the repository. Git reports paths from the root, config paths
// are from the project dir, and the workflows path stays at the root.
func TestGatePolicyWithRealGitInASubdirectory(t *testing.T) {
	root := initRepo(t)
	cfg := policyConfig("  protected_paths:\n    - data\n")
	writeRepoFile(t, root, "apps/core/glassops.yaml", cfg)
	writeRepoFile(t, root, "apps/core/data/a.csv", "a\n")
	writeRepoFile(t, root, "data/root.csv", "a\n")
	writeRepoFile(t, root, "apps/core/src/a.txt", "a\n")
	base := commitAll(t, root, "base")
	realGit(t, root, "tag", "-a", "-m", "deployed", "glassops/deployed/qa", base)

	writeRepoFile(t, root, "apps/core/data/a.csv", "b\n")
	writeRepoFile(t, root, "data/root.csv", "b\n")
	writeRepoFile(t, root, "apps/core/src/a.txt", "b\n")
	writeRepoFile(t, root, ".github/workflows/ci.yml", "name: ci\n")
	writeRepoFile(t, root, "apps/core/.github/workflows/x.yml", "name: x\n")
	commitAll(t, root, "change")

	h := policyGitHarness(t, root, "apps/core", cfg)
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	want := []string{".github/workflows/ci.yml", "apps/core/data/a.csv"}
	if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Equal(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}

	// The config file of the project is protected at its place below the root.
	writeRepoFile(t, root, "apps/core/glassops.yaml", cfg+"# edit\n")
	commitAll(t, root, "config")
	h = policyGitHarness(t, root, "apps/core", cfg+"# edit\n")
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Contains(files, "apps/core/glassops.yaml") {
		t.Fatalf("files = %v", files)
	}
}

// A shallow clone of a real repository cannot be read.
func TestGatePolicyWithRealShallowClone(t *testing.T) {
	root := initRepo(t)
	cfg := policyConfig("  protected_paths:\n    - data\n")
	writeRepoFile(t, root, "glassops.yaml", cfg)
	writeRepoFile(t, root, "data/a.csv", "a\n")
	commitAll(t, root, "one")
	writeRepoFile(t, root, "data/a.csv", "b\n")
	commitAll(t, root, "two")
	clone := t.TempDir()
	realGit(t, clone, "clone", "-q", "--depth", "1", "file://"+filepath.ToSlash(root), "c")
	shallowRoot := filepath.Join(clone, "c")
	if got := realGit(t, shallowRoot, "rev-parse", "--is-shallow-repository"); got != "true" {
		t.Skipf("could not make a shallow clone: %s", got)
	}
	h := policyGitHarness(t, shallowRoot, ".", cfg)
	if code := h.gate("--target", "qa"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if c, ok := findCheck(readPermit(t, h).Checks, "evidence.policy"); !ok || !strings.Contains(c.Detail, "shallow") {
		t.Fatalf("evidence.policy = %+v", c)
	}
}

// With prior_policy on at the deployed tag, a commit that removes the blackout is judged by the
// blackout the tag had, and the PERMIT denies with prior.blackout. A commit that does not touch
// the policy is not.
func TestGatePriorPolicyWithRealGit(t *testing.T) {
	root := initRepo(t)
	tagCfg := policyConfig(priorOn + blackoutQA)
	writeRepoFile(t, root, "glassops.yaml", tagCfg)
	writeRepoFile(t, root, "src/a.txt", "a\n")
	base := commitAll(t, root, "base")
	realGit(t, root, "tag", "-a", "-m", "deployed", "glassops/deployed/qa", base)

	gate := func(t *testing.T, cfg string, want int) *harness {
		t.Helper()
		h := policyGitHarness(t, root, ".", cfg)
		gateRules = func() []policy.Rule { return []policy.Rule{policy.Blackout{}} }
		writeGatePlan(t, h, providersChangeSetForgery())
		if code := h.gate("--target", "qa"); code != want {
			t.Fatalf("exit %d, want %d. output:\n%s", code, want, h.out)
		}
		return h
	}

	// The blackout is in force for the tag's config, so a change that leaves the policy alone is
	// refused by the current rule too, and prior_policy needs no second look.
	writeRepoFile(t, root, "src/a.txt", "b\n")
	commitAll(t, root, "app change")
	h := gate(t, tagCfg, exitcode.Fail)
	if got, _ := readFacts(t, h).String(factPriorPolicy); got != priorNotNeeded {
		t.Fatalf("an untouched policy gave gate.prior_policy %q", got)
	}

	loosened := policyConfig(priorOn)
	writeRepoFile(t, root, "glassops.yaml", loosened)
	commitAll(t, root, "remove the blackout")
	h = gate(t, loosened, exitcode.Fail)
	d := readFacts(t, h)
	if got, _ := d.String(factPriorPolicy); got != priorEvaluated {
		t.Fatalf("gate.prior_policy = %q", got)
	}
	if got, _ := d.String(factPriorCommit); got != base {
		t.Fatalf("gate.prior_policy_commit = %q, want %q", got, base)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "prior.blackout"); !ok || c.Outcome != policy.Fail {
		t.Fatalf("checks %+v", p.Checks)
	}
	if c, ok := findCheck(p.Checks, "blackout"); !ok || c.Outcome.Denies() {
		t.Fatalf("the current blackout rule denied: %+v", c)
	}
	if c, ok := findCheck(p.Checks, priorCheck); !ok || strings.Contains(c.Detail, "not an ancestor") {
		t.Fatalf("policy.prior = %+v", c)
	}
}
