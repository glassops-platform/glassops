package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// orgMinConfig sets coverage_min and test.coverage.org_min, so gate runs coverage_min.org
// when test.org_coverage is present.
var orgMinConfig = strings.Replace(gateConfig, "  permit_ttl: 90m\n",
	"  permit_ttl: 90m\n  rules:\n    coverage_min: 75\n", 1) + "test:\n  coverage: { org_min: 80 }\n"

func testResultFor(target string, orgCoverage int) *run.Result {
	r := run.New("test", nil)
	r.Target = target
	r.Facts["test.ran"] = 10
	r.Facts["test.failed"] = 0
	r.Facts["test.org_coverage"] = orgCoverage
	return r
}

func readFactsFile(t *testing.T, h *harness) map[string]any {
	t.Helper()
	d, err := facts.Read(filepath.Join(h.dir, ".glassops", "facts.json"))
	if err != nil {
		t.Fatal(err)
	}
	return d.Facts
}

// glassops test writes test.org_coverage to results/test.json. gate must read it, so an org
// below test.coverage.org_min denies.
func TestGateReadsOrgCoverageFromTheTestResult(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass), policy.CoverageMin{})
	h, _ := gateHarness(t, orgMinConfig)
	writeResult(t, h, testResultFor("prod", 60))

	code := h.gate("--target", "prod")
	p := readPermit(t, h)
	c, ok := findCheck(p.Checks, "coverage_min.org")
	if !ok {
		t.Fatalf("no coverage_min.org check, so gate did not read results/test.json. Checks: %+v", p.Checks)
	}
	if c.Outcome != policy.Fail || !strings.Contains(c.Detail, "60%") {
		t.Fatalf("coverage_min.org = %s (%s), want fail naming 60%%", c.Outcome, c.Detail)
	}
	if code != exitcode.Fail || p.Allow {
		t.Fatalf("exit %d and allow = %v, want exit %d and a deny", code, p.Allow, exitcode.Fail)
	}
}

// Coverage measured in another org says nothing about this target, so a test result for qa
// is not read for prod, and gate says so in gate.ignored_results.
func TestGateIgnoresATestResultForAnotherTarget(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass), policy.CoverageMin{})
	h, _ := gateHarness(t, orgMinConfig)
	writeResult(t, h, testResultFor("qa", 60))

	h.gate("--target", "prod")
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "coverage_min.org"); ok {
		t.Fatalf("coverage_min.org ran (%s, %s) on a test result for qa", c.Outcome, c.Detail)
	}
	f := readFactsFile(t, h)
	if _, ok := f["test.org_coverage"]; ok {
		t.Fatal("test.org_coverage from the qa result reached the prod facts")
	}
	got, _ := f["gate.ignored_results"].([]any)
	if len(got) != 1 || !strings.Contains(got[0].(string), "target qa, not prod") {
		t.Fatalf("gate.ignored_results = %v, want one entry naming qa and prod", f["gate.ignored_results"])
	}
}

// analyze, test and check carry only their own prefix. A provider fact in test.json must not
// replace the one validate recorded, and a validate. fact in analyze.json is not copied.
func TestGateCopiesOnlyEachStepsOwnPrefix(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	v := validateFor(t, h, "prod", run.StatusPass, "")
	v.Facts["salesforce.tests_total"] = 5
	writeResult(t, h, v)
	tr := testResultFor("prod", 90)
	tr.Facts["salesforce.tests_total"] = 999
	tr.Facts["analyze.total"] = 7
	writeResult(t, h, tr)
	a := run.New("analyze", nil)
	a.Facts["analyze.total"] = 3
	a.Facts["validate.plan_sha256"] = "not-the-plan"
	writeResult(t, h, a)
	c := run.New("check", nil)
	c.Facts["check.passed"] = 2
	c.Facts["test.org_coverage"] = 1
	writeResult(t, h, c)

	h.gate("--target", "prod")
	f := readFactsFile(t, h)
	want := map[string]float64{
		"salesforce.tests_total": 5,
		"analyze.total":          3,
		"test.org_coverage":      90,
		"check.passed":           2,
	}
	for k, w := range want {
		if got, _ := f[k].(float64); got != w {
			t.Errorf("%s = %v, want %v", k, f[k], w)
		}
	}
	if got := f["validate.plan_sha256"]; got == "not-the-plan" {
		t.Error("analyze.json replaced validate.plan_sha256")
	}
}

// An analyze result that exists but cannot be read is an evidence failure, like plan and
// validate, because a limit could otherwise be skipped by a broken file.
func TestGateDeniesOnAnUnreadableAnalyzeResult(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	dir := filepath.Join(h.dir, ".glassops", "results")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "analyze.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	code := h.gate("--target", "prod")
	p := readPermit(t, h)
	if _, ok := findCheck(p.Checks, evidencePrefix+"results.analyze"); !ok {
		t.Fatalf("no %sresults.analyze check, checks: %+v", evidencePrefix, p.Checks)
	}
	if code != exitcode.Error || p.Allow {
		t.Fatalf("exit %d and allow = %v, want exit %d and a deny", code, p.Allow, exitcode.Error)
	}
}
