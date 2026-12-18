package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

const (
	priorOn = "  prior_policy: true\n"
	// blackoutQA covers the harness clock, 2026-10-26, for the qa tier.
	blackoutQA = "  blackouts:\n    - from: \"2026-10-25\"\n      to: \"2026-10-27\"\n      tiers: [qa]\n"
	tagCfgKey  = "ls-tree --full-tree --name-only " + policyTagSHA + " -- glassops.yaml"
	tagShowKey = "show " + policyTagSHA + ":glassops.yaml"
	ancestry   = "merge-base --is-ancestor " + policyTagSHA + " " + gateSHA
)

// priorGate runs gate for qa with the given rules. tagCfg is the config at the deployed tag,
// and diff the files git reports as changed. Nothing is stubbed for the ancestry check unless
// extra does.
func priorGate(t *testing.T, rules []policy.Rule, cur, tagCfg, diff string, extra map[string]string) (*harness, *gitStub, int) {
	t.Helper()
	installGateFakes(t, rules...)
	h, _ := gateHarness(t, cur)
	answers := map[string]string{
		"rev-parse --show-prefix": "", policyRemoteKey: "",
		policyTagKey: policyTagSHA + "\n", policyDiffKey: diff,
		ancestry: "",
	}
	if tagCfg != "" {
		answers[tagCfgKey] = "glassops.yaml\n"
		answers[tagShowKey] = tagCfg
	}
	for k, v := range extra {
		answers[k] = v
	}
	s := &gitStub{answers: answers}
	s.install(h)
	return h, s, h.gate("--target", "qa")
}

func priorFact(t *testing.T, h *harness) string {
	t.Helper()
	v, _ := readFacts(t, h).String(factPriorPolicy)
	if got, _ := h.result(t, "gate").Facts[factPriorPolicy].(string); got != v {
		t.Fatalf("gate.json has gate.prior_policy %q, facts.json has %q", got, v)
	}
	return v
}

func hasPrior(checks []policy.Result) bool {
	for _, c := range checks {
		if strings.HasPrefix(c.Rule, "prior.") || c.Rule == priorCheck {
			return true
		}
	}
	return false
}

var blackoutRules = []policy.Rule{policy.Blackout{}}

