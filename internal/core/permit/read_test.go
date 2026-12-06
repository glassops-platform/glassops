package permit

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
)

const readData = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func readOp() config.Operation {
	return config.Operation{
		Target: "prod", Login: "site-build", Read: true,
		Argv:   []string{"node", "read.mjs", "{reads}"},
		Params: map[string]config.Param{"reads": {Data: true, MaxBytes: 1024, Format: "json"}},
	}
}

func readValues(sha string) map[string]ParamValue {
	return map[string]ParamValue{"reads": {Value: "artifacts/reads.json", SHA256: sha}}
}

func readPermitFor(t *testing.T, edit func(*Permit)) Permit {
	t.Helper()
	cmd, err := ResolveOperation(readOp(), readValues(readData))
	if err != nil {
		t.Fatal(err)
	}
	return opsPermit(t, func(p *Permit) {
		p.Kind = KindRead
		p.Operations = []string{"site-export"}
		p.ExecCommandsSHA256 = []string{cmd.Digest}
		p.OperationParams = map[string]map[string]ParamValue{"site-export": readValues(readData)}
		p.PullRequest = &PullRequest{Number: 7, HeadSHA: "abc"}
		p.ReadOnly = &ReadOnly{Login: "site-build"}
		if edit != nil {
			edit(p)
		}
	})
}

func readWant() ExpectRead {
	op := readOp()
	return ExpectRead{
		TargetName: "prod", TargetID: "00D000000000001AAA", Commit: "c0ffee", ConfigSHA256: "cfg",
		Operation: "site-export", OperationConfig: &op, PRNumber: 7,
		Now: opsNow.Add(time.Minute), MaxTTL: 15 * time.Minute,
	}
}

func TestVerifyReadAccepts(t *testing.T) {
	if err := VerifyRead(readPermitFor(t, nil), opsSigner(), readWant()); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyReadRefusals(t *testing.T) {
	notRead := readOp()
	notRead.Read = false
	cases := []struct {
		name string
		edit func(*Permit)
		want func(*ExpectRead)
		err  error
		text string
	}{
		{"an operations PERMIT", func(p *Permit) { p.Kind = KindOperations }, nil, ErrKind, ""},
		{"a deploy PERMIT", func(p *Permit) { p.Kind = "" }, nil, ErrKind, ""},
		{"another login", func(p *Permit) { p.ReadOnly.Login = "other" }, nil, ErrMismatch, "login"},
		{"a login of its own", func(p *Permit) { p.Login = "site-export" }, nil, ErrMismatch, "login under read_only"},
		{"another pull request", nil, func(w *ExpectRead) { w.PRNumber = 8 }, ErrMismatch, "pull request 7, not 8"},
		{"no pull request", func(p *Permit) { p.PullRequest = nil }, nil, ErrMismatch, "pull request"},
		{"no proof", func(p *Permit) { p.ReadOnly = nil }, nil, ErrMismatch, "read-only proof"},
		{"a plan bound", func(p *Permit) { p.PlanSHA256 = "x" }, nil, ErrMismatch, "no plan"},
		{"another commit", nil, func(w *ExpectRead) { w.Commit = "other" }, ErrMismatch, "commit"},
		{"another config", nil, func(w *ExpectRead) { w.ConfigSHA256 = "other" }, ErrMismatch, "config hash"},
		{"another operation", nil, func(w *ExpectRead) { w.Operation = "other-read" }, ErrMismatch, "not issued for operation"},
		{"a non-read operation", nil, func(w *ExpectRead) { w.OperationConfig = &notRead }, ErrKind, "not a read operation"},
		{"an edited data file", func(p *Permit) {
			p.OperationParams["site-export"] = readValues(strings.Repeat("a", 64))
		}, nil, ErrMismatch, "command"},
		{"expired", nil, func(w *ExpectRead) { w.Now = opsNow.Add(time.Hour) }, ErrExpired, ""},
		{"a lifetime over the limit", nil, func(w *ExpectRead) { w.MaxTTL = 5 * time.Minute }, nil, ""},
		{"a denied PERMIT", func(p *Permit) { p.Allow = false }, nil, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := readPermitFor(t, tc.edit)
			w := readWant()
			if tc.want != nil {
				tc.want(&w)
			}
			err := VerifyRead(p, opsSigner(), w)
			if err == nil {
				t.Fatal("verified")
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("err %v, want %v", err, tc.err)
			}
			if tc.text != "" && !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("err %q lacks %q", err, tc.text)
			}
		})
	}
}

