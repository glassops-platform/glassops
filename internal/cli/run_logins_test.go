package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// loginsConfig is sessionConfig on a qa target with two extra logins. The step uses site-build.
const loginsConfig = `version: 1
targets:
  qa:
    id: 00D000000000002AAA
    tier: qa
    auth: { method: sfdx-url, url: $SF_QA_AUTH_URL }
    logins:
      site-build: { method: sfdx-url, url: $SF_SITE_AUTH_URL }
      integration: { method: sfdx-url, url: $SF_INT_AUTH_URL }
salesforce:
  test_level: { qa: RunLocalTests }
pipelines:
  scripts:
    - step: exec
      run: ` + sessionCommand + `
      target: qa
      login: site-build
  default-login:
    - step: exec
      run: ` + sessionCommand + `
      target: qa
`

func TestExecSessionUsesTheNamedLogin(t *testing.T) {
	h := newSessionHarness(t, loginsConfig, bindSessionCommand)
	var seen []providers.Target
	h.fp.auth = func(tg providers.Target) error {
		h.authCalls++
		seen = append(seen, tg)
		return nil
	}
	sr := fakeSessionShell(t, 0)
	if code := h.runScripts(); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(seen) != 1 || seen[0].Login != "site-build" || seen[0].Auth.URL != "$SF_SITE_AUTH_URL" {
		t.Fatalf("Authenticate got %+v", seen)
	}
	if seen[0].Name != "qa" || seen[0].ID != "00D000000000002AAA" || seen[0].Tier != "qa" {
		t.Fatalf("the target itself changed: %+v", seen[0])
	}
	if sr.calls != 1 || !h.fp.allClosed() {
		t.Fatalf("command runs %d, closed %v", sr.calls, h.fp.allClosed())
	}
	r := h.result(t, "exec.1")
	if r.Status != run.StatusPass || r.Facts["exec.login"] != "site-build" || r.Facts["exec.target"] != "qa" {
		t.Fatalf("result = %+v", r)
	}
	if checkStatus(r, "guard") != run.StatusPass || checkStatus(r, "permit") != run.StatusPass {
		t.Fatalf("checks = %+v", r.Checks)
	}
	if d := detail(r, "guard"); !strings.Contains(d, "as login site-build") {
		t.Fatalf("guard detail %q", d)
	}
	if out := h.out.String(); strings.Contains(out, sessionToken) {
		t.Fatalf("the token was not masked in the output:\n%s", out)
	}
}

func TestExecSessionDefaultLoginHasNoLoginFact(t *testing.T) {
	h := newSessionHarness(t, loginsConfig, bindSessionCommand)
	var seen []providers.Target
	h.fp.auth = func(tg providers.Target) error { seen = append(seen, tg); return nil }
	fakeSessionShell(t, 0)
	if code := Execute(h.app, []string{"run", "default-login", "--dir", h.dir, "--ci", "github"}); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(seen) != 1 || seen[0].Login != "" || seen[0].Auth.URL != "$SF_QA_AUTH_URL" {
		t.Fatalf("Authenticate got %+v", seen)
	}
	r := h.result(t, "exec.1")
	if _, ok := r.Facts["exec.login"]; ok {
		t.Fatalf("exec.login is set for the default login: %v", r.Facts["exec.login"])
	}
}

// A login that reaches another org is stopped by the guard, which runs on every login, and
// the command never runs.
func TestExecSessionNamedLoginInAnotherOrgIsRefused(t *testing.T) {
	h := newSessionHarness(t, loginsConfig, bindSessionCommand)
	h.fp.auth = func(providers.Target) error { h.authCalls++; return nil }
	h.fp.describe = func(tg providers.Target) (providers.TargetInfo, error) {
		id := tg.ID
		if tg.Login == "site-build" {
			id = "00D000000000009AAA"
		}
		return providers.TargetInfo{ID: id, Kind: providers.KindSandbox, Facts: map[string]any{}}, nil
	}
	sr := fakeSessionShell(t, 0)
	if code := h.runScripts(); code == exitcode.OK {
		t.Fatalf("exit %d, want a refusal, output:\n%s", code, h.out)
	}
	if sr.calls != 0 || !h.fp.allClosed() {
		t.Fatalf("command runs %d, closed %v", sr.calls, h.fp.allClosed())
	}
	r := h.result(t, "exec.1")
	if checkStatus(r, "guard") != run.StatusError {
		t.Fatalf("checks = %+v", r.Checks)
	}
}

