package cli

import (
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// keepaliveIdentity is a scheduled operations workflow in the consumer repository, which is
// not the deploy workflow sigstoreConfig names.
const keepaliveIdentity = "https://github.com/acme/app/.github/workflows/keepalive.yml@refs/heads/main"

// opsSigstorePolicy signs deploys with sigstore as sigstoreIdentity. With opsIdentity set,
// operations carry that identity instead.
func opsSigstorePolicy(opsIdentity string) string {
	s := "policy:\n  permit:\n    signing: sigstore\n    identity: " + sigstoreIdentity + "\n    issuer: " + permit.GitHubIssuer + "\n"
	if opsIdentity != "" {
		s += "  operations:\n    identity: " + opsIdentity + "\n"
	}
	return s
}

// An operations PERMIT signed in its own workflow carries policy.operations.identity, and
// gate --ops accepts it.
func TestGateOpsSigstoreOwnIdentity(t *testing.T) {
	fakeCosignOnPath(t)
	t.Setenv("FAKE_COSIGN_IDENTITY", keepaliveIdentity)
	h, _ := opsHarness(t, opsSigstorePolicy(keepaliveIdentity))
	delete(h.env, permit.KeyEnv)
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if p.Signature.Alg != permit.SigstoreAlgorithm || p.KindOf() != permit.KindOperations {
		t.Fatalf("PERMIT: alg %q kind %q", p.Signature.Alg, p.KindOf())
	}
}

// Signing from a workflow that is not the configured identity stops at gate, with no PERMIT,
// and names the identity. Before the self check this failed only at the first op step.
func TestGateOpsSigstoreWrongWorkflowStopsAtGate(t *testing.T) {
	cases := []struct{ name, opsIdentity, signsAs, want string }{
		// Operations share the deploy identity, and the scheduled workflow signs.
		{"shared identity, signed in keepalive", "", keepaliveIdentity, sigstoreIdentity},
		// Operations have their own identity, and the deploy workflow signs.
		{"own identity, signed in deploy", keepaliveIdentity, sigstoreIdentity, keepaliveIdentity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCosignOnPath(t)
			t.Setenv("FAKE_COSIGN_IDENTITY", tc.signsAs)
			h, _ := opsHarness(t, opsSigstorePolicy(tc.opsIdentity))
			delete(h.env, permit.KeyEnv)
			if code := h.ops("heartbeat"); code == exitcode.OK {
				t.Fatalf("gate --ops passed, output:\n%s", h.out)
			}
			noPermitFile(t, h)
			out := h.out.String()
			if !strings.Contains(out, "would never verify") || !strings.Contains(out, tc.want) {
				t.Fatalf("output does not name the mismatch and %s:\n%s", tc.want, out)
			}
		})
	}
}

// A deploy gate in the wrong workflow stops the same way.
func TestGateSigstoreWrongWorkflowStopsAtGate(t *testing.T) {
	fakeCosignOnPath(t)
	t.Setenv("FAKE_COSIGN_IDENTITY", keepaliveIdentity)
	old := gateRules
	t.Cleanup(func() { gateRules = old })
	gateRules = func() []policy.Rule { return []policy.Rule{fixedRule("plan_not_empty", policy.Pass)} }
	h, _ := gateHarness(t, sigstoreConfig)
	delete(h.env, permit.KeyEnv)
	if code := h.gate("--target", "prod"); code == exitcode.OK {
		t.Fatalf("gate passed, output:\n%s", h.out)
	}
	noPermitFile(t, h)
	if !strings.Contains(h.out.String(), sigstoreIdentity) {
		t.Fatalf("output does not name the configured identity:\n%s", h.out)
	}
}

// doctor checks the operations identity when only operations use sigstore, and both when both do.
func TestDoctorSigstoreOperationsIdentity(t *testing.T) {
	gh := map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": "push", permit.RepositoryEnv: sigstoreRepo,
		permit.OIDCRequestURLEnv: "https://example.invalid/token", permit.OIDCRequestTokenEnv: "syntheticRequestToken"}
	opsOnly := "policy:\n  operations:\n    signing: sigstore\n    identity: " + keepaliveIdentity + "\n    issuer: " + permit.GitHubIssuer + "\n"
	cases := []struct {
		name     string
		extra    string
		want     map[string]run.Status
		contains map[string]string
	}{
		{"operations only", opsOnly,
			map[string]run.Status{"tool.cosign": run.StatusPass, "operations.identity": run.StatusPass, "permit.identity": "", "permit.repository": run.StatusPass},
			map[string]string{"operations.identity": keepaliveIdentity}},
		{"both, own identities", opsSigstorePolicy(keepaliveIdentity),
			map[string]run.Status{"permit.identity": run.StatusPass, "operations.identity": run.StatusPass},
			map[string]string{"permit.identity": sigstoreIdentity, "operations.identity": keepaliveIdentity}},
		{"odd operations identity", "policy:\n  operations:\n    signing: sigstore\n    identity: keepalive\n    issuer: " + permit.GitHubIssuer + "\n",
			map[string]run.Status{"operations.identity": run.StatusPass},
			map[string]string{"operations.identity": "warning: identity is not shaped"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := gateHarness(t, opsConfig(tc.extra))
			h.env = gh
			h.tools["cosign version"] = "GitVersion:    v2.4.1\n"
			h.exec("doctor")
			r := h.result(t, "doctor")
			for name, want := range tc.want {
				if got := checkStatus(r, name); got != want {
					t.Errorf("%s: %q, want %q (%s)", name, got, want, detailOf(r, name))
				}
			}
			for name, sub := range tc.contains {
				if d := detailOf(r, name); !strings.Contains(d, sub) {
					t.Errorf("%s detail %q, want %q", name, d, sub)
				}
			}
		})
	}
}
