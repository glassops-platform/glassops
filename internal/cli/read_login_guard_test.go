package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// The read login in newReadEnv cannot query the org record, as a least-privilege Salesforce
// user without View Setup cannot. These tests check that gate --read, op and doctor never ask
// it to, and that its Id and the inspector's kind still guard it.

func TestReadGateGuardsTheReadLoginThroughTheInspector(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	p := e.mustGate(t)
	g, _ := findCheck(p.Checks, "guard")
	if g.Outcome != policy.Pass || !strings.Contains(g.Detail, "the Id from read login site-build, the kind from inspector login inspector") {
		t.Fatalf("guard %+v", g)
	}
	if p.Target.ID == "" || p.Target.Kind != string(providers.KindProduction) || p.Target.KindSource != "" {
		t.Fatalf("target %+v", p.Target)
	}
	if len(e.identified) != 1 || e.identified[0] != "site-build" {
		t.Fatalf("LoginIdentity calls %v, want only site-build", e.identified)
	}
	// The read login's own username, not the inspector's.
	if u, _ := readFacts(t, e.harness).String("salesforce.username"); u != "s***@example.com" {
		t.Fatalf("salesforce.username %q", u)
	}
}

// Attack: the read login's secret is for another org. The guard refuses it, and nothing is
// read about it.
func TestReadGateDeniesAReadLoginOnAnotherOrg(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.readOrgID = "00D000000000009AAA"
	if code := e.gateRead(); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, e.out)
	}
	p := readPermit(t, e.harness)
	g, _ := findCheck(p.Checks, "guard")
	if p.Allow || g.Outcome != policy.Fail || !strings.Contains(g.Detail, "the read login is not on the org its inspector is on") {
		t.Fatalf("allow %v, guard %+v", p.Allow, g)
	}
	if i, _ := findCheck(p.Checks, "guard.inspector"); i.Outcome != policy.Pass {
		t.Fatalf("guard.inspector %+v", i)
	}
	if e.reads != 0 {
		t.Fatalf("the read login was inspected %d times", e.reads)
	}
}

// When the inspector fails the guard, the read login's kind is unknown, so it is not guarded
// and does not even log in.
func TestReadGateNeedsTheInspectorToPassTheGuard(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	describe := e.fp.describe
	e.fp.describe = func(tg providers.Target) (providers.TargetInfo, error) {
		if tg.Login == "inspector" {
			return providers.TargetInfo{ID: "00D000000000009AAA", Kind: providers.KindProduction}, nil
		}
		return describe(tg)
	}
	if code := e.gateRead(); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, e.out)
	}
	p := readPermit(t, e.harness)
	g, _ := findCheck(p.Checks, "guard")
	i, _ := findCheck(p.Checks, "guard.inspector")
	if p.Allow || g.Outcome != policy.Fail || i.Outcome != policy.Fail {
		t.Fatalf("allow %v, guard %+v, guard.inspector %+v", p.Allow, g, i)
	}
	if len(e.identified) != 0 || e.reads != 0 {
		t.Fatalf("identified %v, reads %d", e.identified, e.reads)
	}
	for _, l := range e.logins {
		if l == "site-build" {
			t.Fatalf("the read login logged in: %v", e.logins)
		}
	}
}

func TestReadOpGuardsTheReadLoginThroughTheInspector(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.mustGate(t)
	code, ar := e.opRun(t, "site-export")
	if code != exitcode.OK || ar.calls != 1 {
		t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
	}
	r := e.result(t, "op.site-export")
	if checkStatus(r, "guard.inspector") != run.StatusPass || checkStatus(r, "guard") != run.StatusPass ||
		!strings.Contains(detailOf(r, "guard"), "the Id from the login and the kind from inspector login inspector") {
		t.Fatalf("checks %+v", r.Checks)
	}
	if len(e.identified) != 2 || e.identified[1] != "site-build" {
		t.Fatalf("LoginIdentity calls %v", e.identified)
	}
}

// Attack: after gate, the read login's secret is swapped for one on another org. op stops
// before the command runs.
func TestReadOpStopsAReadLoginOnAnotherOrg(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.mustGate(t)
	e.readOrgID = "00D000000000009AAA"
	code, ar := e.opRun(t, "site-export")
	if code != exitcode.Error || ar.calls != 0 {
		t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
	}
	r := e.result(t, "op.site-export")
	if checkStatus(r, "guard") != run.StatusError || !strings.Contains(detailOf(r, "guard"), "not on the org its inspector is on") {
		t.Fatalf("checks %+v", r.Checks)
	}
}

// The op step's inspector fails the guard: the read login never logs in.
func TestReadOpNeedsTheInspectorToPassTheGuard(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.mustGate(t)
	e.fp.describe = func(tg providers.Target) (providers.TargetInfo, error) {
		return providers.TargetInfo{}, errors.New("salesforce: could not query the organization: connection refused")
	}
	before := len(e.logins)
	code, ar := e.opRun(t, "site-export")
	if code != exitcode.Error || ar.calls != 0 {
		t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
	}
	if r := e.result(t, "op.site-export"); checkStatus(r, "guard.inspector") != run.StatusError {
		t.Fatalf("checks %+v", r.Checks)
	}
	for _, l := range e.logins[before:] {
		if l == "site-build" {
			t.Fatalf("the read login logged in: %v", e.logins[before:])
		}
	}
}

// doctor checks a read-only login through its inspector too.
func TestDoctorGuardsAReadLoginThroughTheInspector(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.exec("doctor", "--auth", "--target", "prod")
	r := e.result(t, "doctor")
	for _, check := range []string{"auth.prod.inspector", "auth.prod.site-build"} {
		if got := checkStatus(r, check); got != run.StatusPass {
			t.Errorf("%s: %q (%s)", check, got, detailOf(r, check))
		}
	}
	e.readOrgID = "00D000000000009AAA"
	e.exec("doctor", "--auth", "--target", "prod")
	r = e.result(t, "doctor")
	if got := checkStatus(r, "auth.prod.site-build"); got != run.StatusError || !strings.Contains(detailOf(r, "auth.prod.site-build"), "not on the org its inspector is on") {
		t.Fatalf("auth.prod.site-build: %q (%s)", got, detailOf(r, "auth.prod.site-build"))
	}
}

// The read login's Id is compared on its first 15 characters, as the guard compares every Id, so
// the 15 character form of the target's Id passes.
func TestReadGateMatchesA15CharacterReadLoginID(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.readOrgID = "00D000000000001"
	p := e.mustGate(t)
	if g, _ := findCheck(p.Checks, "guard"); g.Outcome != policy.Pass {
		t.Fatalf("guard %+v", g)
	}
}
