package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

// b016Config has a drill target and an ephemeral target, both on the scratch Ids the fake
// provider reports as scratch orgs, and a blackout for the drill tier.
const b016Config = `version: 1
targets:
  drill:
    id: 00D000000000004AAA
    tier: drill
    auth: { method: sfdx-url, url: $SF_DRILL_AUTH_URL }
  scratch:
    id: 00D000000000003AAA
    tier: ephemeral
    auth: { method: sfdx-url, url: $SF_SCRATCH_AUTH_URL }
policy:
  permit_ttl: 90m
  blackouts:
    - { from: "2026-10-27", to: "2026-10-28", tiers: [drill], reason: freeze }
`

// scratchEverywhere makes the fake provider report every target as a scratch org, whatever
// its tier, which is what a drill target pointed at a scratch org looks like.
func scratchEverywhere(fp *fakeProvider) {
	fp.describe = func(tg providers.Target) (providers.TargetInfo, error) {
		return providers.TargetInfo{ID: tg.ID, Kind: providers.KindScratch, Facts: map[string]any{"salesforce.org_type": "synthetic"}}, nil
	}
}

// B-016: a tier drill target on a scratch org runs its tier's rules and gets no automatic PERMIT.
func TestGateB016TierDrillOnScratchRunsTheRules(t *testing.T) {
	calls := 0
	failing := fixedRule("window.drill", policy.Fail)
	failing.calls = &calls
	installGateFakes(t, failing)
	h, fp := gateHarness(t, b016Config)
	scratchEverywhere(fp)
	if code := h.gate("--target", "drill"); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	verifySigned(t, p)
	if p.Allow || calls != 1 {
		t.Fatalf("allow %v, rule ran %d times", p.Allow, calls)
	}
	if _, ok := findCheck(p.Checks, "ephemeral"); ok {
		t.Fatalf("a drill target got the ephemeral check: %+v", p.Checks)
	}
	if c, ok := findCheck(p.Checks, "window.drill"); !ok || c.Outcome != policy.Fail {
		t.Fatalf("checks %+v", p.Checks)
	}
	// The org kind is still recorded, in the PERMIT target and in the target.kind fact.
	if p.Target.Kind != "scratch" || p.Target.Tier != "drill" {
		t.Fatalf("target %+v", p.Target)
	}
	if k, _ := readFacts(t, h).String("target.kind"); k != "scratch" {
		t.Fatalf("target.kind fact = %q", k)
	}
	if p.SeparationOfDuties == nil || p.SeparationOfDuties.Mode == "" {
		t.Fatalf("sod %+v", p.SeparationOfDuties)
	}
	if h.result(t, "gate").Facts["gate.ephemeral"] != false {
		t.Fatal("gate.ephemeral should be false for a drill target")
	}
}

// A passing rule set allows a drill target on a scratch org, through the rules and not the
// automatic path.
func TestGateB016TierDrillOnScratchAllowedByRules(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, fp := gateHarness(t, b016Config)
	scratchEverywhere(fp)
	if code := h.gate("--target", "drill"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if _, ok := findCheck(p.Checks, "plan_not_empty"); !p.Allow || !ok {
		t.Fatalf("PERMIT: %+v", p)
	}
	if _, ok := findCheck(p.Checks, "ephemeral"); ok {
		t.Fatal("ephemeral check on a drill target")
	}
}

// A tier ephemeral target on a scratch org still gets the automatic PERMIT.
func TestGateB016TierEphemeralOnScratchStillAutomatic(t *testing.T) {
	calls := 0
	failing := fixedRule("window.ephemeral", policy.Fail)
	failing.calls = &calls
	installGateFakes(t, failing)
	h, fp := gateHarness(t, b016Config)
	scratchEverywhere(fp)
	if code := h.gate("--target", "scratch"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "ephemeral"); !p.Allow || !ok || c.Outcome != policy.Pass || calls != 0 {
		t.Fatalf("PERMIT %+v, rule calls %d", p, calls)
	}
}

// --no-connect never gives the automatic PERMIT, for any tier, so the rules run.
func TestGateB016NoConnectNeverAutomatic(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Fail))
	h, fp := gateHarness(t, b016Config)
	if code := h.gate("--target", "scratch", "--no-connect"); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if _, ok := findCheck(p.Checks, "ephemeral"); ok || p.Allow || len(fp.sessions) != 0 {
		t.Fatalf("PERMIT: %+v", p)
	}
}

// The blackout cap applies to a drill target on a scratch org, as it does to any other tier.
func TestGateB016BlackoutCapAppliesToDrillOnScratch(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, fp := gateHarness(t, b016Config)
	scratchEverywhere(fp)
	h.app.Now = func() time.Time { return time.Date(2026, 10, 26, 23, 30, 0, 0, time.UTC) }
	if code := h.gate("--target", "drill"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	want := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	if !p.ExpiresAt.Equal(want) {
		t.Fatalf("expires_at %s, want the blackout start %s", p.ExpiresAt.UTC().Format(time.RFC3339), want.Format(time.RFC3339))
	}
	if h.result(t, "gate").Facts["gate.expires_at_blackout_start"] != true {
		t.Fatal("gate.expires_at_blackout_start not recorded")
	}
	// A tier ephemeral target is not capped, because no blackout rule runs for it.
	if code := h.gate("--target", "scratch"); code != exitcode.OK {
		t.Fatalf("scratch exit %d, output:\n%s", code, h.out)
	}
	if got := readPermit(t, h).ExpiresAt.Sub(h.app.Now()); got != 90*time.Minute {
		t.Fatalf("ephemeral lifetime %s", got)
	}
}

// The ciFacts API is read for a drill target on a scratch org, as for any non ephemeral target.
func TestGateB016DrillOnScratchReadsTheAPI(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, fp := gateHarness(t, b016Config)
	scratchEverywhere(fp)
	gs := newGitHubServer(t, defaultRoutes())
	h.useAPI(gs)
	if code := h.gate("--target", "drill"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if gs.count() == 0 || !strings.Contains(strings.Join(gs.hits, " "), "/pulls") {
		t.Fatalf("API hits %v", gs.hits)
	}
}
