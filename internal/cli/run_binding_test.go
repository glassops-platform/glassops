package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

// gateOpsPublish runs gate --ops for publish-site in the params harness and returns the PERMIT.
func gateOpsPublish(t *testing.T, h *harness, extra ...string) permit.Permit {
	t.Helper()
	if code := h.ops(append([]string{"publish-site", "--param", "site=Portfolio"}, extra...)...); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	path := filepath.Join(h.dir, ".glassops", "permit.json")
	for i, a := range extra {
		if a == "--permit" && i+1 < len(extra) {
			path = extra[i+1]
		}
	}
	p, err := permit.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGateOpsRecordsTheRun(t *testing.T) {
	h, _, _ := paramsHarness(t)
	p := gateOpsPublish(t, h)
	want := permit.Run{CI: "github", Repository: gateRepo, ID: gateRunID}
	if p.Run == nil || *p.Run != want {
		t.Fatalf("run %+v, want %+v", p.Run, want)
	}
}

// An op step takes a PERMIT made in its own run, a re-run attempt included, and refuses one made
// in another run before it logs in or runs anything.
func TestOpRefusesAPermitFromAnotherRun(t *testing.T) {
	h, _, logins := paramsHarness(t)
	gateOpsPublish(t, h)
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)

	*logins = 0
	h.env["GITHUB_RUN_ID"] = "41165934999"
	if code := h.op("publish-site"); code != exitcode.Error || ar.calls != 0 || *logins != 0 {
		t.Fatalf("another run: exit %d, runs %d, logins %d, output:\n%s", code, ar.calls, *logins, h.out)
	}
	if !strings.Contains(h.out.String(), "made in github run "+gateRunID+" of "+gateRepo+", and this step runs in github run 41165934999") {
		t.Fatalf("output:\n%s", h.out)
	}

	h.env["GITHUB_RUN_ID"] = gateRunID
	h.env["GITHUB_RUN_ATTEMPT"] = "2"
	if code := h.op("publish-site"); code != exitcode.OK || ar.calls != 1 {
		t.Fatalf("re-run attempt: exit %d, runs %d, output:\n%s", code, ar.calls, h.out)
	}
}

// A PERMIT made with no run, such as off GitHub Actions, is refused by an op step in a run.
func TestOpRefusesAnUnboundPermitInARun(t *testing.T) {
	h, _, _ := paramsHarness(t)
	delete(h.env, "GITHUB_RUN_ID")
	if p := gateOpsPublish(t, h); p.Run != nil {
		t.Fatalf("run %+v with no GITHUB_RUN_ID", p.Run)
	}
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)
	h.env["GITHUB_RUN_ID"] = gateRunID
	if code := h.op("publish-site"); code != exitcode.Error || ar.calls != 0 || !strings.Contains(h.out.String(), "bound to no run") {
		t.Fatalf("exit %d, runs %d, output:\n%s", code, ar.calls, h.out)
	}
}

