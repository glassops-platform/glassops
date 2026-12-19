package permit

import (
	"errors"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
)

func signedPolicy(t *testing.T, s Signer) Permit {
	t.Helper()
	p := syntheticPermit()
	p.Kind, p.Validation = KindPolicy, nil
	if err := Sign(&p, s); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestVerifyPolicyAcceptsAPolicyPermit(t *testing.T) {
	s := NewHMAC(testKey(1))
	p := signedPolicy(t, s)
	if err := VerifyPolicy(p, s, syntheticExpect()); err != nil {
		t.Fatal(err)
	}
	if p.KindOf() != KindPolicy {
		t.Fatalf("kind %q", p.KindOf())
	}
}

func TestVerifyPolicyChecksTheSameBindingsAsADeploy(t *testing.T) {
	s := NewHMAC(testKey(1))
	cases := map[string]func(*Expect){
		"commit":     func(e *Expect) { e.Commit = "other" },
		"plan":       func(e *Expect) { e.PlanSHA256 = "other" },
		"config":     func(e *Expect) { e.ConfigSHA256 = "other" },
		"change set": func(e *Expect) { e.ChangeSetSHA256 = "other" },
		"target":     func(e *Expect) { e.TargetName = "qa" },
	}
	for name, mutate := range cases {
		want := syntheticExpect()
		mutate(&want)
		if err := VerifyPolicy(signedPolicy(t, s), s, want); !errors.Is(err, ErrMismatch) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A tampered PERMIT, a denied one and an old one fail as for a deploy.
	p := signedPolicy(t, s)
	p.Commit = "other"
	if err := VerifyPolicy(p, s, syntheticExpect()); !errors.Is(err, ErrSignature) {
		t.Errorf("tampered: %v", err)
	}
	p = signedPolicy(t, s)
	p.Allow = false
	if err := Sign(&p, s); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPolicy(p, s, syntheticExpect()); !errors.Is(err, ErrDenied) {
		t.Errorf("denied: %v", err)
	}
	want := syntheticExpect()
	want.Now = testNow.Add(2 * 60 * 60 * 1e9)
	if err := VerifyPolicy(signedPolicy(t, s), s, want); !errors.Is(err, ErrExpired) {
		t.Errorf("expired: %v", err)
	}
}

// Each consumer refuses the kind it was not made for, by name, before the signature.
func TestPolicyKindIsRefusedEverywhereElse(t *testing.T) {
	s := NewHMAC(testKey(1))
	p := signedPolicy(t, s)
	for name, err := range map[string]error{
		"deploy verify":     Verify(p, s, syntheticExpect()),
		"RefuseNonDeploy":   RefuseNonDeploy(p),
		"operations verify": VerifyOperations(p, s, ExpectOps{}),
		"read verify":       VerifyRead(p, s, ExpectRead{}),
	} {
		if !errors.Is(err, ErrKind) || !strings.Contains(err.Error(), "policy PERMIT") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// And a policy verify refuses every other kind.
	for _, kind := range []string{"", KindDeploy, KindOperations, KindRead} {
		q := syntheticPermit()
		q.Kind = kind
		if err := Sign(&q, s); err != nil {
			t.Fatal(err)
		}
		if err := VerifyPolicy(q, s, syntheticExpect()); !errors.Is(err, ErrKind) {
			t.Errorf("kind %q: %v", kind, err)
		}
	}
}

func TestPolicyPermitIsSignedWithTheDeploySettings(t *testing.T) {
	cfg := &config.Config{}
	cfg.Policy.Operations.Signing = config.SigningSigstore
	cfg.Policy.Reads.Identity = "reads"
	if got := ForKind(cfg, KindPolicy); got != cfg {
		t.Fatal("ForKind changed the config for a policy PERMIT")
	}
	if got := ForKind(cfg, KindDeploy); got != cfg {
		t.Fatal("ForKind changed the config for a deploy PERMIT")
	}
}

// A PERMIT with no test level has the bytes it always had, and a level adds one top level key.
func TestTestLevelIsInTheCanonicalBytesOnlyWhenSet(t *testing.T) {
	p := syntheticPermit()
	canon, err := Canonical(p)
	if err != nil {
		t.Fatal(err)
	}
	// The validation block has its own test_level. The top level has none.
	if strings.Contains(strings.Replace(string(canon), `"test_level":"RunLocalTests"`, "", 1), "test_level") {
		t.Fatalf("a PERMIT without a test level has a test_level key: %s", canon)
	}
	p.TestLevel = "RunRelevantTests"
	with, err := Canonical(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(with), `"test_level":"RunRelevantTests"`) || string(with) == string(canon) {
		t.Fatalf("canonical bytes do not carry the level: %s", with)
	}
	// Changing the level after signing breaks the signature.
	s := NewHMAC(testKey(1))
	p = signed(t, s)
	p.TestLevel = "NoTestRun"
	if err := Verify(p, s, syntheticExpect()); !errors.Is(err, ErrSignature) {
		t.Fatalf("a changed level verified: %v", err)
	}
}
