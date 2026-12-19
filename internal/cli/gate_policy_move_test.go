package cli

import (
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

// moveRules include a plan_not_empty that always fails, so a policy PERMIT that still ran it
// would deny, and a blackout that does run.
func moveRules() []policy.Rule {
	return []policy.Rule{
		fixedRule("plan_not_empty", policy.Fail), fixedRule("coverage_min", policy.Fail),
		fixedRule("destructive_needs_label", policy.Fail), fixedRule("analyzer_max_severity", policy.Fail),
		policy.Blackout{},
	}
}

// moveGate runs gate for qa with an empty plan, the tag at policyTagSHA and the config at the
// tag tagCfg. diff is what git lists as changed since the tag.
func moveGate(t *testing.T, cs providers.ChangeSet, cur, tagCfg, diff string, extra map[string]string, args ...string) (*harness, *gitStub, int) {
	t.Helper()
	installGateFakes(t, moveRules()...)
	h, _ := gateHarness(t, cur)
	writeGatePlan(t, h, cs)
	answers := map[string]string{
		"rev-parse --show-prefix": "", policyRemoteKey: "",
		policyTagKey: policyTagSHA + "\n", policyDiffKey: diff,
		ancestry:   "",
		tagCfgKey:  "glassops.yaml\n",
		tagShowKey: tagCfg,
	}
	for k, v := range extra {
		answers[k] = v
	}
	s := &gitStub{answers: answers}
	s.install(h)
	return h, s, h.gate(append([]string{"--target", "qa"}, args...)...)
}

// laterBlackout is a blackout that does not cover the harness clock, so a tag config with it
// does not deny.
const laterBlackout = "  blackouts:\n    - from: \"2027-01-01\"\n      to: \"2027-01-02\"\n      tiers: [qa]\n"

func emptyPlan() providers.ChangeSet {
	return providers.ChangeSet{Empty: true, Destructive: []string{}, Facts: map[string]any{}}
}

func TestGateIssuesAPolicyPermitForAnEmptyPolicyOnlyChange(t *testing.T) {
	cur := policyConfig(priorOn)
	h, _, code := moveGate(t, emptyPlan(), cur, policyConfig(priorOn+laterBlackout), nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if p.Kind != permit.KindPolicy || !p.Allow || p.Validation != nil || p.ValidateResult != nil {
		t.Fatalf("kind %q allow %v validation %+v", p.Kind, p.Allow, p.Validation)
	}
	for _, rule := range policyMoveSkipped {
		c, ok := findCheck(p.Checks, rule)
		if !ok || c.Outcome != policy.Skipped || c.Detail != policyNoMetadata {
			t.Fatalf("%s: %+v", rule, c)
		}
	}
	if c, ok := findCheck(p.Checks, policyMoveCheck); !ok || c.Outcome != policy.Pass || !strings.Contains(c.Detail, "22222222") {
		t.Fatalf("policy.move: %+v", c)
	}
	if c, ok := findCheck(p.Checks, "validation.bound"); !ok || c.Outcome != policy.Skipped || !strings.Contains(c.Detail, "no validation") {
		t.Fatalf("validation.bound: %+v", c)
	}
	if got, _ := h.result(t, "gate").Facts["gate.kind"].(string); got != permit.KindPolicy {
		t.Fatalf("gate.kind = %q", got)
	}
	if v, _ := readFacts(t, h).String(factPermitKind); v != permit.KindPolicy {
		t.Fatalf("permit.kind = %q", v)
	}
	if got := priorFact(t, h); got != priorEvaluated {
		t.Fatalf("prior = %q", got)
	}
}

// The prior view runs the same reduced rule list, so a policy PERMIT is not denied by
// plan_not_empty at the tag, and a prior blackout still denies as prior.blackout.
func TestGatePolicyPermitIsJudgedByThePriorPolicyToo(t *testing.T) {
	cur := policyConfig(priorOn)
	h, _, code := moveGate(t, emptyPlan(), cur, policyConfig(priorOn+laterBlackout), nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d", code)
	}
	if c, ok := findCheck(readPermit(t, h).Checks, priorCheck); !ok || !strings.Contains(c.Detail, "rules ran") {
		t.Fatalf("policy.prior: %+v", c)
	}
	// The tag's blackout covers today, so the policy at the tag denies the move.
	bothOn := policyConfig(priorOn + blackoutQA)
	h, _, code = moveGate(t, emptyPlan(), bothOn, bothOn, nul("glassops.yaml"), nil)
	p := readPermit(t, h)
	if code != exitcode.Fail || p.Allow || p.Kind != permit.KindPolicy {
		t.Fatalf("exit %d allow %v kind %q", code, p.Allow, p.Kind)
	}
	if c, ok := findCheck(p.Checks, "prior.blackout"); !ok || c.Outcome != policy.Fail {
		t.Fatalf("prior.blackout: %+v", c)
	}
}

func TestGatePolicyPermitDeniesATagThatIsNotAnAncestor(t *testing.T) {
	cur := policyConfig(priorOn)
	installGateFakes(t, moveRules()...)
	h, _ := gateHarness(t, cur)
	writeGatePlan(t, h, emptyPlan())
	s := &gitStub{answers: map[string]string{
		"rev-parse --show-prefix": "", policyRemoteKey: "",
		policyTagKey: policyTagSHA + "\n", policyDiffKey: nul("glassops.yaml"),
		tagCfgKey: "glassops.yaml\n", tagShowKey: policyConfig(priorOn + blackoutQA),
		// The ancestry check is not answered, so git cannot tell and the move is refused.
	}}
	s.install(h)
	if code := h.gate("--target", "qa"); code != exitcode.Fail {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	c, ok := findCheck(p.Checks, policyMoveCheck)
	if p.Allow || !ok || c.Outcome != policy.Fail || !strings.Contains(c.Detail, "cannot move") {
		t.Fatalf("allow %v, policy.move %+v", p.Allow, c)
	}
}

// Every other case stays a deploy PERMIT, which plan_not_empty denies for an empty plan.
func TestGateStaysADeployPermitOutsideThePolicyMoveConditions(t *testing.T) {
	cur := policyConfig(priorOn)
	tagCfg := policyConfig(priorOn + blackoutQA)
	notEmpty := providers.ChangeSet{Destructive: []string{}, Facts: map[string]any{}}
	cases := []struct {
		name   string
		cs     providers.ChangeSet
		cur    string
		tagCfg string
		diff   string
	}{
		{"plan has metadata, with the hint set", func() providers.ChangeSet { c := notEmpty; c.PolicyOnly = true; return c }(), cur, tagCfg, nul("glassops.yaml")},
		{"no policy file changed", emptyPlan(), cur, tagCfg, nul("README.md")},
		{"prior_policy is off", emptyPlan(), gateConfig, policyConfig(blackoutQA), nul("glassops.yaml")},
		{"destructive change", func() providers.ChangeSet { c := emptyPlan(); c.Destructive = []string{"x"}; return c }(), cur, tagCfg, nul("glassops.yaml")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _, code := moveGate(t, tc.cs, tc.cur, tc.tagCfg, tc.diff, nil)
			p := readPermit(t, h)
			if p.Kind != "" {
				t.Fatalf("kind %q, want a deploy PERMIT", p.Kind)
			}
			if code != exitcode.Fail || p.Allow {
				t.Fatalf("exit %d allow %v, output:\n%s", code, p.Allow, h.out)
			}
		})
	}
}

// A plan file that claims policy_only does not make a policy PERMIT: gate reads git itself.
func TestGateIgnoresThePolicyOnlyHintInThePlanFile(t *testing.T) {
	cur := policyConfig(priorOn)
	cs := emptyPlan()
	cs.PolicyOnly = true
	// Nothing in git is a policy file, so the hint is a lie.
	h, _, code := moveGate(t, cs, cur, policyConfig(priorOn), nul("force-app/main/default/classes/A.cls"), nil)
	p := readPermit(t, h)
	if p.Kind != "" || p.Allow || code != exitcode.Fail {
		t.Fatalf("exit %d kind %q allow %v", code, p.Kind, p.Allow)
	}
	// The same plan without the hint gives the same PERMIT kind when git shows policy files.
	cs.PolicyOnly = false
	h, _, code = moveGate(t, cs, cur, policyConfig(priorOn+laterBlackout), nul("glassops.yaml"), nil)
	if p := readPermit(t, h); code != exitcode.OK || p.Kind != permit.KindPolicy {
		t.Fatalf("exit %d kind %q", code, p.Kind)
	}
}

func TestGateNeverMakesAPolicyPermitForAnEphemeralTarget(t *testing.T) {
	installGateFakes(t, moveRules()...)
	h, _ := gateHarness(t, policyConfig(priorOn))
	writeGatePlan(t, h, emptyPlan())
	if code := h.gate("--target", "scratch"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if p := readPermit(t, h); p.Kind != "" {
		t.Fatalf("kind %q", p.Kind)
	}
}

func TestPolicyMoveAppliesIsFalseForEachMissingCondition(t *testing.T) {
	ok := func() (providers.ChangeSet, bool, policyHistory, *priorState) {
		return emptyPlan(), false, policyHistory{ok: true, tagged: true, touched: true}, &priorState{mode: priorEvaluated}
	}
	cs, eph, hist, prior := ok()
	if !policyMoveApplies(cs, eph, hist, prior) {
		t.Fatal("the base case does not apply")
	}
	mutations := map[string]func(*providers.ChangeSet, *bool, *policyHistory, **priorState){
		"not empty":   func(c *providers.ChangeSet, _ *bool, _ *policyHistory, _ **priorState) { c.Empty = false },
		"destructive": func(c *providers.ChangeSet, _ *bool, _ *policyHistory, _ **priorState) { c.Destructive = []string{"a"} },
		"agents": func(c *providers.ChangeSet, _ *bool, _ *policyHistory, _ **priorState) {
			c.Agents = []providers.AgentRelease{{}}
		},
		"ephemeral":   func(_ *providers.ChangeSet, e *bool, _ *policyHistory, _ **priorState) { *e = true },
		"history":     func(_ *providers.ChangeSet, _ *bool, h *policyHistory, _ **priorState) { h.ok = false },
		"no tag":      func(_ *providers.ChangeSet, _ *bool, h *policyHistory, _ **priorState) { h.tagged = false },
		"not touched": func(_ *providers.ChangeSet, _ *bool, h *policyHistory, _ **priorState) { h.touched = false },
		"prior off": func(_ *providers.ChangeSet, _ *bool, _ *policyHistory, p **priorState) {
			*p = &priorState{mode: priorOff}
		},
		"prior missing": func(_ *providers.ChangeSet, _ *bool, _ *policyHistory, p **priorState) { *p = nil },
	}
	for name, mutate := range mutations {
		cs, eph, hist, prior := ok()
		mutate(&cs, &eph, &hist, &prior)
		if policyMoveApplies(cs, eph, hist, prior) {
			t.Errorf("%s: still applies", name)
		}
	}
}
