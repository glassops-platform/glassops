package cli

import (
	"encoding/json"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/providers"
)

const planTagKey = "rev-parse --verify --quiet refs/tags/glassops/deployed/qa^{commit}"

var planDiffKey = "diff --name-only --no-renames -z " + planBase + " " + planHead

const planPolicyConfig = `version: 1
targets:
  qa:
    tier: qa
policy:
  prior_policy: true
`

// planPolicyOnly runs plan for qa with an empty plan and the tag at planBase.
func planPolicyOnly(t *testing.T, cfg string, empty bool, diff string, extra map[string]string) (*harness, providers.ChangeSet, int) {
	t.Helper()
	cs := deltaSet()
	cs.Empty, cs.Destructive = empty, []string{}
	answers := gitAnswers(map[string]string{
		planTagKey: planBase, "rev-parse --show-prefix": "", planDiffKey: diff,
	})
	for k, v := range extra {
		answers[k] = v
	}
	h, _, _ := planHarness(t, cs, nil, answers)
	h.write(t, "glassops.yaml", cfg)
	code := h.exec("plan", "--target", "qa")
	got, err := providers.ReadChangeSet(filepath.Join(h.dir, ".glassops", "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	return h, got, code
}

func TestPlanMarksAnEmptyPolicyOnlyChange(t *testing.T) {
	h, cs, code := planPolicyOnly(t, planPolicyConfig, true, nul("glassops.yaml"), nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if !cs.Empty || !cs.PolicyOnly {
		t.Fatalf("plan = %+v", cs)
	}
	if v := h.result(t, "plan").Facts["plan.policy_only"]; v != true {
		t.Fatalf("plan.policy_only = %v", v)
	}
}

func TestPlanDoesNotMarkOtherPlans(t *testing.T) {
	cases := []struct {
		name  string
		cfg   string
		empty bool
		diff  string
	}{
		{"the plan has metadata", planPolicyConfig, false, nul("glassops.yaml")},
		{"no policy file changed", planPolicyConfig, true, nul("README.md")},
		{"prior_policy is off", "version: 1\ntargets:\n  qa:\n    tier: qa\n", true, nul("glassops.yaml")},
		{"a workflow changed with prior_policy on", planPolicyConfig, true, nul(".github/workflows/x.yml")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, cs, code := planPolicyOnly(t, tc.cfg, tc.empty, tc.diff, nil)
			if code != exitcode.OK {
				t.Fatalf("exit %d, output:\n%s", code, h.out)
			}
			// Only the workflow case is a policy file, and it is marked.
			want := tc.name == "a workflow changed with prior_policy on"
			if cs.PolicyOnly != want {
				t.Fatalf("policy_only = %v, want %v", cs.PolicyOnly, want)
			}
		})
	}
}

// A change that turns prior_policy off is still judged by the policy at the tag, so it is marked.
func TestPlanMarksAChangeThatTurnsPriorPolicyOff(t *testing.T) {
	off := "version: 1\ntargets:\n  qa:\n    tier: qa\n"
	_, cs, code := planPolicyOnly(t, off, true, nul("glassops.yaml"), map[string]string{
		"ls-tree --full-tree --name-only " + planBase + " -- glassops.yaml": "glassops.yaml",
		"show " + planBase + ":glassops.yaml":                               planPolicyConfig,
	})
	if code != exitcode.OK || !cs.PolicyOnly {
		t.Fatalf("exit %d, policy_only %v", code, cs.PolicyOnly)
	}
	// With prior_policy off at the tag too, it is not.
	_, cs, _ = planPolicyOnly(t, off, true, nul("glassops.yaml"), map[string]string{
		"ls-tree --full-tree --name-only " + planBase + " -- glassops.yaml": "glassops.yaml",
		"show " + planBase + ":glassops.yaml":                               off,
	})
	if cs.PolicyOnly {
		t.Fatal("marked although neither config has prior_policy on")
	}
}

// The hint is not part of what the plan hash covers, and an unmarked plan has no field.
func TestPolicyOnlyDoesNotChangeTheHashOrAPlanWithoutIt(t *testing.T) {
	cs := deltaSet()
	cs.Empty = true
	plain := permit.ChangeSetDigest(cs)
	cs.PolicyOnly = true
	if permit.ChangeSetDigest(cs) != plain || cs.SHA256 != "abc" {
		t.Fatal("the hint changed the change set digest")
	}
	cs.PolicyOnly = false
	data, err := json.Marshal(cs)
	if err != nil || strings.Contains(string(data), "policy_only") {
		t.Fatalf("an unmarked plan carries the field: %s %v", data, err)
	}
}

// A target with no deployed tag, or a git failure, gives no hint.
func TestPlanHintNeedsATagAndReadableGit(t *testing.T) {
	cs := deltaSet()
	cs.Empty, cs.Destructive = true, []string{}
	// No tag: the first deploy rule plans the whole source, and no hint is set.
	h, _, _ := planHarness(t, cs, nil, gitAnswers(map[string]string{"rev-parse --show-prefix": ""}))
	h.write(t, "glassops.yaml", planPolicyConfig)
	if code := h.exec("plan", "--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	got, _ := providers.ReadChangeSet(filepath.Join(h.dir, ".glassops", "plan.json"))
	if got.PolicyOnly {
		t.Fatal("a first deploy was marked")
	}
	// The diff cannot be read, so no hint is set and the plan still succeeds.
	h2, _, _ := planHarness(t, cs, nil, gitAnswers(map[string]string{planTagKey: planBase, "rev-parse --show-prefix": ""}))
	h2.write(t, "glassops.yaml", planPolicyConfig)
	if code := h2.exec("plan", "--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h2.out)
	}
	if got, _ := providers.ReadChangeSet(filepath.Join(h2.dir, ".glassops", "plan.json")); got.PolicyOnly {
		t.Fatal("an unreadable diff was marked")
	}
}

// run reads the hint the plan step wrote, so gate and deploy still run after an empty plan that
// carries it, and every other step is skipped as before.
func TestRunLetsGateAndDeployFollowAPolicyOnlyPlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		diff string
		ran  bool
	}{{"policy file changed", nul("glassops.yaml"), true}, {"no policy file", nul("README.md"), false}} {
		t.Run(tc.name, func(t *testing.T) {
			cs := deltaSet()
			cs.Empty, cs.Destructive = true, []string{}
			h, _, _ := planHarness(t, cs, nil, gitAnswers(map[string]string{
				planTagKey: planBase, "rev-parse --show-prefix": "", planDiffKey: tc.diff,
			}))
			h.write(t, "glassops.yaml", planPolicyConfig+"pipelines:\n  deploy:\n    - plan --target qa\n    - validate --target qa\n    - gate --target qa\n    - deploy --target qa\n    - step: report\n      when: always\n")
			h.exec("run", "deploy")
			recs := runSteps(t, h.result(t, "run"))
			ran := map[string]bool{}
			for _, r := range recs {
				ran[r.Step] = !r.Skipped
			}
			if ran["gate"] != tc.ran {
				t.Fatalf("ran %v, output:\n%s", ran, h.out)
			}
			if ran["validate"] || !ran["plan"] || !ran["report"] {
				t.Fatalf("ran %v", ran)
			}
		})
	}
}
