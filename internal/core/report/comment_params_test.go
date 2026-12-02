package report

import (
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// The PR comment shows each value an operations PERMIT binds, so the approver sees what runs.
func TestCommentShowsOperationParams(t *testing.T) {
	b := &Bundle{
		Results: []run.Result{{Step: "gate", Status: run.StatusPass}},
		Permit: &permit.Permit{
			Kind: permit.KindOperations, Allow: true, Target: permit.Target{Name: "prod", Tier: "prod"},
			Operations: []string{"publish-site", "run-apex"},
			OperationParams: map[string]map[string]permit.ParamValue{
				"publish-site": {"site": {Value: "Portfolio | x"}},
				"run-apex":     {"script": {Value: "scripts/apex/fix.apex", Blob: "8ab686eafeb1f44702738c8b0f24f2567c36da6d"}},
			},
		},
	}
	got := Comment(b)
	for _, want := range []string{
		"Operations: publish-site, run-apex.",
		"| Operation | Param | Value |",
		`| publish-site | site | "Portfolio \| x" |`,
		`| run-apex | script | "scripts/apex/fix.apex" (blob 8ab686eafeb1) |`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("the comment lacks %q:\n%s", want, got)
		}
	}
}
