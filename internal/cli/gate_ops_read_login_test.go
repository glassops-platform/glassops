package cli

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// newOpsReadLoginEnv is a readEnv, whose read-only login site-build cannot Describe the target,
// with an ordinary operation that runs as it.
func newOpsReadLoginEnv(t *testing.T) *readEnv {
	t.Helper()
	e := newReadEnv(t, readSigstorePermit, "")
	e.write(t, "glassops.yaml", strings.Replace(readConfig(readSigstorePermit, ""), "policy:\n", `  site-pages:
    target: prod
    login: site-build
    schedule_ok: true
    run: [node, web/pages.mjs]
policy:
`, 1))
	return e
}

// opsReadLoginDenied checks that gate wrote a PERMIT that denies, with want failed.
func opsReadLoginDenied(t *testing.T, e *readEnv, code int, want string) permit.Permit {
	t.Helper()
	if code != exitcode.Error && code != exitcode.Fail {
		t.Fatalf("exit %d, want a deny. output:\n%s", code, e.out)
	}
	p := readPermit(t, e.harness)
	if c, ok := findCheck(p.Checks, want); p.Allow || !ok || c.Outcome != policy.Fail {
		t.Fatalf("allow %v, %s = %+v", p.Allow, want, c)
	}
	return p
}

// A read-only login that cannot read the target's own record passes gate --ops through its
// inspector, as it passes op.
func TestGateOpsGuardsAReadLoginThroughTheInspector(t *testing.T) {
	e := newOpsReadLoginEnv(t)
	if code := e.gate("--ops", "site-pages"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, e.out)
	}
	if !slices.Equal(e.logins, []string{"inspector", "site-build"}) || !e.fp.allClosed() {
		t.Fatalf("logins %v, sessions closed %v", e.logins, e.fp.allClosed())
	}
	p := readPermit(t, e.harness)
	if !p.Allow || p.KindOf() != permit.KindOperations || p.Login != "site-build" || p.Target.Kind != string(providers.KindProduction) {
		t.Fatalf("PERMIT allow %v kind %s login %q target %+v", p.Allow, p.KindOf(), p.Login, p.Target)
	}
	if c, ok := findCheck(p.Checks, "guard"); !ok || c.Outcome != policy.Pass ||
		!strings.HasPrefix(c.Detail, "login site-build: ") || !strings.Contains(c.Detail, "the kind from inspector login inspector") {
		t.Fatalf("guard = %+v", c)
	}
	if c, ok := findCheck(p.Checks, "guard.inspector"); !ok || c.Outcome != policy.Pass {
		t.Fatalf("guard.inspector = %+v", c)
	}
	// An operations PERMIT never claims the proof or the reserve of a read PERMIT.
	if p.ReadOnly != nil || p.Reserve != nil || e.reads != 0 {
		t.Fatalf("read_only %+v, reserve %+v, proof reads %d", p.ReadOnly, p.Reserve, e.reads)
	}

	ar := fakeSessionArgv(t, 0)
	if code := e.op("site-pages"); code != exitcode.OK || ar.calls != 1 {
		t.Fatalf("op exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
	}
	if r := e.result(t, "op.site-pages"); checkStatus(r, "guard") != run.StatusPass {
		t.Fatalf("checks %+v", r.Checks)
	}
}

// Attack: the read login's secret is for another org than its inspector's.
func TestGateOpsDeniesAReadLoginOnAnotherOrg(t *testing.T) {
	e := newOpsReadLoginEnv(t)
	e.readOrgID = "00D000000000009AAA"
	p := opsReadLoginDenied(t, e, e.gate("--ops", "site-pages"), "guard")
	if c, _ := findCheck(p.Checks, "guard"); !strings.Contains(c.Detail, "not on the org its inspector is on") {
		t.Fatalf("guard = %+v", c)
	}
	if !e.fp.allClosed() {
		t.Fatal("a session was left open")
	}
}

// When the inspector does not pass the guard, gate denies and the read login never logs in.
func TestGateOpsReadLoginNeedsTheInspectorToPassTheGuard(t *testing.T) {
	e := newOpsReadLoginEnv(t)
	e.fp.describe = func(providers.Target) (providers.TargetInfo, error) {
		return providers.TargetInfo{}, errors.New("salesforce: could not query the organization: connection refused")
	}
	p := opsReadLoginDenied(t, e, e.gate("--ops", "site-pages"), "guard.inspector")
	if c, _ := findCheck(p.Checks, "guard"); c.Outcome != policy.Fail {
		t.Fatalf("guard = %+v", c)
	}
	if slices.Contains(e.logins, "site-build") {
		t.Fatalf("the read login logged in: %v", e.logins)
	}
}

// --no-connect logs in as neither, and records the guard as skipped.
func TestGateOpsReadLoginNoConnect(t *testing.T) {
	e := newOpsReadLoginEnv(t)
	if code := e.gate("--ops", "site-pages", "--no-connect"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, e.out)
	}
	p := readPermit(t, e.harness)
	if c, ok := findCheck(p.Checks, "guard"); !ok || c.Outcome != policy.Skipped {
		t.Fatalf("guard = %+v", c)
	}
	if _, ok := findCheck(p.Checks, "guard.inspector"); ok || len(e.logins) != 0 {
		t.Fatalf("guard.inspector recorded %v, logins %v", ok, e.logins)
	}
}
