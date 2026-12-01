package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

func TestGateValidateResultInPermit(t *testing.T) {
	cases := []struct {
		name    string
		target  string
		result  func(t *testing.T, h *harness) *run.Result
		code    int
		status  string
		matches bool
	}{
		{"failed validate of this plan on prod is recorded with the deny", "prod",
			func(t *testing.T, h *harness) *run.Result { return validateFor(t, h, "prod", run.StatusFail, "") },
			exitcode.Fail, "fail", true},
		{"passed validate", "prod",
			func(t *testing.T, h *harness) *run.Result { return validateFor(t, h, "prod", run.StatusPass, "") },
			exitcode.OK, "pass", true},
		{"a result for another target is recorded and does not match", "prod",
			func(t *testing.T, h *harness) *run.Result { return validateFor(t, h, "qa", run.StatusFail, "") },
			exitcode.OK, "fail", false},
		{"a result for another plan does not match", "prod",
			func(t *testing.T, h *harness) *run.Result { return validateFor(t, h, "prod", run.StatusPass, "0000") },
			exitcode.OK, "pass", false},
		{"a tier validate_passed does not cover still records it", "qa",
			func(t *testing.T, h *harness) *run.Result { return validateFor(t, h, "qa", run.StatusFail, "") },
			exitcode.OK, "fail", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
			h, _ := gateHarness(t, gateConfig)
			r := tc.result(t, h)
			r.Facts["salesforce.deploy_id"] = "0Af000000000001AAA"
			r.Facts["validate.test_level"] = "RunLocalTests"
			r.Facts["salesforce.username"] = "someone@example.com"
			writeResult(t, h, r)
			if code := h.gate("--target", tc.target); code != tc.code {
				t.Fatalf("exit %d, want %d, output:\n%s", code, tc.code, h.out)
			}
			p := readPermit(t, h)
			verifySigned(t, p)
			vr := p.ValidateResult
			if vr == nil {
				t.Fatalf("no validate_result in %+v", p)
			}
			if vr.Status != tc.status || vr.Matches != tc.matches || vr.DeployID != "0Af000000000001AAA" || vr.TestLevel != "RunLocalTests" || vr.PlanSHA256 == "" {
				t.Fatalf("validate_result = %+v", vr)
			}
			if vr.Target != r.Target {
				t.Fatalf("target %q, want %q", vr.Target, r.Target)
			}
			raw, _ := json.Marshal(vr)
			if strings.Contains(string(raw), "example.com") {
				t.Fatalf("a user name reached the PERMIT: %s", raw)
			}
		})
	}
}

// With no validate result gate read, the field is absent.
func TestGateValidateResultAbsentWithoutAResult(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	if code := h.gate("--target", "prod"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if p := readPermit(t, h); p.ValidateResult != nil {
		t.Fatalf("validate_result = %+v", p.ValidateResult)
	}
}

// A validate result that cannot be read is an evidence failure and is not recorded.
func TestGateValidateResultAbsentWhenUnreadable(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	h.write(t, ".glassops/results/validate.json", "not json")
	if code := h.gate("--target", "prod"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if p := readPermit(t, h); p.ValidateResult != nil || p.Allow {
		t.Fatalf("PERMIT %+v", p)
	}
}
