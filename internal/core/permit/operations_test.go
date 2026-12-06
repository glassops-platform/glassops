package permit

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/policy"
)

var opsNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func opsSigner() Signer {
	return NewHMAC([]byte("0123456789abcdef0123456789abcdef"))
}

// opsPermit is a signed, allowing operations PERMIT for heartbeat on prod.
func opsPermit(t *testing.T, edit func(*Permit)) Permit {
	t.Helper()
	p := Permit{
		Schema:             Schema,
		ID:                 "abc",
		Kind:               KindOperations,
		Allow:              true,
		IssuedAt:           opsNow,
		ExpiresAt:          opsNow.Add(15 * time.Minute),
		Target:             Target{Name: "prod", Tier: "prod", ID: "00D000000000001AAA", Kind: "production"},
		Commit:             "c0ffee",
		ConfigSHA256:       "cfg",
		ExecCommandsSHA256: ExecCommandDigests([]string{"node heartbeat.js"}),
		Operations:         []string{"heartbeat"},
		Checks:             []policy.Result{},
	}
	if edit != nil {
		edit(&p)
	}
	if err := Sign(&p, opsSigner()); err != nil {
		t.Fatal(err)
	}
	return p
}

func opsWant() ExpectOps {
	return ExpectOps{
		TargetName: "prod", TargetID: "00D000000000001AAA", Commit: "c0ffee", ConfigSHA256: "cfg",
		Operation: "heartbeat", ExecCommandSHA256: ExecCommandDigest("node heartbeat.js"),
		Now: opsNow.Add(time.Minute), MaxTTL: 15 * time.Minute,
	}
}

func TestVerifyOperationsAccepts(t *testing.T) {
	if err := VerifyOperations(opsPermit(t, nil), opsSigner(), opsWant()); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyOperationsRefusals(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Permit)
		want func(*ExpectOps)
		is   error
	}{
		{"expired", nil, func(w *ExpectOps) { w.Now = opsNow.Add(16 * time.Minute) }, ErrExpired},
		{"lifetime above policy.operations.ttl", func(p *Permit) { p.ExpiresAt = opsNow.Add(time.Hour) }, nil, ErrLifetime},
		{"another target", nil, func(w *ExpectOps) { w.TargetName = "qa" }, ErrMismatch},
		{"another commit", nil, func(w *ExpectOps) { w.Commit = "beef" }, ErrMismatch},
		{"another config", nil, func(w *ExpectOps) { w.ConfigSHA256 = "other" }, ErrMismatch},
		{"another operation", nil, func(w *ExpectOps) { w.Operation = "refresh-cache" }, ErrMismatch},
		{"edited run text", nil, func(w *ExpectOps) { w.ExecCommandSHA256 = ExecCommandDigest("node evil.js") }, ErrMismatch},
		{"no command named", nil, func(w *ExpectOps) { w.ExecCommandSHA256 = "" }, ErrMismatch},
		{"denied", func(p *Permit) { p.Allow = false }, nil, ErrDenied},
		{"carries a plan hash", func(p *Permit) { p.PlanSHA256 = "plan" }, nil, ErrMismatch},
		{"carries a change set hash", func(p *Permit) { p.ChangeSetSHA256 = "cs" }, nil, ErrMismatch},
		{"a deploy permit", func(p *Permit) { p.Kind = "" }, nil, ErrKind},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := opsWant()
			if tc.want != nil {
				tc.want(&w)
			}
			err := VerifyOperations(opsPermit(t, tc.edit), opsSigner(), w)
			if !errors.Is(err, tc.is) {
				t.Fatalf("err = %v, want %v", err, tc.is)
			}
		})
	}
}

// A deny operations PERMIT says it denies the operation it names, not a deploy.
func TestVerifyOperationsDeniedNamesTheOperation(t *testing.T) {
	err := VerifyOperations(opsPermit(t, func(p *Permit) { p.Allow = false }), opsSigner(), opsWant())
	if !errors.Is(err, ErrDenied) || !strings.Contains(err.Error(), "denies operation heartbeat") || strings.Contains(err.Error(), "deploy") {
		t.Fatalf("err = %v", err)
	}
}

