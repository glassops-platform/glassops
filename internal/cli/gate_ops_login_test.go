package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

// gate --ops logs in as the operations' own login, the one op runs them as, and the PERMIT
// records it.
func TestGateOpsLogsInAsTheOperationsLogin(t *testing.T) {
	h, fp, _ := opsRunHarness(t)
	var seen []providers.Target
	fp.auth = func(tg providers.Target) error { seen = append(seen, tg); return nil }
	if code := h.ops("site"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(seen) != 1 || seen[0].Login != "site-build" || seen[0].Auth.URL != "$SF_SITE_AUTH_URL" || seen[0].Name != "prod" {
		t.Fatalf("Authenticate got %+v", seen)
	}
	p := readPermit(t, h)
	if !p.Allow || p.Login != "site-build" {
		t.Fatalf("PERMIT allow %v login %q", p.Allow, p.Login)
	}
	if c, ok := findCheck(p.Checks, "guard"); !ok || c.Outcome != policy.Pass || !strings.HasPrefix(c.Detail, "login site-build: ") {
		t.Fatalf("guard = %+v", c)
	}
	if l, _ := readFacts(t, h).String("ops.login"); l != "site-build" {
		t.Fatalf("ops.login fact = %q", l)
	}
	if r := h.result(t, "gate"); r.Facts["ops.login"] != "site-build" {
		t.Fatalf("result facts %v", r.Facts)
	}
}

// The case B-022 came from: the target's default login cannot log in, for example because
// that user is frozen, and the operation's own login can. gate allows, and op runs.
func TestGateOpsDoesNotNeedTheDefaultLogin(t *testing.T) {
	h, fp, _ := opsRunHarness(t)
	fp.auth = func(tg providers.Target) error {
		if tg.Login == "" {
			return errors.New("the default user is frozen")
		}
		return nil
	}
	if code := h.ops("site"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	if p := readPermit(t, h); !p.Allow {
		t.Fatalf("PERMIT denies: %+v", p.Checks)
	}
	t.Setenv(permit.KeyEnv, syntheticKey)
	sr := fakeSessionShell(t, 0)
	if code := h.runPipeline("site"); code != exitcode.OK {
		t.Fatalf("op exit %d, output:\n%s", code, h.out)
	}
	if len(sr.commands) != 1 || sr.commands[0] != "node scripts/site.js" {
		t.Fatalf("commands run: %v", sr.commands)
	}
}

// The other way round: when only the default login works, an operation that runs as a named
// login is denied at gate, rather than allowed and then refused at op.
func TestGateOpsDeniesWhenTheOperationsLoginFails(t *testing.T) {
	h, fp, _ := opsRunHarness(t)
	fp.auth = func(tg providers.Target) error {
		if tg.Login != "" {
			return errors.New("the site build user is frozen")
		}
		return nil
	}
	if code := h.ops("site"); code == exitcode.OK {
		t.Fatalf("exit 0 when the operation's login cannot log in. output:\n%s", h.out)
	}
	p := readPermit(t, h)
	if p.Allow || p.Login != "site-build" {
		t.Fatalf("PERMIT allow %v login %q", p.Allow, p.Login)
	}
	if c, ok := findCheck(p.Checks, "guard"); !ok || c.Outcome != policy.Fail || !strings.HasPrefix(c.Detail, "login site-build: ") {
		t.Fatalf("guard = %+v", c)
	}
}

// An operation with no login uses the target's default login, and the PERMIT has no login, as
// before.
func TestGateOpsDefaultLoginRecordsNoLogin(t *testing.T) {
	h, fp, _ := opsRunHarness(t)
	var seen []providers.Target
	fp.auth = func(tg providers.Target) error { seen = append(seen, tg); return nil }
	if code := h.ops("heartbeat,refresh"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(seen) != 1 || seen[0].Login != "" || seen[0].Auth.URL != "$SF_PROD_AUTH_URL" {
		t.Fatalf("Authenticate got %+v", seen)
	}
	p := readPermit(t, h)
	if p.Login != "" {
		t.Fatalf("PERMIT login %q", p.Login)
	}
	if c, _ := findCheck(p.Checks, "guard"); strings.HasPrefix(c.Detail, "login ") {
		t.Fatalf("guard detail names a login: %q", c.Detail)
	}
	if _, ok := readFacts(t, h).String("ops.login"); ok {
		t.Fatal("ops.login fact is set for the default login")
	}
	if _, ok := h.result(t, "gate").Facts["ops.login"]; ok {
		t.Fatal("ops.login result fact is set for the default login")
	}
}

// One PERMIT is for one login. Operations with different logins stop gate with exit 2 before
// any login, and no PERMIT is written.
func TestGateOpsRefusedForOperationsWithDifferentLogins(t *testing.T) {
	h, fp, logins := opsRunHarness(t)
	if code := h.ops("heartbeat,site"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	noPermitFile(t, h)
	if *logins != 0 || len(fp.sessions) != 0 {
		t.Fatalf("logins %d, sessions %d", *logins, len(fp.sessions))
	}
	if !strings.Contains(h.out.String(), "run as different logins (site-build, the default login)") {
		t.Fatalf("output:\n%s", h.out)
	}
}
