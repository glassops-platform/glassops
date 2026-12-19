package pipeline

import (
	"context"
	"reflect"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
)

func policyOnlySteps(t *testing.T) []Step {
	return mustParse(t,
		config.Step{Run: "plan --target prod"},
		config.Step{Run: "validate --target prod"},
		config.Step{Run: "gate --target prod"},
		config.Step{Run: "deploy --target prod"},
		config.Step{Run: "verify --target prod"},
		config.Step{Run: "exec", Exec: "echo hi"},
		config.Step{Run: "report", When: "always"},
	)
}

func TestRunPolicyOnlyPlanStillRunsGateAndDeploy(t *testing.T) {
	f := &fakeRun{empty: true}
	r := f.runner()
	r.PolicyOnly = func() bool { return true }
	out := r.Run(context.Background(), policyOnlySteps(t))
	if want := []string{"plan", "gate", "deploy", "report"}; !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("ran %v, want %v", f.calls, want)
	}
	if !out.EmptyPlan || !out.PolicyOnly || out.Exit != exitcode.OK {
		t.Fatalf("outcome %+v", out)
	}
	// The skipped steps keep today's reason.
	for _, rec := range out.Records {
		if rec.Skipped && rec.SkipReason != SkipEmptyPlan {
			t.Errorf("step %s skipped for %q", rec.Step, rec.SkipReason)
		}
	}
}

func TestRunEmptyPlanWithoutTheHintSkipsGateAndDeploy(t *testing.T) {
	for name, hint := range map[string]func() bool{"no callback": nil, "false": func() bool { return false }} {
		f := &fakeRun{empty: true}
		r := f.runner()
		r.PolicyOnly = hint
		out := r.Run(context.Background(), policyOnlySteps(t))
		if want := []string{"plan", "report"}; !reflect.DeepEqual(f.calls, want) {
			t.Errorf("%s: ran %v, want %v", name, f.calls, want)
		}
		if out.PolicyOnly {
			t.Errorf("%s: PolicyOnly is set", name)
		}
	}
}

// The hint is only read after an empty plan, so a plan with metadata runs every step as before.
func TestRunPolicyOnlyIsNotReadForANonEmptyPlan(t *testing.T) {
	f := &fakeRun{empty: false}
	r := f.runner()
	called := false
	r.PolicyOnly = func() bool { called = true; return true }
	out := r.Run(context.Background(), policyOnlySteps(t))
	if called || out.PolicyOnly || len(f.calls) != 7 {
		t.Fatalf("called %v, outcome %+v, ran %v", called, out, f.calls)
	}
}

// The hint does not lift the other conditions: a failed gate still skips deploy, and a step
// named gate that is an exec step is not a glassops gate.
func TestRunPolicyOnlyKeepsTheWhenRules(t *testing.T) {
	f := &fakeRun{empty: true, codes: map[string]int{"gate": 1}}
	r := f.runner()
	r.PolicyOnly = func() bool { return true }
	out := r.Run(context.Background(), policyOnlySteps(t))
	if want := []string{"plan", "gate", "report"}; !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("ran %v, want %v", f.calls, want)
	}
	if out.Exit != exitcode.Fail {
		t.Fatalf("exit %d", out.Exit)
	}
	for _, rec := range out.Records {
		if rec.Step == "deploy" && rec.SkipReason != SkipEarlierFailed {
			t.Errorf("deploy skip reason %q", rec.SkipReason)
		}
	}
	if runsAfterPolicyOnlyPlan(Step{Name: config.ExecStep, Exec: "gate", When: Success}) {
		t.Error("an exec step counts as gate")
	}
	for _, name := range []string{"plan", "validate", "verify", "env", "check", "analyze", "test", "report"} {
		if runsAfterPolicyOnlyPlan(Step{Name: name}) {
			t.Errorf("%s runs after a policy only plan", name)
		}
	}
}
