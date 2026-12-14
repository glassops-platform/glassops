package cli

import (
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// analyzerLimitConfig is gateConfig with analyzer_max_severity set to 1, so one severity 1
// violation is enough to deny.
var analyzerLimitConfig = strings.Replace(gateConfig, "  permit_ttl: 90m\n",
	"  permit_ttl: 90m\n  rules:\n    analyzer_max_severity: 1\n", 1)

// sev1Counts sets the facts glassops analyze records for one severity 1 violation.
func sev1Counts(r *run.Result) *run.Result {
	r.Facts["analyze.total"] = 1
	r.Facts["analyze.sev1"] = 1
	for _, k := range []string{"analyze.sev2", "analyze.sev3", "analyze.sev4", "analyze.sev5"} {
		r.Facts[k] = 0
	}
	return r
}

// analyzerCheck runs gate for prod with the real analyzer_max_severity rule and returns the
// exit code, the rule's result and whether the PERMIT allows.
func analyzerCheck(t *testing.T, h *harness) (int, policy.Result, bool) {
	t.Helper()
	code := h.gate("--target", "prod")
	p := readPermit(t, h)
	c, ok := findCheck(p.Checks, "analyzer_max_severity")
	if !ok {
		t.Fatalf("the PERMIT has no analyzer_max_severity check, output:\n%s", h.out)
	}
	return code, c, p.Allow
}

// glassops analyze writes its violation counts to results/analyze.json. With a limit set, a
// violation at that severity must deny. Up to v1.6.0-rc.6 gate took facts only from the plan
// and validate results, so the rule saw no analyze facts and was skipped.
func TestGateDeniesOnAViolationInTheAnalyzeResult(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass), policy.AnalyzerMaxSeverity{})
	h, _ := gateHarness(t, analyzerLimitConfig)
	writeResult(t, h, sev1Counts(run.New("analyze", nil)))

	code, c, allow := analyzerCheck(t, h)
	if c.Outcome != policy.Fail {
		t.Fatalf("analyzer_max_severity = %s (%s), want fail. gate did not read the counts in results/analyze.json", c.Outcome, c.Detail)
	}
	if code != exitcode.Fail || allow {
		t.Fatalf("exit %d and allow = %v, want exit %d and a deny, output:\n%s", code, allow, exitcode.Fail, h.out)
	}
}

// The control for the test above. The same counts in the validate result, which gate does
// read, reach the rule and deny. So the rule and this harness work, and the only difference
// between the two tests is which result file holds the counts.
func TestGateDeniesOnTheSameCountsInTheValidateResult(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass), policy.AnalyzerMaxSeverity{})
	h, _ := gateHarness(t, analyzerLimitConfig)
	writeResult(t, h, sev1Counts(validateFor(t, h, "prod", run.StatusPass, "")))

	code, c, allow := analyzerCheck(t, h)
	if c.Outcome != policy.Fail || !strings.Contains(c.Detail, "1 at severity 1") {
		t.Fatalf("analyzer_max_severity = %s (%s), want fail naming 1 at severity 1", c.Outcome, c.Detail)
	}
	if code != exitcode.Fail || allow {
		t.Fatalf("exit %d and allow = %v, want exit %d and a deny, output:\n%s", code, allow, exitcode.Fail, h.out)
	}
}

// With no analyze result at all the rule is skipped, which is right: the analyzer did not run.
func TestGateSkipsTheAnalyzerRuleWithNoAnalyzeResult(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass), policy.AnalyzerMaxSeverity{})
	h, _ := gateHarness(t, analyzerLimitConfig)

	code, c, allow := analyzerCheck(t, h)
	if c.Outcome != policy.Skipped || code != exitcode.OK || !allow {
		t.Fatalf("analyzer_max_severity = %s, exit %d, allow = %v, want skipped, exit 0 and an allow", c.Outcome, code, allow)
	}
}
