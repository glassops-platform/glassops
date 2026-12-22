package report

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

func TestReportNamesDecisions(t *testing.T) {
	dir := t.TempDir()
	r := res("gate", 0, run.StatusPass, "prod")
	r.AddCheck("coverage_min", run.StatusFail, "coverage is 70%")
	r.Checks[len(r.Checks)-1].Decision = "ADR-044"
	_, _ = r.Write(dir, func() time.Time { return t0 })

	// With no PERMIT the gate result stands in for it.
	b, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	const message = "coverage_min: coverage is 70% (decision ADR-044)"
	if got := findings(b); len(got) != 1 || got[0].Message.Text != message {
		t.Errorf("findings from gate.json %+v, want %q", got, message)
	}

	p := permit.Permit{Schema: permit.Schema, Target: permit.Target{Name: "prod", Tier: "prod"}, Checks: []policy.Result{
		{Rule: "coverage_min", Outcome: policy.Fail, Detail: "coverage is 70%", Decision: "ADR-044"},
		{Rule: "window.prod", Outcome: policy.Fail, Detail: "closed"},
	}}
	writeJSON(t, filepath.Join(dir, "permit.json"), p)
	if b, err = Load(dir); err != nil {
		t.Fatal(err)
	}
	got := findings(b)
	if len(got) != 2 || got[0].Message.Text != message || got[1].Message.Text != "window.prod: closed" {
		t.Errorf("findings from the PERMIT %+v", got)
	}
	if s := Summary(b); !strings.Contains(s, "| Rule | Outcome | Decision | Detail |") ||
		!strings.Contains(s, "| coverage_min | fail | ADR-044 | coverage is 70% |") ||
		!strings.Contains(s, "| window.prod | fail |  | closed |") {
		t.Errorf("summary:\n%s", s)
	}
	p.Checks[0].Decision = ""
	writeJSON(t, filepath.Join(dir, "permit.json"), p)
	if b, err = Load(dir); err != nil {
		t.Fatal(err)
	}
	if s := Summary(b); !strings.Contains(s, "| Rule | Outcome | Detail |") || strings.Contains(s, "Decision |") {
		t.Errorf("summary without a reference:\n%s", s)
	}
}
