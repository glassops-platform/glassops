package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
)

// signFailsInCosign makes gate's sign fail the way a transparency log outage does: a
// CosignError whose message is the last line and whose output holds the earlier lines.
func signFailsInCosign(t *testing.T) {
	t.Helper()
	stubRekorProbe(t)
	gateSign = func(*permit.Permit, permit.Signer) error {
		return fmt.Errorf("permit: sign: %w", &permit.CosignError{
			Subcommand: "sign-blob",
			Message:    "cosign sign-blob failed: Error: signing blob: giving up after 4 attempt(s)",
			Output:     "POST https://rekor.sigstore.dev/api/v1/log/entries: 503 synthetic outage\nError: signing blob: giving up after 4 attempt(s)",
		})
	}
}

// stubRekorProbe replaces the Rekor read, so no test reaches the public log, and counts calls.
func stubRekorProbe(t *testing.T) *int {
	t.Helper()
	calls := new(int)
	old := gateRekorProbe
	t.Cleanup(func() { gateRekorProbe = old })
	gateRekorProbe = func(context.Context) permit.RekorProbe {
		*calls++
		return permit.RekorProbe{URL: permit.RekorLogInfoURL, Status: 503, ElapsedMS: 12, Reply: "synthetic"}
	}
	return calls
}

func gateResult(t *testing.T, h *harness) (facts map[string]any, checks []map[string]any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, ".glassops", "results", "gate.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Facts  map[string]any   `json:"facts"`
		Checks []map[string]any `json:"checks"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	return r.Facts, r.Checks
}

// A sign that fails in cosign records cosign's output in gate.json, and still writes no PERMIT.
func TestGateOpsSignFailureRecordsCosignOutput(t *testing.T) {
	h, _ := opsHarness(t, "")
	signFailsInCosign(t)
	if code := h.ops("heartbeat"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	noPermitFile(t, h)
	facts, checks := gateResult(t, h)
	out, _ := facts["gate.sign_output"].(string)
	if !strings.Contains(out, "503 synthetic outage") {
		t.Fatalf("gate.sign_output = %q", out)
	}
	probe, _ := facts["gate.sign_probe"].(map[string]any)
	if probe["status"] != float64(503) || probe["url"] != permit.RekorLogInfoURL || probe["elapsed_ms"] != float64(12) {
		t.Fatalf("gate.sign_probe = %v", facts["gate.sign_probe"])
	}
	found := false
	for _, c := range checks {
		if c["name"] == "permit" {
			found = true
			if d, _ := c["detail"].(string); !strings.HasSuffix(d, "giving up after 4 attempt(s)") || strings.Contains(d, "503") {
				t.Fatalf("permit detail = %q", d)
			}
		}
	}
	if !found {
		t.Fatalf("no permit check in %v", checks)
	}
}

// A deploy gate records it too.
func TestGateSignFailureRecordsCosignOutput(t *testing.T) {
	installGateFakes(t)
	h, _ := gateHarness(t, gateConfig)
	signFailsInCosign(t)
	if code := h.gate("--target", "prod"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	facts, _ := gateResult(t, h)
	if out, _ := facts["gate.sign_output"].(string); !strings.Contains(out, "503 synthetic outage") {
		t.Fatalf("gate.sign_output = %q", out)
	}
}

// A sign that fails outside cosign, such as with the HMAC key, records no output.
func TestGateSignFailureOutsideCosignRecordsNoOutput(t *testing.T) {
	h, _ := opsHarness(t, "")
	calls := stubRekorProbe(t)
	gateSign = func(*permit.Permit, permit.Signer) error { return fmt.Errorf("permit: sign: synthetic") }
	if code := h.ops("heartbeat"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if facts, _ := gateResult(t, h); facts["gate.sign_output"] != nil || facts["gate.sign_probe"] != nil || *calls != 0 {
		t.Fatalf("gate.sign_output = %v, probe %v, calls %d", facts["gate.sign_output"], facts["gate.sign_probe"], *calls)
	}
}

// A failed self-check after signing (verify-blob) is not a log outage, so there is no probe.
func TestGateIdentityMismatchMakesNoProbe(t *testing.T) {
	h, _ := opsHarness(t, "")
	calls := stubRekorProbe(t)
	gateSign = func(*permit.Permit, permit.Signer) error {
		return fmt.Errorf("permit: sign: %w", &permit.CosignError{Subcommand: "verify-blob", Message: "cosign verify-blob failed: synthetic", Output: "synthetic"})
	}
	if code := h.ops("heartbeat"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	facts, _ := gateResult(t, h)
	if facts["gate.sign_output"] != "synthetic" || facts["gate.sign_probe"] != nil || *calls != 0 {
		t.Fatalf("output %v, probe %v, calls %d", facts["gate.sign_output"], facts["gate.sign_probe"], *calls)
	}
}
