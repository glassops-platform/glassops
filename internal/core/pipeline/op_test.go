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