// gate --ops --permit writes the PERMIT where a later op --permit reads it, so a run can sign
// its operations PERMITs before the deploy and keep them apart from the deploy PERMIT.
func TestOpPermitFlag(t *testing.T) {
	h, _, _ := paramsHarness(t)
	opsPath := filepath.Join(h.dir, ".glassops", "ops", "publish-site.json")
	if err := os.MkdirAll(filepath.Dir(opsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	gateOpsPublish(t, h, "--permit", opsPath)
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)
	if code := h.op("publish-site"); code != exitcode.Error || ar.calls != 0 || !strings.Contains(h.out.String(), "there is no PERMIT at") {
		t.Fatalf("default path: exit %d, output:\n%s", code, h.out)
	}
	if code := h.op("publish-site", "--permit", opsPath); code != exitcode.OK || ar.calls != 1 {
		t.Fatalf("--permit: exit %d, runs %d, output:\n%s", code, ar.calls, h.out)
	}
}

// opsThenDeploy signs an operations PERMIT to opsPath with policy.operations.ttl 3h, longer
// than the 2h deploy PERMIT, then puts a plan back so the same harness can run a deploy gate.
func opsThenDeploy(t *testing.T) (*harness, string) {
	t.Helper()
	return opsThenDeployTTL(t, "3h")
}

func opsThenDeployTTL(t *testing.T, ttl string) (*harness, string) {
	t.Helper()
	h, _, _ := paramsHarness(t)
	h.write(t, "glassops.yaml", paramsRunConfig+"policy:\n  operations:\n    ttl: "+ttl+"\n")
	opsPath := filepath.Join(h.dir, ".glassops", "ops", "publish-site.json")
	if err := os.MkdirAll(filepath.Dir(opsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	gateOpsPublish(t, h, "--permit", opsPath)
	writeGatePlan(t, h, providers.ChangeSet{Destructive: []string{}, Facts: map[string]any{}})
	return h, opsPath
}

func deployPermit(t *testing.T, h *harness) (permit.Permit, policy.Result) {
	t.Helper()
	p, err := permit.Read(filepath.Join(h.dir, ".glassops", "permit.json"))
	if err != nil {
		t.Fatalf("no deploy PERMIT: %v, output:\n%s", err, h.out)
	}
	c, ok := findCheck(p.Checks, opsPermitsRule)
	if !ok {
		t.Fatalf("no %s check in %+v", opsPermitsRule, p.Checks)
	}
	return p, c
}

func TestDeployGateListsVerifiedOpsPermits(t *testing.T) {
	h, opsPath := opsThenDeploy(t)
	ops, err := permit.Read(opsPath)
	if err != nil {
		t.Fatal(err)
	}
	h.gate("--target", "prod", "--ops-permit", opsPath)
	p, c := deployPermit(t, h)
	if c.Outcome != policy.Pass || !strings.Contains(c.Detail, ops.ID+" (publish-site)") || !strings.Contains(c.Detail, "in this run") {
		t.Fatalf("check %+v", c)
	}
	digest, _ := permit.Digest(ops)
	if len(p.OpsPermits) != 1 || p.OpsPermits[0].ID != ops.ID || p.OpsPermits[0].SHA256 != digest || p.OpsPermits[0].Operations[0] != "publish-site" {
		t.Fatalf("ops_permits %+v", p.OpsPermits)
	}
	if p.Kind != "" || p.Run != nil {
		t.Fatalf("deploy PERMIT kind %q run %+v", p.Kind, p.Run)
	}
}

// A missing operations PERMIT, one from another run and one that is not an operations PERMIT
// each deny the deploy PERMIT, so production is not changed when signing an operations PERMIT
// failed.
func TestDeployGateDeniesWithoutItsOpsPermits(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, h *harness, opsPath string) string
		msg  string
	}{
		{"missing", func(t *testing.T, h *harness, opsPath string) string {
			return filepath.Join(h.dir, ".glassops", "ops", "absent.json")
		}, "Run gate --ops for it before this gate"},
		{"another run", func(t *testing.T, h *harness, opsPath string) string {
			h.env["GITHUB_RUN_ID"] = "41165934999"
			return opsPath
		}, "this step runs in github run 41165934999"},
		{"denied", func(t *testing.T, h *harness, opsPath string) string {
			// A run off the default branch gets a signed operations PERMIT that denies.
			h.env["GITHUB_REF"] = "refs/heads/feature"
			denied := filepath.Join(h.dir, ".glassops", "ops", "denied.json")
			h.ops("publish-site", "--param", "site=Portfolio", "--permit", denied)
			h.env["GITHUB_REF"] = "refs/heads/main"
			if p, err := permit.Read(denied); err != nil || p.Allow {
				t.Fatalf("want a denying PERMIT: %+v, %v", p, err)
			}
			return denied
		}, "denies"},
		{"a deploy PERMIT", func(t *testing.T, h *harness, opsPath string) string {
			h.gate("--target", "prod")
			other := filepath.Join(h.dir, ".glassops", "ops", "deploy.json")
			data, err := os.ReadFile(filepath.Join(h.dir, ".glassops", "permit.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(other, data, 0o644); err != nil {
				t.Fatal(err)
			}
			return other
		}, "is a deploy PERMIT, not an operations PERMIT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, opsPath := opsThenDeploy(t)
			path := tc.edit(t, h, opsPath)
			h.gate("--target", "prod", "--ops-permit", path)
			p, c := deployPermit(t, h)
			if p.Allow || c.Outcome != policy.Fail || !strings.Contains(c.Detail, tc.msg) || len(p.OpsPermits) != 0 {
				t.Fatalf("allow %v, check %+v, ops_permits %+v", p.Allow, c, p.OpsPermits)
			}
		})
	}
}

// An operations PERMIT that expires before the deploy PERMIT denies, because the deploy could
// start late in its window and the operation runs after it.
func TestDeployGateDeniesAnOpsPermitThatExpiresFirst(t *testing.T) {
	h, opsPath := opsThenDeployTTL(t, "15m")
	h.gate("--target", "prod", "--ops-permit", opsPath)
	p, c := deployPermit(t, h)
	if p.Allow || c.Outcome != policy.Fail || !strings.Contains(c.Detail, "before the deploy PERMIT") || !strings.Contains(c.Detail, "policy.operations.ttl") {
		t.Fatalf("allow %v, check %+v", p.Allow, c)
	}
}

func TestDeployGateDeniesAnOpsPermitGivenTwice(t *testing.T) {
	h, opsPath := opsThenDeploy(t)
	h.gate("--target", "prod", "--ops-permit", opsPath, "--ops-permit", opsPath)
	p, c := deployPermit(t, h)
	if p.Allow || c.Outcome != policy.Fail || !strings.Contains(c.Detail, "is given twice") {
		t.Fatalf("allow %v, check %+v", p.Allow, c)
	}
}

func TestOpsPermitFlagBelongsToTheDeployGate(t *testing.T) {
	h, opsPath := opsThenDeploy(t)
	if code := h.ops("publish-site", "--param", "site=Portfolio", "--ops-permit", opsPath); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
}

// A pipeline op step with permit reads that PERMIT, so one pipeline can sign an operations
// PERMIT early, keep the default path for the deploy PERMIT, and run the operation later.
func TestPipelineOpStepReadsItsPermitKey(t *testing.T) {
	h, _, _ := paramsHarness(t)
	opsAbs := filepath.Join(h.dir, ".glassops", "ops", "publish-site.json")
	if err := os.MkdirAll(filepath.Dir(opsAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	h.write(t, "glassops.yaml", strings.Replace(paramsRunConfig, "pipelines:\n", "pipelines:\n  early:\n    - step: exec\n      op: publish-site\n      permit: .glassops/ops/publish-site.json\n", 1))
	gateOpsPublish(t, h, "--permit", opsAbs)
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)
	if _, err := os.Stat(filepath.Join(h.dir, ".glassops", "permit.json")); err == nil {
		t.Fatal("a PERMIT is at the default path, so the test would not show the key is read")
	}
	if code := Execute(h.app, []string{"run", "early", "--dir", h.dir, "--ci", "github"}); code != exitcode.OK || ar.calls != 1 {
		t.Fatalf("exit %d, runs %d, output:\n%s", code, ar.calls, h.out)
	}
}
