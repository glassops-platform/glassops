package permit

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckRun(t *testing.T) {
	a := &Run{CI: "github", Repository: "acme/app", ID: "100"}
	same := &Run{CI: "github", Repository: "acme/app", ID: "100"}
	other := &Run{CI: "github", Repository: "acme/app", ID: "101"}
	otherRepo := &Run{CI: "github", Repository: "acme/fork", ID: "100"}
	for _, tc := range []struct {
		name      string
		got, want *Run
		ok        bool
		msg       string
	}{
		{"neither", nil, nil, true, ""},
		{"same run", a, same, true, ""},
		{"another run", a, other, false, "made in github run 100 of acme/app, and this step runs in github run 101 of acme/app"},
		{"another repository", a, otherRepo, false, "runs in github run 100 of acme/fork"},
		{"bound, used outside a run", a, nil, false, "runs outside a GitHub Actions run"},
		{"unbound, used in a run", nil, a, false, "bound to no run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckRun(tc.got, tc.want)
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), tc.msg) {
				t.Fatalf("err = %v, want %q", err, tc.msg)
			}
		})
	}
}

func TestVerifyOperationsRun(t *testing.T) {
	here := &Run{CI: "github", Repository: "acme/app", ID: "100"}
	bound := opsPermit(t, func(p *Permit) { p.Run = &Run{CI: "github", Repository: "acme/app", ID: "100"} })
	unbound := opsPermit(t, nil)

	want := opsWant()
	want.Run = here
	if err := VerifyOperations(bound, opsSigner(), want); err != nil {
		t.Fatalf("same run: %v", err)
	}
	if err := VerifyOperations(unbound, opsSigner(), want); !errors.Is(err, ErrMismatch) {
		t.Fatalf("unbound PERMIT in a run: %v", err)
	}
	want.Run = &Run{CI: "github", Repository: "acme/app", ID: "101"}
	if err := VerifyOperations(bound, opsSigner(), want); !errors.Is(err, ErrMismatch) {
		t.Fatalf("another run: %v", err)
	}
	// AnyRun skips the check, for permit verify outside a run.
	want.Run, want.AnyRun = nil, true
	if err := VerifyOperations(bound, opsSigner(), want); err != nil {
		t.Fatalf("AnyRun: %v", err)
	}
	// The run is signed: changing it breaks the signature.
	tampered := bound
	tampered.Run = &Run{CI: "github", Repository: "acme/app", ID: "101"}
	want = opsWant()
	want.Run = tampered.Run
	if err := VerifyOperations(tampered, opsSigner(), want); !errors.Is(err, ErrSignature) {
		t.Fatalf("tampered run: %v", err)
	}
}

func TestVerifyOperationsRefusesListedPermits(t *testing.T) {
	p := opsPermit(t, func(p *Permit) {
		p.OpsPermits = []OpsPermitRef{{ID: "x", Operations: []string{"heartbeat"}, SHA256: "aa"}}
	})
	if err := VerifyOperations(p, opsSigner(), opsWant()); !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "lists no other permits") {
		t.Fatalf("err = %v", err)
	}
}

func TestDigest(t *testing.T) {
	p := opsPermit(t, nil)
	d1, err := Digest(p)
	if err != nil || len(d1) != 64 {
		t.Fatalf("digest %q, %v", d1, err)
	}
	// The signature value is not part of it, everything signed is.
	q := p
	q.Signature.Value = "other"
	if d2, _ := Digest(q); d2 != d1 {
		t.Fatal("the signature value changed the digest")
	}
	q.Operations = []string{"refresh"}
	if d3, _ := Digest(q); d3 == d1 {
		t.Fatal("a changed operation kept the digest")
	}
}

func TestRunAndOpsPermitsRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "permit.json")
	p := opsPermit(t, func(p *Permit) { p.Run = &Run{CI: "github", Repository: "acme/app", ID: "100"} })
	if err := Write(path, p); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Run == nil || *got.Run != *p.Run {
		t.Fatalf("run %+v", got.Run)
	}
	d := Permit{Schema: Schema, ID: "d", Allow: true, IssuedAt: opsNow, ExpiresAt: opsNow,
		OpsPermits: []OpsPermitRef{{ID: "abc", Operations: []string{"heartbeat"}, SHA256: strings.Repeat("a", 64)}}}
	if err := Write(path, d); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(path); err != nil || len(got.OpsPermits) != 1 || got.OpsPermits[0].ID != "abc" {
		t.Fatalf("ops_permits %+v, %v", got.OpsPermits, err)
	}
}
