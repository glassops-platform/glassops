package pipeline

import (
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
)

func TestParseOpStep(t *testing.T) {
	steps, err := Parse([]config.Step{
		{Run: "exec", Op: "heartbeat"},
		{Run: "exec", Exec: "echo hi", Target: "qa"},
	})
	if err != nil {
		t.Fatal(err)
	}
	op := steps[0]
	if !op.IsExec() || op.Op != "heartbeat" || op.Exec != "" || op.Target != "" || op.Login != "" || op.ExecN != 1 {
		t.Fatalf("op step = %+v", op)
	}
	if plain := steps[1]; plain.Op != "" || plain.Exec != "echo hi" || plain.ExecN != 2 {
		t.Fatalf("plain step = %+v", plain)
	}
}

func TestParseOpStepRefusals(t *testing.T) {
	cases := []struct {
		name string
		step config.Step
		want string
	}{
		{"op with run", config.Step{Run: "exec", Op: "x", Exec: "echo"}, "cannot also set run, target or login"},
		{"op with target", config.Step{Run: "exec", Op: "x", Target: "qa"}, "cannot also set run, target or login"},
		{"op with login", config.Step{Run: "exec", Op: "x", Login: "a"}, "cannot also set run, target or login"},
		{"op on a glassops step", config.Step{Run: "plan", Op: "x"}, "op is only for exec steps"},
		{"exec with neither", config.Step{Run: "exec"}, "needs run or op"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]config.Step{tc.step})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestParseOpStepPermit(t *testing.T) {
	steps, err := Parse([]config.Step{{Run: "exec", Op: "heartbeat", Permit: ".glassops/ops/heartbeat.json"}})
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].PermitPath != ".glassops/ops/heartbeat.json" {
		t.Fatalf("step = %+v", steps[0])
	}
	for name, step := range map[string]config.Step{
		"permit on a run step":      {Run: "exec", Exec: "echo", Permit: "p.json"},
		"permit on a glassops step": {Run: "plan", Permit: "p.json"},
	} {
		if _, err := Parse([]config.Step{step}); err == nil || !strings.Contains(err.Error(), "permit is only for op steps") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	for _, p := range []string{"/etc/permit.json", `C:\permit.json`, "C:/permit.json", `\\server\share\p.json`, "..", "../p.json", "a/../../p.json", `..\p.json`, ".", "a/.."} {
		if _, err := Parse([]config.Step{{Run: "exec", Op: "x", Permit: p}}); err == nil || !strings.Contains(err.Error(), "inside the project dir") {
			t.Fatalf("permit %q: err = %v", p, err)
		}
	}
}