func TestVerifyReadSignature(t *testing.T) {
	p := readPermitFor(t, nil)
	p.Signature.Value = ""
	if err := VerifyRead(p, opsSigner(), readWant()); !errors.Is(err, ErrSignature) {
		t.Fatalf("unsigned: %v", err)
	}
	p = readPermitFor(t, nil)
	p.PullRequest.Number = 8
	w := readWant()
	w.PRNumber = 8
	if err := VerifyRead(p, opsSigner(), w); !errors.Is(err, ErrSignature) {
		t.Fatalf("tampered: %v", err)
	}
}

func TestVerifyOperationsAndDeployRefuseARead(t *testing.T) {
	// An operations verify of a read PERMIT, and of a read operation, both fail by kind.
	if err := VerifyOperations(readPermitFor(t, nil), opsSigner(), opsWant()); !errors.Is(err, ErrKind) {
		t.Fatalf("operations verify of a read PERMIT: %v", err)
	}
	if err := VerifyOperations(opsPermit(t, nil), opsSigner(), func() ExpectOps {
		op := readOp()
		w := opsWant()
		w.OperationConfig = &op
		return w
	}()); !errors.Is(err, ErrKind) {
		t.Fatalf("operations verify of a read operation: %v", err)
	}
}

func TestDataParamValueJSON(t *testing.T) {
	in := map[string]ParamValue{"reads": {Value: "a.json", SHA256: readData}}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]ParamValue
	if err := json.Unmarshal(data, &out); err != nil || out["reads"] != in["reads"] {
		t.Fatalf("round trip %v, %v", out, err)
	}
	for _, bad := range []string{`{"value":"x","blob":"b","sha256":"c"}`, `{"value":"x"}`, `{"value":"x","sha256":1}`} {
		var v ParamValue
		if err := json.Unmarshal([]byte(bad), &v); err == nil {
			t.Fatalf("%s was read as %+v", bad, v)
		}
	}
}

func TestDataDigestBindsTheFileHash(t *testing.T) {
	a, err := ResolveOperation(readOp(), readValues(readData))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ResolveOperation(readOp(), readValues(strings.Repeat("b", 64)))
	if err != nil || a.Digest == b.Digest {
		t.Fatalf("digests %q %q, %v", a.Digest, b.Digest, err)
	}
	if _, err := ResolveOperation(readOp(), readValues("short")); err == nil {
		t.Fatal("a short sha256 was accepted")
	}
	// A data param does not change the digest of an operation without one.
	plain := config.Operation{Target: "prod", Argv: []string{"node", "x.mjs"}}
	c, err := ResolveOperation(plain, nil)
	if err != nil || c.Digest != ArgvDigest([]string{"node", "x.mjs"}) {
		t.Fatalf("plain digest %q, %v", c.Digest, err)
	}
}

func TestForKindRead(t *testing.T) {
	cfg := &config.Config{}
	cfg.Policy.Permit.Signing = config.SigningSigstore
	cfg.Policy.Permit.Identity = "deploy"
	cfg.Policy.Reads.Identity = "reader"
	got := ForKind(cfg, KindRead)
	if got.Policy.Permit.Identity != "reader" || cfg.Policy.Permit.Identity != "deploy" {
		t.Fatalf("read identity %q, deploy identity %q", got.Policy.Permit.Identity, cfg.Policy.Permit.Identity)
	}
	if ForKind(cfg, KindDeploy).Policy.Permit.Identity != "deploy" {
		t.Fatal("a deploy PERMIT must keep its identity")
	}
}