func TestGatePriorOffWhenNeitherConfigTurnsItOn(t *testing.T) {
	// The tag had a blackout over today and the change removes it. Without prior_policy the
	// change is judged by the new config only.
	h, _, code := priorGate(t, blackoutRules, gateConfig, policyConfig(blackoutQA), nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorOff {
		t.Fatalf("gate.prior_policy = %q", got)
	}
	p := readPermit(t, h)
	if hasPrior(p.Checks) || !p.Allow {
		t.Fatalf("allow %v, checks %+v", p.Allow, p.Checks)
	}
	if _, ok := readFacts(t, h).Get(factPriorCommit); ok {
		t.Fatal("gate.prior_policy_commit is set for off")
	}
}

func TestGatePriorDeniesAChangeThatRemovesABlackout(t *testing.T) {
	cur := policyConfig(priorOn)
	h, _, code := priorGate(t, blackoutRules, cur, policyConfig(priorOn+blackoutQA), nul("glassops.yaml"), nil)
	if code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorEvaluated {
		t.Fatalf("gate.prior_policy = %q", got)
	}
	p := readPermit(t, h)
	c, ok := findCheck(p.Checks, "prior.blackout")
	if p.Allow || !ok || c.Outcome != policy.Fail || !strings.Contains(c.Detail, "blackout in force") {
		t.Fatalf("allow %v, prior.blackout %+v, checks %+v", p.Allow, c, p.Checks)
	}
	if pc, ok := findCheck(p.Checks, priorCheck); !ok || pc.Outcome != policy.Pass {
		t.Fatalf("policy.prior = %+v", pc)
	}
	d := readFacts(t, h)
	if v, _ := d.String(factPriorCommit); v != policyTagSHA {
		t.Fatalf("gate.prior_policy_commit = %q", v)
	}
	if v, _ := d.String(factPriorConfigSHA256); len(v) != 64 {
		t.Fatalf("gate.prior_policy_config_sha256 = %q", v)
	}
	if got, _ := h.result(t, "gate").Facts[factPriorCommit].(string); got != policyTagSHA {
		t.Fatalf("gate.json commit = %q", got)
	}
}

func TestGatePriorEvaluatesOnceWhenTheChangeTurnsItOff(t *testing.T) {
	// Only the tag turns it on. The change sets it to false and removes the blackout.
	h, _, code := priorGate(t, blackoutRules, gateConfig, policyConfig(priorOn+blackoutQA), nul("glassops.yaml"), nil)
	if code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorEvaluated {
		t.Fatalf("gate.prior_policy = %q", got)
	}
	if _, ok := findCheck(readPermit(t, h).Checks, "prior.blackout"); !ok {
		t.Fatalf("no prior.blackout: %+v", readPermit(t, h).Checks)
	}
	// With the change that keeps the policy, the tag's policy passes and the folded check says so.
	later := "  blackouts:\n    - from: \"2027-01-01\"\n      to: \"2027-01-02\"\n      tiers: [qa]\n"
	h, _, code = priorGate(t, blackoutRules, gateConfig, policyConfig(priorOn+later), nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	pc, ok := findCheck(readPermit(t, h).Checks, priorCheck)
	if !ok || !strings.Contains(pc.Detail, "22222222") || !strings.Contains(pc.Detail, "1 rules ran") {
		t.Fatalf("policy.prior = %+v", pc)
	}
}

func TestGatePriorNotNeededNoneAndOff(t *testing.T) {
	cur := policyConfig(priorOn)
	h, _, code := priorGate(t, blackoutRules, cur, "", nul("src/a.cls"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorNotNeeded {
		t.Fatalf("untouched gave %q", got)
	}
	if hasPrior(readPermit(t, h).Checks) {
		t.Fatal("not_needed added prior checks")
	}

	// No tag.
	installGateFakes(t, blackoutRules...)
	h2, _ := gateHarness(t, cur)
	s := &gitStub{answers: map[string]string{"rev-parse --show-prefix": "", policyRemoteKey: "", policyFilesKey: nul("glassops.yaml")}}
	s.install(h2)
	if code := h2.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h2.out)
	}
	if got := priorFact(t, h2); got != priorNone {
		t.Fatalf("no tag gave %q", got)
	}
}

func TestGatePriorUnreadableHistoryIsUnavailableWithOnlyTheEvidenceFailure(t *testing.T) {
	cur := policyConfig(priorOn)
	installGateFakes(t, blackoutRules...)
	h, _ := gateHarness(t, cur)
	s := &gitStub{answers: map[string]string{"rev-parse --show-prefix": "", "rev-parse --verify --quiet refs/tags/glassops/deployed/qa^{commit}": policyTagSHA + "\n"}}
	// The diff is not answered, so git fails.
	s.install(h)
	if code := h.gate("--target", "qa"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorUnavailable {
		t.Fatalf("gate.prior_policy = %q", got)
	}
	p := readPermit(t, h)
	if _, ok := findCheck(p.Checks, "evidence.policy"); p.Allow || !ok {
		t.Fatalf("allow %v, checks %+v", p.Allow, p.Checks)
	}
	if _, ok := findCheck(p.Checks, "evidence.policy.prior"); ok {
		t.Fatal("a second evidence failure was added")
	}
}

func TestGatePriorTagConfigThatDoesNotParse(t *testing.T) {
	h, _, code := priorGate(t, blackoutRules, policyConfig(priorOn), "version: 1\nbogus: true\n", nul("glassops.yaml"), nil)
	if code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorUnavailable {
		t.Fatalf("gate.prior_policy = %q", got)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "evidence.policy.prior"); p.Allow || !ok || !strings.Contains(c.Detail, "does not parse") {
		t.Fatalf("allow %v, check %+v", p.Allow, c)
	}
	if v, _ := readFacts(t, h).String(factPriorCommit); v != policyTagSHA {
		t.Fatalf("commit = %q", v)
	}
}

func TestGatePriorRuleSettingsOutsidePolicyComeFromTheTag(t *testing.T) {
	tag := policyConfig(priorOn+"  rules:\n    coverage_min: 70\n") + "analyze:\n  max_severity: 2\ntest:\n  coverage:\n    org_min: 80\n"
	rules := []policy.Rule{policy.AnalyzerMaxSeverity{}, policy.CoverageMin{}}
	installGateFakes(t, rules...)
	h, _ := gateHarness(t, policyConfig(priorOn))
	r := run.New("analyze", nil)
	r.Facts["analyze.sev1"] = 1
	writeResult(t, h, r)
	r = run.New("test", nil)
	r.Facts["test.org_coverage"] = 40
	writeResult(t, h, r)
	s := &gitStub{answers: map[string]string{
		"rev-parse --show-prefix": "", policyTagKey: policyTagSHA + "\n", policyDiffKey: nul("glassops.yaml"),
		tagCfgKey: "glassops.yaml\n", tagShowKey: tag, ancestry: "",
	}}
	s.install(h)
	if code := h.gate("--target", "qa"); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	for _, rule := range []string{"prior.analyzer_max_severity", "prior.coverage_min.org"} {
		if c, ok := findCheck(p.Checks, rule); !ok || c.Outcome != policy.Fail {
			t.Errorf("no failing %s in %+v", rule, p.Checks)
		}
	}
	// The current config has neither setting, so the current rules skip.
	if c, ok := findCheck(p.Checks, "analyzer_max_severity"); !ok || c.Outcome.Denies() {
		t.Errorf("analyzer_max_severity = %+v", c)
	}
}

func regoTagConfig(extra string) string {
	return policyConfig(priorOn + "  rego:\n    files: [policy/deploy.rego]\n" + extra)
}

func TestGatePriorRegoAtTheTag(t *testing.T) {
	const regoKey = "ls-tree --full-tree --name-only " + policyTagSHA + " -- policy/deploy.rego"
	const regoShow = "show " + policyTagSHA + ":policy/deploy.rego"
	cur := policyConfig(priorOn + "  rego:\n    files: [policy/deploy.rego]\n")
	setup := func(t *testing.T, extra map[string]string) (*harness, int) {
		t.Helper()
		installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
		h, _ := gateHarness(t, cur)
		h.write(t, "policy/deploy.rego", "package glassops\n")
		answers := map[string]string{
			"rev-parse --show-prefix": "", policyTagKey: policyTagSHA + "\n", policyDiffKey: nul("policy/deploy.rego"),
			tagCfgKey: "glassops.yaml\n", tagShowKey: regoTagConfig(""), ancestry: "",
		}
		for k, v := range extra {
			answers[k] = v
		}
		s := &gitStub{answers: answers}
		s.install(h)
		return h, h.gate("--target", "qa")
	}

	t.Run("the tag's Rego denies where the current Rego passes", func(t *testing.T) {
		var dirs []string
		var tagBody []byte
		old := policy.RunOPA
		t.Cleanup(func() { policy.RunOPA = old })
		var currentDir string
		policy.RunOPA = func(_ context.Context, dir string, args ...string) ([]byte, error) {
			dirs = append(dirs, dir)
			if dir == currentDir {
				return []byte(syntheticOPAEmptyOut), nil
			}
			b, err := os.ReadFile(filepath.Join(dir, "policy", "deploy.rego"))
			if err != nil {
				t.Errorf("the tag's Rego file was not written to %s: %v", dir, err)
			}
			tagBody = b
			return []byte(syntheticOPADenyOut), nil
		}
		installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
		h, _ := gateHarness(t, cur)
		currentDir = h.dir
		h.write(t, "policy/deploy.rego", "package glassops\n")
		s := &gitStub{answers: map[string]string{
			"rev-parse --show-prefix": "", policyTagKey: policyTagSHA + "\n", policyDiffKey: nul("policy/deploy.rego"),
			tagCfgKey: "glassops.yaml\n", tagShowKey: regoTagConfig(""), ancestry: "",
			regoKey: "policy/deploy.rego\n", regoShow: "package glassops\n# old\n",
		}}
		s.install(h)
		if code := h.gate("--target", "qa"); code != exitcode.Fail {
			t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
		}
		p := readPermit(t, h)
		if c, ok := findCheck(p.Checks, "prior.rego.protected_profile"); !ok || c.Outcome != policy.Fail {
			t.Fatalf("checks %+v", p.Checks)
		}
		if len(dirs) != 2 || dirs[0] != h.dir || dirs[1] == h.dir {
			t.Fatalf("opa dirs = %v", dirs)
		}
		if string(tagBody) != "package glassops\n# old\n" {
			t.Fatalf("the Rego file at the tag = %q", tagBody)
		}
		if _, err := os.Stat(dirs[1]); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the temporary directory was not removed: %v", err)
		}
		if _, ok := findCheck(p.Checks, "prior.rego"); ok {
			t.Fatal("a denial also added the rego summary")
		}
	})

	t.Run("a Rego file missing at the tag is unavailable", func(t *testing.T) {
		fakeGateOPA(t, syntheticOPAEmptyOut, nil)
		h, code := setup(t, map[string]string{regoKey: ""})
		if code != exitcode.Error {
			t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
		}
		if got := priorFact(t, h); got != priorUnavailable {
			t.Fatalf("gate.prior_policy = %q", got)
		}
		if c, ok := findCheck(readPermit(t, h).Checks, "evidence.policy.prior"); !ok || !strings.Contains(c.Detail, "missing") {
			t.Fatalf("evidence.policy.prior = %+v", c)
		}
	})

	t.Run("an absolute or escaping Rego path is unavailable", func(t *testing.T) {
		for _, bad := range []string{"/etc/x.rego", "../x.rego"} {
			fakeGateOPA(t, syntheticOPAEmptyOut, nil)
			tag := strings.Replace(regoTagConfig(""), "policy/deploy.rego", bad, 1)
			h, code := setup(t, map[string]string{tagShowKey: tag})
			if code != exitcode.Error || priorFact(t, h) != priorUnavailable {
				t.Fatalf("%s: exit %d, output:\n%s", bad, code, h.out)
			}
			if c, ok := findCheck(readPermit(t, h).Checks, "evidence.policy.prior"); !ok || !strings.Contains(c.Detail, "leaves the project dir") {
				t.Fatalf("%s: evidence.policy.prior = %+v", bad, c)
			}
		}
	})

	t.Run("two Rego files that differ only in case are unavailable", func(t *testing.T) {
		fakeGateOPA(t, syntheticOPAEmptyOut, nil)
		tag := strings.Replace(regoTagConfig(""), "[policy/deploy.rego]", "[policy/deploy.rego, Policy/deploy.rego]", 1)
		h, code := setup(t, map[string]string{tagShowKey: tag, regoKey: "policy/deploy.rego\n", regoShow: "package glassops\n"})
		if code != exitcode.Error || priorFact(t, h) != priorUnavailable {
			t.Fatalf("exit %d, output:\n%s", code, h.out)
		}
		if c, ok := findCheck(readPermit(t, h).Checks, "evidence.policy.prior"); !ok || !strings.Contains(c.Detail, "differ only in case") {
			t.Fatalf("evidence.policy.prior = %+v", c)
		}
	})

	t.Run("an opa error on the tag's Rego denies and exits 2", func(t *testing.T) {
		old := policy.RunOPA
		t.Cleanup(func() { policy.RunOPA = old })
		n := 0
		policy.RunOPA = func(context.Context, string, ...string) ([]byte, error) {
			n++
			if n == 1 {
				return []byte(syntheticOPAEmptyOut), nil
			}
			return nil, errors.New("opa exploded")
		}
		h, code := setup(t, map[string]string{regoKey: "policy/deploy.rego\n", regoShow: "package glassops\n"})
		if code != exitcode.Error {
			t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
		}
		if p := readPermit(t, h); p.Allow {
			t.Fatal("allowed after an evaluator error")
		}
	})
}

func TestGatePriorExpiryUsesTheTagsBlackout(t *testing.T) {
	// A blackout that starts tomorrow in the tag's config only. The current config has none.
	long := func(c string) string { return strings.Replace(c, "permit_ttl: 90m", "permit_ttl: 20h", 1) }
	tag := long(policyConfig(priorOn + "  blackouts:\n    - from: \"2026-10-27\"\n      to: \"2026-10-28\"\n      tiers: [qa]\n"))
	h, _, code := priorGate(t, blackoutRules, long(policyConfig(priorOn)), tag, nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	want := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	if !p.ExpiresAt.Equal(want) {
		t.Fatalf("expires %s, want %s", p.ExpiresAt, want)
	}
	if v, _ := h.result(t, "gate").Facts["gate.expires_at_blackout_start"].(bool); !v {
		t.Fatal("gate.expires_at_blackout_start is false")
	}
	// Without prior_policy the PERMIT keeps the TTL.
	off := long(strings.Replace(tag, priorOn, "", 1))
	h, _, _ = priorGate(t, blackoutRules, long(gateConfig), off, nul("glassops.yaml"), nil)
	if p := readPermit(t, h); p.ExpiresAt.Equal(want) {
		t.Fatalf("a config with prior_policy off was capped by the tag's blackout")
	}
}

func TestGatePriorReadsTheLabelsOfBothPolicies(t *testing.T) {
	const tagLabel = "needs-old-label"
	tag := policyConfig(priorOn + "  rules:\n    destructive_needs_label:\n      label: " + tagLabel + "\n")
	cur := policyConfig(priorOn)
	r := &gateRun{cfg: mustParse(t, cur), priorView: priorView(mustParse(t, tag))}
	_, destructive := r.approvalLabels()
	if len(destructive) != 1 || destructive[0] != tagLabel {
		t.Fatalf("destructive labels = %v", destructive)
	}
	r.priorView = nil
	if _, destructive := r.approvalLabels(); len(destructive) != 0 {
		t.Fatalf("labels without a prior view = %v", destructive)
	}
	sodCur := policyConfig("  rules:\n    separation_of_duties:\n      tiers: [qa]\n      approval: { label: a-label, approvers: [bob] }\n")
	sodTag := strings.Replace(sodCur, "a-label", "b-label", 1)
	r = &gateRun{cfg: mustParse(t, sodCur), priorView: priorView(mustParse(t, sodTag))}
	if sod, _ := r.approvalLabels(); len(sod) != 2 || sod[0] != "a-label" || sod[1] != "b-label" {
		t.Fatalf("sod labels = %v", sod)
	}
}

// Operations and read PERMITs return from gate before the policy facts, so they never reach
// preparePrior. This test covers the ephemeral target, which does reach that point.
func TestGatePriorEphemeralGetsNoFact(t *testing.T) {
	cur := policyConfig(priorOn)
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, cur)
	s := &gitStub{answers: map[string]string{}}
	s.install(h)
	if code := h.gate("--target", "scratch"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if _, ok := readFacts(t, h).Get(factPriorPolicy); ok {
		t.Fatal("an ephemeral target has gate.prior_policy")
	}
	if _, ok := h.result(t, "gate").Facts[factPriorPolicy]; ok {
		t.Fatal("an ephemeral gate.json has gate.prior_policy")
	}
	if len(s.calls) != 0 {
		t.Fatalf("an ephemeral target ran git: %v", s.calls)
	}
}

func TestGatePriorPlanFileCannotSetTheFact(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	cs := providersChangeSetForgery()
	cs.Facts["gate.prior_policy"] = "evaluated"
	cs.Facts["gate.prior_policy_commit"] = policyTagSHA
	writeGatePlan(t, h, cs)
	s := &gitStub{answers: map[string]string{"rev-parse --show-prefix": "", policyRemoteKey: "", policyFilesKey: nul("a")}}
	s.install(h)
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorOff {
		t.Fatalf("gate.prior_policy = %q, a plan file set it", got)
	}
	if _, ok := readFacts(t, h).Get(factPriorCommit); ok {
		t.Fatal("a plan file set gate.prior_policy_commit")
	}
}

func mustParse(t *testing.T, y string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGatePriorTagConfigThatDoesNotParseWithTheKeyOff(t *testing.T) {
	// The current config turns it off. The tag's config holds a key this binary refuses and
	// turns it on, so gate cannot judge by it and denies.
	tag := "version: 1\nbogus: true\npolicy:\n  prior_policy: true\n"
	h, _, code := priorGate(t, blackoutRules, gateConfig, tag, nul("glassops.yaml"), nil)
	if code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorUnavailable {
		t.Fatalf("gate.prior_policy = %q", got)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "evidence.policy.prior"); p.Allow || !ok || !strings.Contains(c.Detail, "does not parse") {
		t.Fatalf("allow %v, check %+v", p.Allow, c)
	}
	if _, ok := findCheck(p.Checks, "evidence.policy"); ok {
		t.Fatal("evidence.policy was added as well")
	}

	// A tag config that is not even YAML fails closed too.
	h, _, code = priorGate(t, blackoutRules, gateConfig, "policy: [\n", nul("glassops.yaml"), nil)
	if code != exitcode.Error || priorFact(t, h) != priorUnavailable {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}

	// One that does not parse and does not turn it on keeps the policy.history note.
	h, _, code = priorGate(t, blackoutRules, gateConfig, "version: 1\nbogus: true\n", nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := priorFact(t, h); got != priorOff {
		t.Fatalf("gate.prior_policy = %q", got)
	}
	if c, ok := findCheck(readPermit(t, h).Checks, historyCheck); !ok || c.Outcome != policy.Skipped {
		t.Fatalf("policy.history = %+v", c)
	}
}

func TestGatePriorTagConfigThatDoesNotParseWithProtectedPaths(t *testing.T) {
	cur := policyConfig(priorOn + "  protected_paths: [scripts]\n")
	h, _, code := priorGate(t, blackoutRules, cur, "version: 1\nbogus: true\n", nul("glassops.yaml"), nil)
	if code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if _, ok := findCheck(p.Checks, "evidence.policy.prior"); p.Allow || !ok {
		t.Fatalf("allow %v, checks %+v", p.Allow, p.Checks)
	}
	if _, ok := findCheck(p.Checks, "evidence.policy"); ok {
		t.Fatal("evidence.policy was added as well")
	}
}

func TestGatePriorExpiryUsesTheTagsTTL(t *testing.T) {
	tag := strings.Replace(policyConfig(priorOn), "permit_ttl: 90m", "permit_ttl: 30m", 1)
	h, _, code := priorGate(t, blackoutRules, policyConfig(priorOn), tag, nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if got := p.ExpiresAt.Sub(p.IssuedAt); got != 30*time.Minute {
		t.Fatalf("the PERMIT lives %s, want the tag's 30m", got)
	}
}

func TestGatePriorConfigHashMatchesThePermitHash(t *testing.T) {
	lf := policyConfig(priorOn)
	h, _, code := priorGate(t, blackoutRules, lf, strings.ReplaceAll(lf, "\n", "\r\n"), nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	want := (&config.Loaded{Raw: []byte(lf)}).SHA256()
	if v, _ := readFacts(t, h).String(factPriorConfigSHA256); v != want {
		t.Fatalf("gate.prior_policy_config_sha256 = %q, want the PERMIT style hash %q", v, want)
	}
}

func TestReadTagConfigFallsBackToTheDefaultName(t *testing.T) {
	files := map[string]string{"sub/glassops.yaml": "version: 1\n"}
	git := func(_ string, args ...string) (string, error) {
		k := strings.Join(args, " ")
		for p, body := range files {
			if k == "ls-tree --full-tree --name-only "+policyTagSHA+" -- "+p {
				return p + "\n", nil
			}
			if k == "show "+policyTagSHA+":"+p {
				return body, nil
			}
		}
		if strings.HasPrefix(k, "ls-tree ") {
			return "", nil
		}
		return "", errors.New("unexpected git " + k)
	}
	data, read, found, err := readTagConfig(git, ".", policyTagSHA, "sub/", "ci/other.yaml")
	if err != nil || !found || read != "sub/glassops.yaml" || data != "version: 1\n" {
		t.Fatalf("moved config: %q %q %v %v", data, read, found, err)
	}
	files["sub/ci/other.yaml"] = "version: 1\nprovider: exec\n"
	if _, read, found, err = readTagConfig(git, ".", policyTagSHA, "sub/", "ci/other.yaml"); err != nil || !found || read != "sub/ci/other.yaml" {
		t.Fatalf("same path: %q %v %v", read, found, err)
	}
	files = map[string]string{}
	if _, _, found, err = readTagConfig(git, ".", policyTagSHA, "sub/", "ci/other.yaml"); err != nil || found {
		t.Fatalf("no config at the tag: %v %v", found, err)
	}
}

func TestTagTurnsPriorOn(t *testing.T) {
	cases := map[string]bool{
		"version: 1\nbogus: true\n":                                 false,
		"version: 1\nbogus: true\npolicy:\n  prior_policy: false\n": false,
		"version: 1\nbogus: true\npolicy:\n  prior_policy: true\n":  true,
		"policy: [\n":                      true,
		"policy:\n  prior_policy: maybe\n": true,
	}
	for in, want := range cases {
		if got := tagTurnsPriorOn(in); got != want {
			t.Errorf("tagTurnsPriorOn(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestGatePriorMovedConfig(t *testing.T) {
	const moved = "ci/other.yaml"
	movedKey := "ls-tree --full-tree --name-only " + policyTagSHA + " -- " + moved
	run := func(t *testing.T, cur string, answers map[string]string) (*harness, int) {
		t.Helper()
		installGateFakes(t, blackoutRules...)
		h, _ := gateHarness(t, gateConfig)
		h.write(t, moved, cur)
		base := map[string]string{
			"rev-parse --show-prefix": "", policyRemoteKey: "",
			policyTagKey: policyTagSHA + "\n", policyDiffKey: nul(moved, "glassops.yaml"),
			movedKey: "", ancestry: "",
		}
		for k, v := range answers {
			base[k] = v
		}
		s := &gitStub{answers: base}
		s.install(h)
		return h, h.gate("--target", "qa", "--config", filepath.Join(h.dir, "ci", "other.yaml"))
	}

	t.Run("judged by glassops.yaml at the tag", func(t *testing.T) {
		// The change moves the config and turns prior_policy off. The tag's glassops.yaml has it
		// on with a blackout, so the move does not escape it.
		h, code := run(t, gateConfig, map[string]string{tagCfgKey: "glassops.yaml\n", tagShowKey: policyConfig(priorOn + blackoutQA)})
		if code != exitcode.Fail {
			t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
		}
		if got := priorFact(t, h); got != priorEvaluated {
			t.Fatalf("gate.prior_policy = %q", got)
		}
		if _, ok := findCheck(readPermit(t, h).Checks, "prior.blackout"); !ok {
			t.Fatalf("no prior.blackout: %+v", readPermit(t, h).Checks)
		}
	})

	t.Run("no config at the tag denies", func(t *testing.T) {
		// D17-39: neither the new path nor glassops.yaml exists at the tag, so gate cannot tell
		// which policy the last deploy ran under, whatever the key says.
		h, code := run(t, gateConfig, map[string]string{tagCfgKey: ""})
		if code != exitcode.Error {
			t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
		}
		if got := priorFact(t, h); got != priorUnavailable {
			t.Fatalf("gate.prior_policy = %q", got)
		}
		p := readPermit(t, h)
		if c, ok := findCheck(p.Checks, "evidence.policy.prior"); p.Allow || !ok || !strings.Contains(c.Detail, "holds neither it nor glassops.yaml") {
			t.Fatalf("allow %v, evidence.policy.prior %+v", p.Allow, c)
		}
	})
}
