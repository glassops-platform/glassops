package permit

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withValidateResult(p Permit) Permit {
	p.ValidateResult = &ValidateResult{
		DeployID: "0Af000000000001", Status: "fail", TestLevel: "RunLocalTests",
		Target: "prod", PlanSHA256: "plan-hash", Matches: true,
	}
	return p
}

// Canonical covers validate_result, so the signature binds it.
func TestValidateResultIsInCanonicalBytes(t *testing.T) {
	p := withValidateResult(syntheticPermit())
	canon, err := Canonical(p)
	if err != nil {
		t.Fatal(err)
	}
	want := `"validate_result":{"deploy_id":"0Af000000000001","matches":true,"plan_sha256":"plan-hash","status":"fail","target":"prod","test_level":"RunLocalTests"}`
	if !strings.Contains(string(canon), want) {
		t.Fatalf("canonical bytes: %s", canon)
	}
	plain, _ := Canonical(syntheticPermit())
	if strings.Contains(string(plain), "validate_result") {
		t.Fatalf("a PERMIT with no validate result carries the key: %s", plain)
	}
}

// Changing validate_result after signing fails verification, for HMAC.
func TestValidateResultTamperFailsVerification(t *testing.T) {
	s := NewHMAC(testKey(1))
	signedWith := func(withRecord bool) Permit {
		p := syntheticPermit()
		if withRecord {
			p = withValidateResult(p)
		}
		if err := Sign(&p, s); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := Verify(signedWith(true), s, syntheticExpect()); err != nil {
		t.Fatalf("untampered: %v", err)
	}
	mutations := map[string]func(p *Permit){
		"matches flipped": func(p *Permit) { p.ValidateResult.Matches = false },
		"status changed":  func(p *Permit) { p.ValidateResult.Status = "pass" },
		"deploy id":       func(p *Permit) { p.ValidateResult.DeployID = "0Af000000000002" },
		"record removed":  func(p *Permit) { p.ValidateResult = nil },
		"plan hash":       func(p *Permit) { p.ValidateResult.PlanSHA256 = "other" },
		"target":          func(p *Permit) { p.ValidateResult.Target = "qa" },
		"test level":      func(p *Permit) { p.ValidateResult.TestLevel = "NoTestRun" },
	}
	for name, mutate := range mutations {
		p := signedWith(true)
		mutate(&p)
		if err := Verify(p, s, syntheticExpect()); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: err = %v, want ErrSignature", name, err)
		}
	}
	// A record added to a PERMIT signed without one also fails.
	p := signedWith(false)
	p.ValidateResult = &ValidateResult{Status: "pass", Target: "prod", Matches: true}
	if err := Verify(p, s, syntheticExpect()); !errors.Is(err, ErrSignature) {
		t.Errorf("record added: err = %v, want ErrSignature", err)
	}
}

// A PERMIT written the way v1.2 writes it, with no validate_result key, still reads and
// verifies.
func TestPermitWithoutValidateResultStillReadsAndVerifies(t *testing.T) {
	s := NewHMAC(testKey(1))
	p := signed(t, s)
	path := filepath.Join(t.TempDir(), "permit.json")
	if err := Write(path, p); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "validate_result") {
		t.Fatalf("a PERMIT with no validate result wrote the key:\n%s", data)
	}
	got, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ValidateResult != nil {
		t.Fatalf("validate_result = %+v", got.ValidateResult)
	}
	if err := Verify(got, s, syntheticExpect()); err != nil {
		t.Fatal(err)
	}
}

// A PERMIT with validate_result round trips through Write and Read and verifies.
func TestPermitWithValidateResultRoundTrips(t *testing.T) {
	s := NewHMAC(testKey(1))
	p := withValidateResult(syntheticPermit())
	if err := Sign(&p, s); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "permit.json")
	if err := Write(path, p); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ValidateResult == nil || *got.ValidateResult != *p.ValidateResult {
		t.Fatalf("validate_result = %+v", got.ValidateResult)
	}
	if err := Verify(got, s, syntheticExpect()); err != nil {
		t.Fatal(err)
	}
}

// v12Permit is the PERMIT type as v1.2 declares it, without validate_result. It stands in for
// a v1.2 reader, which decodes with DisallowUnknownFields as Read does.
type v12Permit struct {
	Schema              string          `json:"schema"`
	ID                  string          `json:"id"`
	Allow               bool            `json:"allow"`
	IssuedAt            json.RawMessage `json:"issued_at"`
	ExpiresAt           json.RawMessage `json:"expires_at"`
	Target              json.RawMessage `json:"target"`
	Commit              string          `json:"commit"`
	PlanSHA256          string          `json:"plan_sha256"`
	ConfigSHA256        string          `json:"config_sha256"`
	ChangeSetSHA256     string          `json:"change_set_sha256"`
	DeployCommandSHA256 string          `json:"deploy_command_sha256,omitempty"`
	ExecCommandsSHA256  []string        `json:"exec_commands_sha256,omitempty"`
	Validation          json.RawMessage `json:"validation,omitempty"`
	SeparationOfDuties  json.RawMessage `json:"separation_of_duties,omitempty"`
	Checks              json.RawMessage `json:"checks"`
	Signature           json.RawMessage `json:"signature"`
}

// Trap 2: a reader that does not know validate_result refuses a PERMIT that carries it, and
// reads one that does not. This is accepted for v1.3.
func TestV12ReaderRefusesValidateResult(t *testing.T) {
	read := func(p Permit) error {
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		var old v12Permit
		return dec.Decode(&old)
	}
	if err := read(syntheticPermit()); err != nil {
		t.Fatalf("a v1.2 reader refused a PERMIT without the field: %v", err)
	}
	err := read(withValidateResult(syntheticPermit()))
	if err == nil || !strings.Contains(err.Error(), "validate_result") {
		t.Fatalf("a v1.2 reader should refuse validate_result, got %v", err)
	}
}
