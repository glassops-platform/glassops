package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

const decisionsQA = "  decisions:\n    plan_not_empty: ADR-013\n    validate_passed: ADR-044\n    blackout: ADR-051\n"

func TestGateWritesDecisionReferences(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass), fixedRule("coverage_min", policy.Pass))
	h, _ := gateHarness(t, policyConfig(decisionsQA))
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output %s", code, h.out.String())
	}
	p := readPermit(t, h)
	verifySigned(t, p)
	want := map[string]string{"plan_not_empty": "ADR-013", "validate_passed": "ADR-044"}
	for _, c := range p.Checks {
		if c.Decision != want[c.Rule] {
			t.Errorf("PERMIT check %s has decision %q, want %q", c.Rule, c.Decision, want[c.Rule])
		}
	}
	for _, c := range h.result(t, "gate").Checks {
		if c.Decision != want[c.Name] {
			t.Errorf("gate.json check %s has decision %q, want %q", c.Name, c.Decision, want[c.Name])
		}
	}
	// The strict reader of this release takes the field, and the reader of an older one, which
	// does not know it, refuses the PERMIT.
	path := filepath.Join(h.dir, ".glassops", "permit.json")
	if _, err := permit.Read(path); err != nil {
		t.Fatalf("permit.Read: %v", err)
	}
}

func TestGateWithoutDecisionsWritesNoDecisionField(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output %s", code, h.out.String())
	}
	for _, name := range []string{"permit.json", filepath.Join("results", "gate.json")} {
		data, err := os.ReadFile(filepath.Join(h.dir, ".glassops", name))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(`"decision"`)) {
			t.Errorf("%s has a decision field with none configured", name)
		}
	}
}

// oldCheck is the check of a release before the decision field. The PERMIT reader refuses
// fields it does not know, so this shows what such a release does with a new PERMIT.
type oldCheck struct {
	Rule      string `json:"rule"`
	Outcome   string `json:"outcome"`
	Detail    string `json:"detail"`
	Mechanism string `json:"mechanism,omitempty"`
	Approver  string `json:"approver,omitempty"`
}

func TestOlderReadersTakeAPermitOnlyWithoutReferences(t *testing.T) {
	for ref, refused := range map[string]bool{"": false, "ADR-044": true} {
		data, err := json.Marshal(policy.Result{Rule: "coverage_min", Outcome: policy.Pass, Decision: ref})
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&oldCheck{}); (err != nil) != refused {
			t.Errorf("reference %q: error %v, want refused %v", ref, err, refused)
		}
	}
}

func TestGateRefusesABadReferenceBeforeAnyLogin(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	const secret = "00D000000000009AAA"
	h, fp := gateHarness(t, policyConfig("  decisions:\n    coverage_min: "+secret+"\n"))
	logins := 0
	fp.auth = func(providers.Target) error { logins++; return nil }
	if code := h.gate("--target", "qa"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2", code)
	}
	if logins != 0 {
		t.Errorf("%d logins, want none", logins)
	}
	if out := h.out.String(); strings.Contains(out, secret) {
		t.Errorf("the output repeats the refused value: %s", out)
	}
}

// A denial of the policy at the deployed tag names the decision that policy gave, not the one
// the change brings.
func TestGatePriorDenialKeepsTheOldPolicysReference(t *testing.T) {
	old := policyConfig(priorOn + blackoutQA + "  decisions:\n    blackout: ADR-OLD\n")
	cur := policyConfig(priorOn + "  decisions:\n    blackout: ADR-NEW\n")
	h, _, code := priorGate(t, blackoutRules, cur, old, nul("glassops.yaml"), nil)
	if code != exitcode.Fail {
		t.Fatalf("exit %d, want 1, output %s", code, h.out.String())
	}
	checks := readPermit(t, h).Checks
	for rule, want := range map[string]string{"blackout": "ADR-NEW", "prior.blackout": "ADR-OLD", priorCheck: ""} {
		c, ok := findCheck(checks, rule)
		if !ok || c.Decision != want {
			t.Errorf("%s has decision %q (found %v), want %q", rule, c.Decision, ok, want)
		}
	}
}

// Every PERMIT kind that lists validate_passed gives it its reference, also when it is skipped
// because there is no plan.
func TestOperationsAndReadPermitsCarryDecisions(t *testing.T) {
	const decisions = "  decisions:\n    validate_passed: ADR-044\n    plan_not_empty: ADR-013\n    separation_of_duties: ADR-021\n"
	want := map[string]string{"validate_passed": "ADR-044", "plan_not_empty": "ADR-013", "separation_of_duties": "ADR-021"}
	check := func(t *testing.T, checks []policy.Result) {
		t.Helper()
		seen := 0
		for _, c := range checks {
			if c.Decision != want[c.Rule] {
				t.Errorf("%s has decision %q, want %q", c.Rule, c.Decision, want[c.Rule])
			}
			if want[c.Rule] != "" {
				seen++
			}
		}
		if seen != len(want) {
			t.Errorf("%d of the %d rules with a reference are listed: %+v", seen, len(want), checks)
		}
	}
	t.Run("operations", func(t *testing.T) {
		h, _ := opsHarness(t, "policy:\n"+decisions)
		if code := h.ops("heartbeat"); code != exitcode.OK {
			t.Fatalf("exit %d, output %s", code, h.out.String())
		}
		check(t, readPermit(t, h).Checks)
	})
	t.Run("read", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, decisions)
		if code := e.gateRead(); code != exitcode.OK {
			t.Fatalf("exit %d, output %s", code, e.out.String())
		}
		check(t, readPermit(t, e.harness).Checks)
	})
}