// A signature made over another key, or edited after signing, is refused.
func TestVerifyOperationsSignature(t *testing.T) {
	p := opsPermit(t, nil)
	p.Operations = []string{"heartbeat", "refresh-cache"}
	if err := VerifyOperations(p, opsSigner(), opsWant()); !errors.Is(err, ErrSignature) {
		t.Fatalf("edited permit: %v", err)
	}
	other := NewHMAC([]byte("fedcba9876543210fedcba9876543210"))
	if err := VerifyOperations(opsPermit(t, nil), other, opsWant()); !errors.Is(err, ErrSignature) {
		t.Fatalf("other key: %v", err)
	}
}

// Verify, the deploy check, refuses an operations PERMIT by kind, naming it, and even though
// it is correctly signed.
func TestVerifyRefusesOperationsKind(t *testing.T) {
	p := opsPermit(t, nil)
	err := Verify(p, opsSigner(), Expect{Now: opsNow})
	if !errors.Is(err, ErrKind) || !strings.Contains(err.Error(), "operations PERMIT") {
		t.Fatalf("err = %v", err)
	}
	if err := RefuseNonDeploy(p); !errors.Is(err, ErrKind) {
		t.Fatalf("RefuseNonDeploy = %v", err)
	}
	p.Kind = "surprise"
	if err := RefuseNonDeploy(p); !errors.Is(err, ErrKind) {
		t.Fatalf("unknown kind: %v", err)
	}
}

// kind and operations are omitempty. A PERMIT with no kind marshals without them and reads as a
// deploy. A kind operations PERMIT round trips.
func TestKindOmitemptyRoundTrip(t *testing.T) {
	p := Permit{Schema: Schema, ID: "x", Checks: []policy.Result{}}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"kind", "operations"} {
		if _, ok := top[k]; ok {
			t.Fatalf("an empty %s was written: %s", k, data)
		}
	}
	if p.KindOf() != KindDeploy {
		t.Fatalf("empty kind reads as %q", p.KindOf())
	}
	ops := opsPermit(t, nil)
	data, _ = json.Marshal(ops)
	var got Permit
	if err := json.Unmarshal(data, &got); err != nil || got.Kind != KindOperations || len(got.Operations) != 1 {
		t.Fatalf("operations round trip: %+v %v", got, err)
	}
}

// A deploy PERMIT written with no kind, as v1.2 did, verifies as before, and an operation
// refuses it.
func TestDeployPermitWithoutKindVerifies(t *testing.T) {
	p := Permit{
		Schema: Schema, ID: "d", Allow: true,
		IssuedAt: opsNow, ExpiresAt: opsNow.Add(time.Hour),
		Target: Target{Name: "prod", Tier: "prod", ID: "00D000000000001AAA", Kind: "production"},
		Commit: "c0ffee", PlanSHA256: "plan", ConfigSHA256: "cfg", ChangeSetSHA256: "cs",
		Checks: []policy.Result{},
	}
	if err := Sign(&p, opsSigner()); err != nil {
		t.Fatal(err)
	}
	err := Verify(p, opsSigner(), Expect{
		TargetName: "prod", TargetID: "00D000000000001AAA", Commit: "c0ffee", PlanSHA256: "plan",
		ConfigSHA256: "cfg", ChangeSetSHA256: "cs", Now: opsNow.Add(time.Minute), MaxTTL: 2 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyOperations(p, opsSigner(), opsWant()); !errors.Is(err, ErrKind) {
		t.Fatalf("a deploy PERMIT given to an operation: %v", err)
	}
}

func TestForKind(t *testing.T) {
	cfg := &config.Config{}
	cfg.Policy.Permit.Signing = config.SigningHMAC
	cfg.Policy.Operations.Signing = config.SigningSigstore
	if Method(ForKind(cfg, KindDeploy)) != config.SigningHMAC {
		t.Fatal("a deploy PERMIT must keep the normal signing")
	}
	if Method(ForKind(cfg, KindOperations)) != config.SigningSigstore {
		t.Fatal("an operations PERMIT must use policy.operations.signing")
	}
	if cfg.Policy.Permit.Signing != config.SigningHMAC {
		t.Fatal("ForKind changed the config it was given")
	}
	cfg.Policy.Operations.Signing = ""
	// An operations identity alone is an override, and deploys keep theirs.
	cfg.Policy.Permit.Identity = "deploy"
	cfg.Policy.Operations.Identity = "keepalive"
	if got := ForKind(cfg, KindOperations).Policy.Permit; got.Identity != "keepalive" || got.Signing != config.SigningHMAC {
		t.Fatalf("operations signing %+v", got)
	}
	if ForKind(cfg, KindDeploy).Policy.Permit.Identity != "deploy" || cfg.Policy.Permit.Identity != "deploy" {
		t.Fatal("ForKind changed the deploy identity")
	}
	cfg.Policy.Operations.Identity = ""
	if ForKind(cfg, KindOperations) != cfg {
		t.Fatal("with no policy.operations.signing the config is returned as is")
	}
}

// sigstoreLike stands in for a Sigstore verifier, which needs cosign. Only its algorithm matters.
type sigstoreLike struct{}

func (sigstoreLike) Alg() string                 { return SigstoreAlgorithm }
func (sigstoreLike) Sign([]byte) (string, error) { return "", errors.New("no") }
func (sigstoreLike) Verify([]byte, string) error { return errors.New("no") }

// An HMAC PERMIT given to a verifier that requires Sigstore is refused on the algorithm.
func TestHMACPermitRefusedWhenSigstoreRequired(t *testing.T) {
	if err := VerifyOperations(opsPermit(t, nil), sigstoreLike{}, opsWant()); !errors.Is(err, ErrSignature) {
		t.Fatalf("err = %v, want a signature refusal", err)
	}
}

// An operations PERMIT records the login its guard logged in as, and an operation runs under it
// only when the operation runs as that login. An empty login is the target's default login.
func TestVerifyOperationsLogin(t *testing.T) {
	cases := []struct {
		name, permitLogin, opLogin string
		ok                         bool
	}{
		{"default and default", "", "", true},
		{"named and the same name", "integration", "integration", true},
		{"default permit, named operation", "", "integration", false},
		{"named permit, default operation", "integration", "", false},
		{"two named logins", "integration", "site-build", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := opsPermit(t, func(p *Permit) { p.Login = tc.permitLogin })
			w := opsWant()
			w.OperationConfig = &config.Operation{Target: "prod", Run: "node heartbeat.js", Login: tc.opLogin}
			err := VerifyOperations(p, opsSigner(), w)
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "runs as") {
				t.Fatalf("err = %v, want a login mismatch", err)
			}
		})
	}
}