func TestTargetWithLogin(t *testing.T) {
	h := newSessionHarness(t, loginsConfig, nil)
	proj, err := h.app.loadProject(&globals{dir: h.dir})
	if err != nil {
		t.Fatal(err)
	}
	def, err := h.app.targetWithLogin(proj.cfg, "qa", "")
	if err != nil || def.Login != "" || def.Auth.URL != "$SF_QA_AUTH_URL" {
		t.Fatalf("default = %+v, %v", def, err)
	}
	got, err := h.app.targetWithLogin(proj.cfg, "qa", "integration")
	if err != nil || got.Login != "integration" || got.Auth.URL != "$SF_INT_AUTH_URL" || got.ID != def.ID || got.Tier != def.Tier {
		t.Fatalf("integration = %+v, %v", got, err)
	}
	if _, err := h.app.targetWithLogin(proj.cfg, "qa", "ghost"); err == nil || !strings.Contains(err.Error(), "integration, site-build") {
		t.Fatalf("unknown login error = %v", err)
	}
	if _, err := h.app.targetWithLogin(proj.cfg, "nope", "integration"); err == nil {
		t.Fatal("unknown target accepted")
	}
}

func TestDoctorAuthChecksEveryNamedLogin(t *testing.T) {
	h := newSessionHarness(t, loginsConfig, nil)
	var order []string
	h.fp.auth = func(tg providers.Target) error {
		order = append(order, tg.Name+"/"+tg.Login)
		if tg.Login == "integration" {
			return fmt.Errorf("bad credentials")
		}
		return nil
	}
	h.fp.describe = reportsAs(providers.KindSandbox)
	if code := h.exec("doctor", "--auth", "--target", "qa"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := strings.Join(order, ","); got != "qa/,qa/integration,qa/site-build" {
		t.Fatalf("logins tried: %s", got)
	}
	r := h.result(t, "doctor")
	if checkStatus(r, "auth.qa") != run.StatusPass || detail(r, "auth.qa") != "sandbox 00D000000000002AAA" {
		t.Fatalf("auth.qa = %s %q", checkStatus(r, "auth.qa"), detail(r, "auth.qa"))
	}
	if checkStatus(r, "auth.qa.site-build") != run.StatusPass || detail(r, "auth.qa.site-build") != "sandbox 00D000000000002AAA" {
		t.Fatalf("auth.qa.site-build = %s %q", checkStatus(r, "auth.qa.site-build"), detail(r, "auth.qa.site-build"))
	}
	if checkStatus(r, "auth.qa.integration") != run.StatusError {
		t.Fatalf("auth.qa.integration = %s", checkStatus(r, "auth.qa.integration"))
	}
	if !h.fp.allClosed() {
		t.Fatal("a session stayed open")
	}
}

func TestDoctorAuthNamedLoginInAnotherOrgIsAnError(t *testing.T) {
	h := newSessionHarness(t, loginsConfig, nil)
	h.fp.auth = func(providers.Target) error { return nil }
	h.fp.describe = func(tg providers.Target) (providers.TargetInfo, error) {
		id := tg.ID
		if tg.Login == "integration" {
			id = "00D000000000009AAA"
		}
		return providers.TargetInfo{ID: id, Kind: providers.KindSandbox, Facts: map[string]any{}}, nil
	}
	if code := h.exec("doctor", "--auth", "--target", "qa"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	r := h.result(t, "doctor")
	if checkStatus(r, "auth.qa") != run.StatusPass || checkStatus(r, "auth.qa.integration") != run.StatusError {
		t.Fatalf("checks = %+v", r.Checks)
	}
}
