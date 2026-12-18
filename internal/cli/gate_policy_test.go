package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

const policyTagSHA = "2222222222222222222222222222222222222222"

// gitStub answers the git calls gate makes for the change.policy_* facts, by joined arguments.
// Anything it does not know falls through to the harness tools, which fail for unknown commands.
type gitStub struct {
	answers map[string]string
	calls   []string
}

func (s *gitStub) install(h *harness) {
	h.app.Run = func(_ string, name string, args ...string) ([]byte, error) {
		key := strings.Join(args, " ")
		if name == "git" {
			s.calls = append(s.calls, key)
			if out, ok := s.answers[key]; ok {
				return []byte(out), nil
			}
		}
		return h.tools.run(name, args...)
	}
}

func (s *gitStub) called(prefix string) bool {
	return slices.ContainsFunc(s.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

func nul(files ...string) string { return strings.Join(files, "\x00") + "\x00" }

const (
	policyTagKey    = "rev-parse --verify --quiet refs/tags/glassops/deployed/qa^{commit}"
	policyRemoteKey = "ls-remote --tags origin refs/tags/glassops/deployed/qa"
)

var (
	policyDiffKey  = "diff --name-only --no-renames -z " + policyTagSHA + " " + gateSHA
	policyFilesKey = "ls-tree -r --full-tree --name-only -z " + gateSHA
)

// policyConfig is gateConfig with extra lines under policy.
func policyConfig(extra string) string {
	return strings.Replace(gateConfig, "policy:\n  permit_ttl: 90m\n", "policy:\n  permit_ttl: 90m\n"+extra, 1)
}

// policyGate runs gate for qa with a git stub. tagged says the deployed tag exists and diff is
// what git diff lists.
func policyGate(t *testing.T, cfg string, tagged bool, diff string, extra map[string]string) (*harness, *gitStub, int) {
	t.Helper()
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, cfg)
	answers := map[string]string{"rev-parse --show-prefix": "", policyRemoteKey: ""}
	if tagged {
		answers[policyTagKey] = policyTagSHA + "\n"
		answers[policyDiffKey] = diff
	}
	for k, v := range extra {
		answers[k] = v
	}
	s := &gitStub{answers: answers}
	s.install(h)
	return h, s, h.gate("--target", "qa")
}

func factStrings(t *testing.T, h *harness, key string) []string {
	t.Helper()
	d := readFacts(t, h)
	v, ok := d.Strings(key)
	if !ok {
		t.Fatalf("fact %s missing or not a list: %v", key, d.Facts[key])
	}
	return v
}

func TestGatePolicyUntouched(t *testing.T) {
	h, _, code := policyGate(t, gateConfig, true, nul("force-app/main/default/classes/A.cls", "README.md"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	d := readFacts(t, h)
	if v, _ := d.Get(facts.ChangePolicyTouched); v != false {
		t.Fatalf("change.policy_touched = %v", v)
	}
	if n, _ := d.Int(facts.ChangePolicyTouchedCount); n != 0 {
		t.Fatalf("count = %d", n)
	}
	if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); len(files) != 0 {
		t.Fatalf("files = %v", files)
	}
	if b, _ := d.String(facts.ChangePolicyBase); b != policyTagSHA {
		t.Fatalf("base = %q", b)
	}
	if _, ok := findCheck(readPermit(t, h).Checks, historyCheck); ok {
		t.Fatal("a policy.history check was added when history was read")
	}
}

func TestGatePolicyTouchedConfigFile(t *testing.T) {
	h, _, code := policyGate(t, gateConfig, true, nul("force-app/A.cls", "glassops.yaml"), map[string]string{
		"ls-tree --full-tree --name-only " + policyTagSHA + " -- glassops.yaml": "glassops.yaml\n",
		"show " + policyTagSHA + ":glassops.yaml":                               gateConfig,
	})
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	d := readFacts(t, h)
	if v, _ := d.Get(facts.ChangePolicyTouched); v != true {
		t.Fatalf("change.policy_touched = %v", v)
	}
	if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Equal(files, []string{"glassops.yaml"}) {
		t.Fatalf("files = %v", files)
	}
	if n, _ := d.Int(facts.ChangePolicyTouchedCount); n != 1 {
		t.Fatalf("count = %d", n)
	}
}

func TestGatePolicyAlwaysProtectedFiles(t *testing.T) {
	changed := nul("z/other.txt", ".github/workflows/deploy.yml", "CODEOWNERS", "docs/CODEOWNERS", ".github/CODEOWNERS", "policy/a.rego", ".github/workflows-not/x.yml", "sub/CODEOWNERS")
	h, _, code := policyGate(t, policyConfig("  protected_paths:\n    - policy/a.rego\n"), true, changed, nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	want := []string{".github/CODEOWNERS", ".github/workflows/deploy.yml", "CODEOWNERS", "docs/CODEOWNERS", "policy/a.rego"}
	if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Equal(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
}

func TestGatePolicyGlobMatchesDeepFileOnly(t *testing.T) {
	cfg := policyConfig("  protected_paths:\n    - \"force-app/**/sharingRules/*.xml\"\n    - data/limits\n")
	changed := nul("force-app/main/default/sharingRules/Account.xml", "force-app/main/default/objects/Account.object-meta.xml", "force-app/main/default/sharingRules/sub/Deep.xml", "data/limits/a.csv", "data/limits-old/b.csv")
	h, _, code := policyGate(t, cfg, true, changed, nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	want := []string{"data/limits/a.csv", "force-app/main/default/sharingRules/Account.xml"}
	if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Equal(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
}

// Removing a protected path from the config is itself a touch of that path: the config at the
// tag still names it.
func TestGatePolicyCountsPathsOfTheConfigAtTheTag(t *testing.T) {
	old := policyConfig("  protected_paths:\n    - data/limits\n")
	h, _, code := policyGate(t, gateConfig, true, nul("glassops.yaml", "data/limits/a.csv", "other.txt"), map[string]string{
		"ls-tree --full-tree --name-only " + policyTagSHA + " -- glassops.yaml": "glassops.yaml\n",
		"show " + policyTagSHA + ":glassops.yaml":                               old,
	})
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	want := []string{"data/limits/a.csv", "glassops.yaml"}
	if files := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Equal(files, want) {
		t.Fatalf("files = %v, want %v", files, want)
	}
}

func TestGatePolicyConfigAtTheTagThatDoesNotParseFailsClosedWhenNeeded(t *testing.T) {
	extra := map[string]string{
		"ls-tree --full-tree --name-only " + policyTagSHA + " -- glassops.yaml": "glassops.yaml\n",
		"show " + policyTagSHA + ":glassops.yaml":                               "version: 1\nbogus: true\n",
	}
	cfg := policyConfig("  protected_paths:\n    - data/limits\n")
	h, _, code := policyGate(t, cfg, true, nul("glassops.yaml"), extra)
	if code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "evidence.policy"); p.Allow || !ok || !strings.Contains(c.Detail, "does not parse") {
		t.Fatalf("allow %v, evidence.policy %+v", p.Allow, c)
	}
}

func TestGatePolicyNoTagIsTouched(t *testing.T) {
	files := nul("force-app/A.cls", "glassops.yaml", ".github/workflows/ci.yml", "docs/CODEOWNERS", "README.md")
	h, s, code := policyGate(t, gateConfig, false, "", map[string]string{policyFilesKey: files})
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	d := readFacts(t, h)
	if v, _ := d.Get(facts.ChangePolicyTouched); v != true {
		t.Fatalf("change.policy_touched = %v", v)
	}
	if _, ok := d.Get(facts.ChangePolicyBase); ok {
		t.Fatal("change.policy_base is set with no tag")
	}
	want := []string{".github/workflows/ci.yml", "docs/CODEOWNERS", "glassops.yaml"}
	if got := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	if !s.called("ls-remote") {
		t.Fatal("the remote was not asked on the no tag path")
	}
}

func TestGatePolicyNoTagRemoteHasTheTag(t *testing.T) {
	extra := map[string]string{policyFilesKey: nul("glassops.yaml"), policyRemoteKey: policyTagSHA + "\trefs/tags/glassops/deployed/qa\n"}
	t.Run("needed denies", func(t *testing.T) {
		h, _, code := policyGate(t, policyConfig("  protected_paths:\n    - data\n"), false, "", extra)
		if code != exitcode.Error {
			t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
		}
		p := readPermit(t, h)
		if c, ok := findCheck(p.Checks, "evidence.policy"); p.Allow || !ok || !strings.Contains(c.Detail, "glassops/deployed/qa") {
			t.Fatalf("allow %v, evidence.policy %+v", p.Allow, c)
		}
		if _, ok := readFacts(t, h).Get(facts.ChangePolicyTouched); ok {
			t.Fatal("a fact was set although the history could not be trusted")
		}
	})
	t.Run("not needed denies too", func(t *testing.T) {
		// A tag the remote has and the checkout lacks is always a broken checkout (D17-40).
		h, _, code := policyGate(t, gateConfig, false, "", extra)
		if code != exitcode.Error {
			t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
		}
		p := readPermit(t, h)
		if c, ok := findCheck(p.Checks, "evidence.policy"); p.Allow || !ok || !strings.Contains(c.Detail, "glassops/deployed/qa") {
			t.Fatalf("allow %v, evidence.policy %+v", p.Allow, c)
		}
		if _, ok := findCheck(p.Checks, historyCheck); ok {
			t.Fatal("a policy.history note was added as well")
		}
	})
}

func TestGatePolicyNoTagSkipsTheRemoteOffGitHubAndOnError(t *testing.T) {
	// A failing ls-remote is a note, never a denial.
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, policyConfig("  protected_paths:\n    - data\n"))
	s := &gitStub{answers: map[string]string{"rev-parse --show-prefix": "", policyFilesKey: nul("glassops.yaml")}}
	s.install(h)
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	c, ok := findCheck(readPermit(t, h).Checks, historyCheck)
	if !ok || !strings.Contains(c.Detail, "could not ask the remote") {
		t.Fatalf("policy.history = %+v", c)
	}
}

func TestGatePolicyShallowClone(t *testing.T) {
	shallow := map[string]string{"rev-parse --is-shallow-repository": "true\n"}
	t.Run("without protected_paths gate allows and notes it", func(t *testing.T) {
		h, _, code := policyGate(t, gateConfig, true, "", shallow)
		if code != exitcode.OK {
			t.Fatalf("exit %d, output:\n%s", code, h.out)
		}
		p := readPermit(t, h)
		c, ok := findCheck(p.Checks, historyCheck)
		if !p.Allow || !ok || c.Outcome != policy.Skipped || !strings.Contains(c.Detail, "shallow") {
			t.Fatalf("allow %v, policy.history = %+v (found %v)", p.Allow, c, ok)
		}
		if _, ok := readFacts(t, h).Get(facts.ChangePolicyTouched); ok {
			t.Fatal("change.policy_touched is set on a shallow clone")
		}
		if r := h.result(t, "gate"); checkStatus(r, historyCheck) != run.StatusSkipped {
			t.Fatalf("result checks: %+v", r.Checks)
		}
	})
	t.Run("with protected_paths gate denies with evidence.policy", func(t *testing.T) {
		h, _, code := policyGate(t, policyConfig("  protected_paths:\n    - data\n"), true, "", shallow)
		if code != exitcode.Error {
			t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
		}
		p := readPermit(t, h)
		c, ok := findCheck(p.Checks, "evidence.policy")
		if p.Allow || !ok || c.Outcome != policy.Fail || !strings.Contains(c.Detail, "shallow") {
			t.Fatalf("allow %v, evidence.policy = %+v (found %v)", p.Allow, c, ok)
		}
		if _, ok := findCheck(p.Checks, historyCheck); ok {
			t.Fatal("both evidence.policy and policy.history were added")
		}
	})
}

func TestGatePolicyEphemeralTargetReadsNoGit(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, policyConfig("  protected_paths:\n    - data\n"))
	s := &gitStub{answers: map[string]string{}}
	s.install(h)
	if code := h.gate("--target", "scratch"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(s.calls) != 0 {
		t.Fatalf("an ephemeral target ran git: %v", s.calls)
	}
	d := readFacts(t, h)
	for _, k := range []string{facts.ChangePolicyTouched, facts.ChangePolicyTouchedFiles, facts.ChangePolicyTouchedCount, facts.ChangePolicyBase} {
		if _, ok := d.Get(k); ok {
			t.Errorf("%s is set for an ephemeral target", k)
		}
	}
}

func TestGatePolicyOperationsPermitSetsNoFacts(t *testing.T) {
	h, _ := opsHarness(t, "")
	s := &gitStub{answers: map[string]string{}}
	// The operations gate runs its own git calls from the harness tools, so wrap them.
	inner := h.app.Run
	h.app.Run = func(dir, name string, args ...string) ([]byte, error) {
		if name == "git" {
			s.calls = append(s.calls, strings.Join(args, " "))
		}
		return inner(dir, name, args...)
	}
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	d := readFacts(t, h)
	for _, k := range []string{facts.ChangePolicyTouched, facts.ChangePolicyTouchedFiles, facts.ChangePolicyTouchedCount, facts.ChangePolicyBase} {
		if _, ok := d.Get(k); ok {
			t.Errorf("%s is set for an operations PERMIT", k)
		}
	}
	for _, c := range s.calls {
		if strings.HasPrefix(c, "diff") || strings.HasPrefix(c, "ls-tree") || strings.HasPrefix(c, "ls-remote") {
			t.Errorf("an operations PERMIT ran git %s", c)
		}
	}
	if _, ok := findCheck(readPermit(t, h).Checks, historyCheck); ok {
		t.Fatal("an operations PERMIT has a policy.history check")
	}
}

func TestGatePolicyFileListIsCappedAtOneHundred(t *testing.T) {
	var files []string
	for i := range 150 {
		files = append(files, fmt.Sprintf("data/limits/f%03d.csv", i))
	}
	h, _, code := policyGate(t, policyConfig("  protected_paths:\n    - data/limits\n"), true, nul(files...), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	got := factStrings(t, h, facts.ChangePolicyTouchedFiles)
	if len(got) != facts.PolicyTouchedCap || got[0] != "data/limits/f000.csv" || got[99] != "data/limits/f099.csv" {
		t.Fatalf("listed %d files, first %q", len(got), got[0])
	}
	if n, _ := readFacts(t, h).Int(facts.ChangePolicyTouchedCount); n != 150 {
		t.Fatalf("count = %d, want the true 150", n)
	}
}

// A project dir below the repository root: git reports paths from the root, the config paths
// are from the project dir, and the workflows path stays at the root.
func TestGatePolicySubdirectoryProject(t *testing.T) {
	cfg := policyConfig("  protected_paths:\n    - data\n    - policy/a.rego\n")
	changed := nul("apps/core/data/x.csv", "apps/core/policy/a.rego", "apps/core/glassops.yaml", "data/y.csv", ".github/workflows/ci.yml", "apps/core/.github/workflows/ci.yml", "apps/core/src/A.cls")
	h, _, code := policyGate(t, cfg, true, nul(), map[string]string{
		"rev-parse --show-prefix": "apps/core/\n",
		"ls-tree --full-tree --name-only " + policyTagSHA + " -- apps/core/glassops.yaml": "apps/core/glassops.yaml\n",
		"show " + policyTagSHA + ":apps/core/glassops.yaml":                               cfg,
		policyDiffKey: changed,
	})
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	want := []string{".github/workflows/ci.yml", "apps/core/data/x.csv", "apps/core/glassops.yaml", "apps/core/policy/a.rego"}
	if got := factStrings(t, h, facts.ChangePolicyTouchedFiles); !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
}

// The commit comes from the CI context the PERMIT binds. A plan file that claims another
// commit or sets the facts changes nothing.
func TestGatePolicyIgnoresThePlanFile(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	writeGatePlan(t, h, providersChangeSetForgery())
	s := &gitStub{answers: map[string]string{"rev-parse --show-prefix": "", policyTagKey: policyTagSHA, policyDiffKey: nul("glassops.yaml"),
		"ls-tree --full-tree --name-only " + policyTagSHA + " -- glassops.yaml": "glassops.yaml\n",
		"show " + policyTagSHA + ":glassops.yaml":                               gateConfig}}
	s.install(h)
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	d := readFacts(t, h)
	if v, _ := d.Get(facts.ChangePolicyTouched); v != true {
		t.Fatalf("change.policy_touched = %v, a forged plan fact won", v)
	}
	if v, _ := d.Get("gate.prior_policy"); v != "off" {
		t.Fatalf("a plan file set gate.prior_policy = %v", v)
	}
}

func TestGatePolicyGitCommandsAreReadOnly(t *testing.T) {
	h, s, code := policyGate(t, gateConfig, true, nul("a"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	for _, c := range s.calls {
		if first, _, _ := strings.Cut(c, " "); slices.Contains([]string{"tag", "push", "fetch", "checkout", "reset", "commit"}, first) {
			t.Errorf("gate ran git %s", c)
		}
	}
	// The base, never the tag name, is what later reads use.
	for _, c := range s.calls {
		if strings.HasPrefix(c, "diff") && !strings.Contains(c, policyTagSHA) {
			t.Errorf("diff does not use the base SHA: %s", c)
		}
	}
}

// providersChangeSetForgery is a plan that claims the policy was not touched.
func providersChangeSetForgery() providers.ChangeSet {
	return providers.ChangeSet{Destructive: []string{}, Facts: map[string]any{
		facts.ChangePolicyTouched: false, facts.ChangePolicyTouchedCount: 0, "gate.prior_policy": "evaluated",
	}}
}

func TestProtectedEntries(t *testing.T) {
	cfg := &config.Config{}
	cfg.Policy.Rego.Files = []string{"policy/a.rego", "../outside.rego", filepath.Join(t.TempDir(), "abs.rego")}
	cfg.Policy.ProtectedPaths = []string{"data", "**/*.sql"}
	got := protectedEntries(cfg, "apps/core/", "glassops.yaml", t.TempDir())
	want := []string{".github/workflows", "CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS",
		"apps/core/glassops.yaml", "apps/outside.rego", "apps/core/policy/a.rego", "apps/core/data", "apps/core/**/*.sql"}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("entries %v lack %q", got, w)
		}
	}
	// A path that leaves the repository is dropped, and an absolute path outside the project
	// dir resolves to something that leaves it too.
	root := protectedEntries(cfg, "", "glassops.yaml", t.TempDir())
	for _, e := range root {
		if strings.HasPrefix(e, "..") {
			t.Errorf("entry %q leaves the repository", e)
		}
	}
	if got := protectedEntries(&config.Config{}, "", "", "."); slices.Contains(got, "") {
		t.Errorf("an empty config path was added: %v", got)
	}
}
