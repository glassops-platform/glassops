package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// newPolicyDeployHarness is a deploy harness with an empty plan and a policy PERMIT for it.
func newPolicyDeployHarness(t *testing.T, cfg string, edit func(*permit.Permit)) *deployHarness {
	t.Helper()
	h := newDeployHarness(t, cfg, nil)
	h.writeDeployPlan(t, true)
	cs, err := providers.ReadChangeSet(filepath.Join(h.dir, ".glassops", "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(h.dir, ".glassops", "permit.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p permit.Permit
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	p.Kind, p.Validation = permit.KindPolicy, nil
	p.ChangeSetSHA256 = permit.ChangeSetDigest(cs)
	if edit != nil {
		edit(&p)
	}
	h.writePermit(t, p, true)
	return h
}

func TestDeployPolicyPermitMovesTheTagAndNothingElse(t *testing.T) {
	h := newPolicyDeployHarness(t, deployConfig, nil)
	if code := h.run(); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if h.authCalls != 0 || h.fp.deployCalls != 0 {
		t.Fatalf("a policy move logged in (%d) or deployed (%d)", h.authCalls, h.fp.deployCalls)
	}
	r := h.result(t, "deploy")
	if r.Status != run.StatusPass {
		t.Fatalf("status %s, checks %+v", r.Status, r.Checks)
	}
	want := map[string]any{
		"deploy.policy_move": true, "deploy.tag": "glassops/deployed/qa", "deploy.tag_pushed": true,
		"deploy.commit": deployCommitSHA, "deploy.permit_id": "a1b2c3d4",
	}
	for k, v := range want {
		if r.Facts[k] != v {
			t.Errorf("fact %s = %v, want %v", k, r.Facts[k], v)
		}
	}
	if checkStatus(r, "tag") != run.StatusPass || checkStatus(r, "permit") != run.StatusPass {
		t.Fatalf("checks = %+v", r.Checks)
	}
}

// In a container with no git credentials the push fails and the runner pushes the moved tag
// afterwards, so a failed push only warns, as it does for a metadata deploy.
func TestDeployPolicyPermitWarnsWhenTheTagCannotBePushed(t *testing.T) {
	h := newPolicyDeployHarness(t, deployConfig, nil)
	delete(h.tools, deployPushCmd)
	if code := h.run(); code != exitcode.OK {
		t.Fatalf("exit %d, want 0. output:\n%s", code, h.out)
	}
	r := h.result(t, "deploy")
	if checkStatus(r, "tag") != run.StatusSkipped || r.Facts["deploy.tag_pushed"] != false {
		t.Fatalf("tag %s, pushed %v", checkStatus(r, "tag"), r.Facts["deploy.tag_pushed"])
	}
	if r.Facts["deploy.tag"] != "glassops/deployed/qa" || r.Facts["deploy.policy_move"] != true {
		t.Fatalf("facts %+v", r.Facts)
	}
	// A metadata deploy behaves the same for the same failure.
	m := newDeployHarness(t, deployConfig, nil)
	delete(m.tools, deployPushCmd)
	if code := m.run(); code != exitcode.OK {
		t.Fatalf("a metadata deploy exited %d", code)
	}
}

func TestDeployPolicyPermitFailsWhenTheTagCannotBeMoved(t *testing.T) {
	h := newPolicyDeployHarness(t, deployConfig, nil)
	delete(h.tools, deployTagCmd)
	if code := h.run(); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
}

func TestDeployPolicyPermitRefusals(t *testing.T) {
	cases := []struct {
		name string
		h    func(t *testing.T) *deployHarness
		args []string
		want string
	}{
		{"a plan with metadata", func(t *testing.T) *deployHarness {
			h := newPolicyDeployHarness(t, deployConfig, nil)
			h.writeDeployPlan(t, false)
			cs, _ := providers.ReadChangeSet(filepath.Join(h.dir, ".glassops", "plan.json"))
			data, _ := os.ReadFile(filepath.Join(h.dir, ".glassops", "permit.json"))
			var p permit.Permit
			_ = json.Unmarshal(data, &p)
			p.ChangeSetSHA256 = permit.ChangeSetDigest(cs)
			h.writePermit(t, p, true)
			return h
		}, nil, "authorizes no metadata"},
		{"an ephemeral target", func(t *testing.T) *deployHarness {
			cfg := strings.Replace(deployConfig, "tier: qa", "tier: ephemeral", 1)
			return newPolicyDeployHarness(t, cfg, func(p *permit.Permit) { p.Target.Tier = "ephemeral" })
		}, nil, "keeps no deployed tag"},
		{"a resume", func(t *testing.T) *deployHarness { return newPolicyDeployHarness(t, deployConfig, nil) }, []string{"--resume", "0Af000000000009AAA"}, "nothing to resume"},
		{"a modified tree", func(t *testing.T) *deployHarness {
			h := newPolicyDeployHarness(t, deployConfig, nil)
			h.tools[deployStatusCmd] = " M glassops.yaml\n"
			return h
		}, nil, "tracked files differ"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.h(t)
			if code := h.run(tc.args...); code != exitcode.Error {
				t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
			}
			if h.authCalls != 0 || h.fp.deployCalls != 0 {
				t.Fatal("the refusal came after a login or deploy")
			}
			if !strings.Contains(h.out.String(), tc.want) {
				t.Fatalf("output does not say %q:\n%s", tc.want, h.out)
			}
		})
	}
}

// A policy PERMIT is not a deploy PERMIT: with the verifiers restored to the real ones, the
// metadata verify refuses it.
func TestMetadataVerifyRefusesAPolicyPermit(t *testing.T) {
	p := permit.Permit{Kind: permit.KindPolicy}
	if err := permit.Verify(p, deployFakeSigner{}, permit.Expect{}); err == nil || !strings.Contains(err.Error(), "policy PERMIT") {
		t.Fatalf("Verify: %v", err)
	}
	if err := permit.RefuseNonDeploy(p); err == nil {
		t.Fatal("RefuseNonDeploy let a policy PERMIT through")
	}
}
