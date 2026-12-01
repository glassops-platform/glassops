package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// deploy refuses a PERMIT of kind operations by name, before any login, even when it is signed,
// unexpired and for this target, commit and config. This holds when the verify function is
// replaced too, because the refusal does not depend on it.
func TestDeployRefusesAnOperationsPermitBeforeLogin(t *testing.T) {
	for name, edit := range map[string]func(*permit.Permit){
		"kind only":             func(p *permit.Permit) { p.Kind = permit.KindOperations },
		"empty plan hashes too": func(p *permit.Permit) { p.Kind = permit.KindOperations; p.PlanSHA256, p.ChangeSetSHA256 = "", "" },
		"unknown kind":          func(p *permit.Permit) { p.Kind = "maintenance" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newDeployHarness(t, deployConfig, edit)
			if code := h.run(); code != exitcode.Error {
				t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
			}
			if h.authCalls != 0 || h.fp.deployCalls != 0 || len(h.fp.sessions) != 0 {
				t.Fatalf("a login or deploy ran: auth %d, deploy %d", h.authCalls, h.fp.deployCalls)
			}
			r := h.result(t, "deploy")
			if checkStatus(r, "permit") != run.StatusError || !strings.Contains(h.out.String(), "permit: the permit is of another kind") {
				t.Fatalf("checks %+v, output:\n%s", r.Checks, h.out)
			}
			if name == "kind only" && !strings.Contains(h.out.String(), "operations PERMIT") {
				t.Fatalf("the refusal does not name an operations PERMIT:\n%s", h.out)
			}
		})
	}
}

// A PERMIT written by v1.2 has no kind. It verifies and deploys as before.
func TestDeployStillAcceptsAPermitWithNoKind(t *testing.T) {
	h := newDeployHarness(t, deployConfig, nil)
	data, err := os.ReadFile(filepath.Join(h.dir, ".glassops", "permit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"kind": "`) && strings.Contains(string(data), "operations") {
		t.Fatalf("the harness PERMIT carries a kind:\n%s", data)
	}
	if code := h.run(); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if h.authCalls != 1 || h.fp.deployCalls != 1 {
		t.Fatalf("auth %d, deploy %d", h.authCalls, h.fp.deployCalls)
	}
}

// realGateHarness is the ops harness with the real signer, so the PERMIT gate writes can be read
// by deploy and permit verify.
func realGateHarness(t *testing.T) (*harness, *fakeProvider) {
	t.Helper()
	h, fp := gateHarness(t, opsConfig(""))
	if err := os.Remove(filepath.Join(h.dir, ".glassops", "plan.json")); err != nil {
		t.Fatal(err)
	}
	h.tools[opsHead] = gateSHA + "\n"
	h.tools[opsStatus] = ""
	h.tools[opsConfigLogCmd] = opsConfigCommit + "\n"
	return h, fp
}

func (h *harness) verifyPermit(target string) int {
	return Execute(h.app, []string{"permit", "verify", "--target", target, "--dir", h.dir, "--ci", "github"})
}

// An operations PERMIT signed with the real HMAC signer is refused by the real deploy by name,
// before a login. permit verify prints the kind, reads no plan and accepts it, and refuses it
// after the config changes.
func TestOperationsPermitEndToEnd(t *testing.T) {
	h, fp := realGateHarness(t)
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if p.Kind != permit.KindOperations || p.Signature.Alg != permit.Algorithm || !p.Allow {
		t.Fatalf("PERMIT %+v", p)
	}
	sessions := len(fp.sessions)

	// permit verify, with no plan file in the project.
	if code := h.verifyPermit("prod"); code != exitcode.OK {
		t.Fatalf("permit verify exit %d, output:\n%s", code, h.out)
	}
	r := h.result(t, "permit-verify")
	if r.Facts["permit.kind"] != "operations" || checkStatus(r, "permit.kind") != run.StatusPass || checkStatus(r, "permit") != run.StatusPass {
		t.Fatalf("facts %v, checks %+v", r.Facts, r.Checks)
	}
	var detail string
	for _, c := range r.Checks {
		if c.Name == "permit.kind" {
			detail = c.Detail
		}
	}
	if detail != "operations" {
		t.Fatalf("permit.kind check detail = %q", detail)
	}

	// deploy, with a plan, is refused by kind and logs in nowhere.
	writeGatePlan(t, h, providers.ChangeSet{Destructive: []string{}, Facts: map[string]any{}})
	h.out.Reset()
	code := Execute(h.app, []string{"deploy", "--target", "prod", "--dir", h.dir, "--ci", "github"})
	if code != exitcode.Error || !strings.Contains(h.out.String(), "operations PERMIT") || len(fp.sessions) != sessions {
		t.Fatalf("deploy exit %d, sessions %d (was %d), output:\n%s", code, len(fp.sessions), sessions, h.out)
	}

	// An edited command changes the config hash, so the PERMIT no longer verifies.
	cfg, _ := os.ReadFile(filepath.Join(h.dir, "glassops.yaml"))
	h.write(t, "glassops.yaml", strings.Replace(string(cfg), "node scripts/heartbeat.js", "node scripts/evil.js", 1))
	if code := h.verifyPermit("prod"); code != exitcode.Fail {
		t.Fatalf("permit verify after an edit: exit %d, want 1. output:\n%s", code, h.out)
	}
}

// permit verify prints the kind of a deploy PERMIT too.
func TestPermitVerifyPrintsDeployKind(t *testing.T) {
	h, _ := gateHarness(t, gateConfig)
	if code := h.gate("--target", "prod"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	if code := h.verifyPermit("prod"); code != exitcode.OK {
		t.Fatalf("permit verify exit %d, output:\n%s", code, h.out)
	}
	r := h.result(t, "permit-verify")
	if r.Facts["permit.kind"] != "deploy" || checkStatus(r, "permit.kind") != run.StatusPass {
		t.Fatalf("facts %v, checks %+v", r.Facts, r.Checks)
	}
}