// The login is signed, so a PERMIT whose login was changed after gate fails the signature.
func TestOperationsLoginIsSigned(t *testing.T) {
	p := opsPermit(t, func(p *Permit) { p.Login = "integration" })
	p.Login = "admin"
	w := opsWant()
	w.OperationConfig = &config.Operation{Target: "prod", Run: "node heartbeat.js", Login: "admin"}
	if err := VerifyOperations(p, opsSigner(), w); !errors.Is(err, ErrSignature) {
		t.Fatalf("err = %v, want a signature error", err)
	}
}

// A PERMIT for the default login has no login key, so it is the same as before the field
// existed, and a reader that knows the field reads it back.
func TestOperationsLoginOmitempty(t *testing.T) {
	raw, err := json.Marshal(opsPermit(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"login"`) {
		t.Fatalf("a default login PERMIT carries a login key: %s", raw)
	}
	raw, err = json.Marshal(opsPermit(t, func(p *Permit) { p.Login = "integration" }))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"login":"integration"`) {
		t.Fatalf("the login is not written: %s", raw)
	}
}

// A deploy PERMIT never carries a login.
func TestDeployPermitWithALoginIsRefused(t *testing.T) {
	p := Permit{
		Schema: Schema, ID: "d", Allow: true,
		IssuedAt: opsNow, ExpiresAt: opsNow.Add(time.Hour),
		Target: Target{Name: "prod", Tier: "prod", ID: "00D000000000001AAA", Kind: "production"},
		Commit: "c0ffee", PlanSHA256: "plan", ConfigSHA256: "cfg", ChangeSetSHA256: "cs",
		Login: "integration", Checks: []policy.Result{},
	}
	if err := Sign(&p, opsSigner()); err != nil {
		t.Fatal(err)
	}
	err := Verify(p, opsSigner(), Expect{
		TargetName: "prod", TargetID: "00D000000000001AAA", Commit: "c0ffee", PlanSHA256: "plan",
		ConfigSHA256: "cfg", ChangeSetSHA256: "cs", Now: opsNow.Add(time.Minute), MaxTTL: 2 * time.Hour,
	})
	if !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "no login") {
		t.Fatalf("err = %v", err)
	}
}
