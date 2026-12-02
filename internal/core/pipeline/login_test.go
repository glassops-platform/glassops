package pipeline

import (
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
)

func TestParseCarriesTheExecLogin(t *testing.T) {
	steps, err := Parse([]config.Step{{Run: "exec", Exec: "node a.js", Target: "prod", Login: "site-build"}})
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].Target != "prod" || steps[0].Login != "site-build" {
		t.Fatalf("step = %+v", steps[0])
	}
}

func TestParseRefusesALoginOnAGlassopsStep(t *testing.T) {
	_, err := Parse([]config.Step{{Run: "plan", Login: "site-build"}})
	if err == nil || !strings.Contains(err.Error(), "login is only for exec steps") {
		t.Fatalf("err = %v", err)
	}
}
