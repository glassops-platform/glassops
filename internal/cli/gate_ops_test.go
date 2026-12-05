package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

const (
	opsConfigCommit = "9f8e7d6c5b4a39281706f5e4d3c2b1a098765432"
	opsConfigLogCmd = "git log -1 --format=%H -- glassops.yaml"
	opsHead         = "git rev-parse HEAD"
	opsStatus       = "git status --porcelain --untracked-files=no"
)

// opsBaseConfig has prod, qa and scratch targets, three operations on prod (one that is
// schedule_ok), one on qa and one on the scratch target. extra is appended as more YAML.
func opsConfig(extra string) string {
	return `version: 1
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_AUTH_URL }
  qa:
    id: 00D000000000002AAA
    tier: qa
    auth: { method: sfdx-url, url: $SF_QA_AUTH_URL }
  scratch:
    id: 00D000000000003AAA
    tier: ephemeral
    auth: { method: sfdx-url, url: $SF_SCRATCH_AUTH_URL }
operations:
  heartbeat:
    target: prod
    run: node scripts/heartbeat.js
    writes: true
    schedule_ok: true
  refresh:
    target: prod
    run: sf apex run --file scripts/refresh.apex
  qa-check:
    target: qa
    run: node scripts/qa.js
    schedule_ok: true
  scratch-check:
    target: scratch
    run: node scripts/scratch.js
    schedule_ok: true
` + extra
}

// opsHarness is a gate harness that is a clean checkout of gateSHA whose glassops.yaml was last
// changed by opsConfigCommit, running as a push to main, with the real rules.
func opsHarness(t *testing.T, extra string) (*harness, *fakeProvider) {
	t.Helper()
	installGateFakes(t, policy.Default()...)
	h, fp := gateHarness(t, opsConfig(extra))
	// An operations PERMIT reads no plan, so none is needed.
	if err := os.Remove(filepath.Join(h.dir, ".glassops", "plan.json")); err != nil {
		t.Fatal(err)
	}
	h.tools[opsHead] = gateSHA + "\n"
	h.tools[opsStatus] = ""
	h.tools[opsConfigLogCmd] = opsConfigCommit + "\n"
	return h, fp
}

func (h *harness) ops(args ...string) int {
	return h.gate(append([]string{"--ops"}, args...)...)
}

func noPermitFile(t *testing.T, h *harness) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(h.dir, ".glassops", "permit.json")); err == nil {
		t.Fatal("a PERMIT was written, want none")
	}
}

func TestGateOpsAllowedOnDefaultBranchCleanTree(t *testing.T) {
	h, fp := opsHarness(t, "")
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	verifySigned(t, p)
	if !p.Allow || p.Kind != permit.KindOperations || p.KindOf() != "operations" {
		t.Fatalf("PERMIT: %+v", p)
	}
	// Kind is written, and the plan hashes are empty.
	if p.PlanSHA256 != "" || p.ChangeSetSHA256 != "" {
		t.Fatalf("plan hashes: %q %q", p.PlanSHA256, p.ChangeSetSHA256)
	}
	// The exec digest is the digest of the declared command, and the operation is named.
	wantSHA := permit.ExecCommandDigests([]string{"node scripts/heartbeat.js"})
	if len(p.ExecCommandsSHA256) != 1 || p.ExecCommandsSHA256[0] != wantSHA[0] || len(wantSHA[0]) != 64 {
		t.Fatalf("exec digests %v, want %v", p.ExecCommandsSHA256, wantSHA)
	}
	if len(p.Operations) != 1 || p.Operations[0] != "heartbeat" {
		t.Fatalf("operations %v", p.Operations)
	}
	if p.Target.Name != "prod" || p.Commit != gateSHA {
		t.Fatalf("target %+v commit %s", p.Target, p.Commit)
	}
	// The default policy.operations.ttl is 15 minutes.
	if got := p.ExpiresAt.Sub(p.IssuedAt); got != 15*time.Minute {
		t.Fatalf("lifetime %s", got)
	}
	// A schedule_ok operation is approved by the reviewed config.
	if s := p.SeparationOfDuties; s == nil || s.Mode != "reviewed_config" || s.Mechanism != "config_commit:"+opsConfigCommit {
		t.Fatalf("sod %+v", p.SeparationOfDuties)
	}
	if c, ok := findCheck(p.Checks, "separation_of_duties"); !ok || c.Outcome != policy.Pass || !strings.Contains(c.Detail, "on main is the approval") {
		t.Fatalf("separation_of_duties = %+v", c)
	}
	// Each rule that needs a plan is recorded as skipped, with the reason.
	for _, rule := range []string{"plan_not_empty", "coverage_min", "destructive_needs_label", "analyzer_max_severity", "validate_passed"} {
		c, ok := findCheck(p.Checks, rule)
		if !ok || c.Outcome != policy.Skipped || c.Detail != "operations PERMIT, no plan" {
			t.Fatalf("%s check = %+v (found %v)", rule, c, ok)
		}
	}
	// Blackout is on by default and window is off. Neither is configured here.
	if c, ok := findCheck(p.Checks, "blackout"); !ok || c.Outcome != policy.Skipped {
		t.Fatalf("blackout = %+v", c)
	}
	if c, ok := findCheck(p.Checks, "window"); !ok || c.Outcome != policy.Skipped || !strings.Contains(c.Detail, "policy.operations.window is off") {
		t.Fatalf("window = %+v", c)
	}
	if c, ok := findCheck(p.Checks, "default_branch"); !ok || c.Outcome != policy.Pass {
		t.Fatalf("default_branch = %+v", c)
	}
	if k, _ := readFacts(t, h).String("permit.kind"); k != "operations" {
		t.Fatalf("permit.kind fact = %q", k)
	}
	r := h.result(t, "gate")
	if r.Facts["gate.kind"] != "operations" || r.Target != "prod" {
		t.Fatalf("result facts %v target %s", r.Facts, r.Target)
	}
	if len(fp.sessions) != 1 || !fp.allClosed() {
		t.Fatalf("sessions %d, closed %v", len(fp.sessions), fp.allClosed())
	}
}

func TestGateOpsTwoOperationsOnOneTarget(t *testing.T) {
	h, _ := opsHarness(t, "")
	if code := h.ops("refresh,heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if strings.Join(p.Operations, ",") != "heartbeat,refresh" || len(p.ExecCommandsSHA256) != 2 {
		t.Fatalf("operations %v, digests %v", p.Operations, p.ExecCommandsSHA256)
	}
	// refresh is not schedule_ok, so the PERMIT is not approved by the reviewed config alone.
	if s := p.SeparationOfDuties; s == nil || s.Mode == "reviewed_config" {
		t.Fatalf("sod %+v", s)
	}
}

func TestGateOpsRefusedOffTheDefaultBranch(t *testing.T) {
	for _, ref := range []string{"refs/heads/feature", "refs/pull/45/merge", "refs/tags/v1"} {
		t.Run(ref, func(t *testing.T) {
			h, _ := opsHarness(t, "")
			h.env["GITHUB_REF"] = ref
			if code := h.ops("heartbeat"); code != exitcode.Fail {
				t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
			}
			p := readPermit(t, h)
			c, ok := findCheck(p.Checks, "default_branch")
			if p.Allow || !ok || c.Outcome != policy.Fail {
				t.Fatalf("allow %v, default_branch %+v", p.Allow, c)
			}
			// The reviewed config is not reviewed yet off the default branch, and the detail
			// does not claim the commit is on it.
			sod, ok := findCheck(p.Checks, "separation_of_duties")
			if !ok || !strings.Contains(sod.Detail, "only once it is reviewed on main") || strings.Contains(sod.Detail, "on main is the approval") {
				t.Fatalf("separation_of_duties = %+v", sod)
			}
		})
	}
}

func TestGateOpsDefaultBranchFromTheEventPayload(t *testing.T) {
	h, _ := opsHarness(t, "")
	event := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(event, []byte(`{"repository":{"default_branch":"trunk"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	h.env["GITHUB_EVENT_PATH"] = event
	// The repository's default branch is trunk, so main is refused even though the fallback is main.
	if code := h.ops("heartbeat"); code != exitcode.Fail {
		t.Fatalf("main: exit %d, want 1. output:\n%s", code, h.out)
	}
	if c, _ := findCheck(readPermit(t, h).Checks, "default_branch"); !strings.Contains(c.Detail, "trunk") || !strings.Contains(c.Detail, "event payload") {
		t.Fatalf("detail %q", c.Detail)
	}
	h.env["GITHUB_REF"] = "refs/heads/trunk"
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("trunk: exit %d, output:\n%s", code, h.out)
	}
}

func TestGateOpsBranchFromConfigWhenCIReportsNone(t *testing.T) {
	h, _ := opsHarness(t, "policy:\n  operations:\n    branch: trunk\n")
	if code := h.ops("heartbeat"); code != exitcode.Fail {
		t.Fatalf("main: exit %d, want 1. output:\n%s", code, h.out)
	}
	h.env["GITHUB_REF"] = "refs/heads/trunk"
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("trunk: exit %d, output:\n%s", code, h.out)
	}
	if c, _ := findCheck(readPermit(t, h).Checks, "default_branch"); !strings.Contains(c.Detail, "policy.operations.branch") {
		t.Fatalf("detail %q", c.Detail)
	}
}

func TestGateOpsGitLabReportsTheDefaultBranch(t *testing.T) {
	h, _ := opsHarness(t, "")
	delete(h.env, "GITHUB_ACTIONS")
	h.env["GITLAB_CI"] = "true"
	h.env["CI_COMMIT_SHA"] = gateSHA
	h.env["CI_COMMIT_BRANCH"] = "trunk"
	h.env["CI_DEFAULT_BRANCH"] = "trunk"
	code := Execute(h.app, []string{"gate", "--ops", "heartbeat", "--dir", h.dir, "--ci", "gitlab"})
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
}

func TestGateOpsRefusedWhenNotDeclaredAtThisCommit(t *testing.T) {
	h, fp := opsHarness(t, "")
	if code := h.ops("heartbeat,nope"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	noPermitFile(t, h)
	if len(fp.sessions) != 0 || !strings.Contains(h.out.String(), "operation nope is not declared in glassops.yaml at this commit") {
		t.Fatalf("sessions %d, output:\n%s", len(fp.sessions), h.out)
	}
}

func TestGateOpsRefusedForOperationsOnDifferentTargets(t *testing.T) {
	h, fp := opsHarness(t, "")
	if code := h.ops("heartbeat,qa-check"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	noPermitFile(t, h)
	if len(fp.sessions) != 0 || !strings.Contains(h.out.String(), "different targets") {
		t.Fatalf("sessions %d, output:\n%s", len(fp.sessions), h.out)
	}
}

func TestGateOpsRefusedOnTierEphemeral(t *testing.T) {
	h, fp := opsHarness(t, "")
	if code := h.ops("scratch-check"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	noPermitFile(t, h)
	if len(fp.sessions) != 0 || !strings.Contains(h.out.String(), "tier ephemeral") {
		t.Fatalf("sessions %d, output:\n%s", len(fp.sessions), h.out)
	}
}

func TestGateOpsRefusedWithPlanFlagsAndWrongTarget(t *testing.T) {
	h, _ := opsHarness(t, "")
	for _, args := range [][]string{
		{"--ops", "heartbeat", "--plan", "plan.json"},
		{"--ops", "heartbeat", "--exec-command", "echo"},
		{"--ops", "heartbeat", "--deploy-command", `["x"]`},
		{"--ops", "heartbeat", "--target", "qa"},
		{"--ops", " "},
	} {
		if code := h.gate(args...); code != exitcode.Error {
			t.Fatalf("%v: exit %d, want 2. output:\n%s", args, code, h.out)
		}
		noPermitFile(t, h)
	}
	// With the matching --target the call is allowed.
	if code := h.gate("--ops", "heartbeat", "--target", "prod"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
}

func TestGateWithNeitherTargetNorOps(t *testing.T) {
	h, _ := opsHarness(t, "")
	if code := h.gate(); code != exitcode.Error || !strings.Contains(h.out.String(), "--target") {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
}

func TestGateOpsDirtyTreeAndWrongHeadAreDenied(t *testing.T) {
	h, _ := opsHarness(t, "")
	h.tools[opsStatus] = " M scripts/heartbeat.js\n"
	if code := h.ops("heartbeat"); code != exitcode.Fail {
		t.Fatalf("dirty: exit %d, want 1. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "tree"); p.Allow || !ok || c.Outcome != policy.Fail || !strings.Contains(c.Detail, "scripts/heartbeat.js") {
		t.Fatalf("allow %v, tree %+v", p.Allow, c)
	}
	h.tools[opsStatus] = ""
	h.tools[opsHead] = "1111111111111111111111111111111111111111\n"
	if code := h.ops("heartbeat"); code != exitcode.Fail {
		t.Fatalf("wrong head: exit %d, want 1. output:\n%s", code, h.out)
	}
}

// A config that git has no commit for was reviewed by nobody, so it denies.
func TestGateOpsUncommittedConfigIsDenied(t *testing.T) {
	h, _ := opsHarness(t, "")
	h.tools[opsConfigLogCmd] = ""
	if code := h.ops("heartbeat"); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	if c, ok := findCheck(readPermit(t, h).Checks, "config_commit"); !ok || c.Outcome != policy.Fail {
		t.Fatalf("config_commit = %+v", c)
	}
}

const blackoutToday = "policy:\n  blackouts:\n    - { from: \"2026-10-26\", to: \"2026-10-27\", tiers: [prod], reason: freeze }\n"

func TestGateOpsBlackoutDeniesByDefault(t *testing.T) {
	h, _ := opsHarness(t, blackoutToday)
	if code := h.ops("heartbeat"); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "blackout"); p.Allow || !ok || c.Outcome != policy.Fail {
		t.Fatalf("allow %v, blackout %+v", p.Allow, c)
	}
}

func TestGateOpsBlackoutCanBeSwitchedOff(t *testing.T) {
	h, _ := opsHarness(t, blackoutToday+"  operations:\n    blackout: false\n")
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if c, ok := findCheck(readPermit(t, h).Checks, "blackout"); !ok || c.Outcome != policy.Skipped || !strings.Contains(c.Detail, "policy.operations.blackout is off") {
		t.Fatalf("blackout = %+v", c)
	}
}

// A blackout that starts later today shortens the PERMIT's life, as it does for a deploy.
func TestGateOpsLifetimeCappedByBlackoutStart(t *testing.T) {
	h, _ := opsHarness(t, "policy:\n  blackouts:\n    - { from: \"2026-10-27\", to: \"2026-10-28\", tiers: [prod] }\n")
	h.app.Now = func() time.Time { return time.Date(2026, 10, 26, 23, 55, 0, 0, time.UTC) }
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if want := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC); !p.ExpiresAt.Equal(want) {
		t.Fatalf("expires %s, want the blackout start %s", p.ExpiresAt, want)
	}
	if h.result(t, "gate").Facts["gate.expires_at_blackout_start"] != true {
		t.Fatal("blackout cap not recorded")
	}
}

// 2026-10-26 is a Monday. This window is on Saturday, so the clock is outside it.
const saturdayWindow = "policy:\n  windows:\n    prod:\n      - { days: [sat], from: \"01:00\", to: \"02:00\", tz: UTC }\n"

func TestGateOpsWindowIgnoredByDefault(t *testing.T) {
	h, _ := opsHarness(t, saturdayWindow)
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if c, ok := findCheck(readPermit(t, h).Checks, "window"); !ok || c.Outcome != policy.Skipped {
		t.Fatalf("window = %+v", c)
	}
}

func TestGateOpsWindowAppliedWhenSwitchedOn(t *testing.T) {
	h, _ := opsHarness(t, saturdayWindow+"  operations:\n    window: true\n")
	if code := h.ops("heartbeat"); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "window.prod"); p.Allow || !ok || c.Outcome != policy.Fail {
		t.Fatalf("allow %v, window.prod %+v", p.Allow, c)
	}
}

// Inside a window that is switched on, the PERMIT expires when the window closes.
func TestGateOpsLifetimeCappedByWindowEnd(t *testing.T) {
	h, _ := opsHarness(t, "policy:\n  windows:\n    prod:\n      - { days: [mon], from: \"11:00\", to: \"12:10\", tz: UTC }\n  operations:\n    window: true\n")
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if want := time.Date(2026, 10, 26, 12, 10, 0, 0, time.UTC); !p.ExpiresAt.Equal(want) {
		t.Fatalf("expires %s, want the window end %s", p.ExpiresAt, want)
	}
	if h.result(t, "gate").Facts["gate.expires_at_window_end"] != true {
		t.Fatal("window cap not recorded")
	}
}

func TestGateOpsTTLApplied(t *testing.T) {
	h, _ := opsHarness(t, "policy:\n  permit_ttl: 90m\n  operations:\n    ttl: 20m\n")
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := readPermit(t, h).ExpiresAt.Sub(h.app.Now()); got != 20*time.Minute {
		t.Fatalf("lifetime %s, want policy.operations.ttl and not permit_ttl", got)
	}
}

const opsSoDConfig = "policy:\n  rules:\n    separation_of_duties:\n      tiers: [prod]\n"

// An operation without schedule_ok needs the approval facts a deploy needs. With no author, the
// rule fails, and a schedule_ok operation alone is approved by the reviewed config.
func TestGateOpsWithoutScheduleOKNeedsApproval(t *testing.T) {
	h, _ := opsHarness(t, opsSoDConfig)
	if code := h.ops("refresh"); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if c, ok := findCheck(p.Checks, "separation_of_duties"); p.Allow || !ok || c.Outcome != policy.Fail {
		t.Fatalf("allow %v, sod %+v", p.Allow, c)
	}
	if p.SeparationOfDuties == nil || p.SeparationOfDuties.Mode != "enforced" {
		t.Fatalf("sod %+v", p.SeparationOfDuties)
	}
	// The schedule_ok operation passes on the reviewed config, even with the rule configured.
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("heartbeat: exit %d, output:\n%s", code, h.out)
	}
	p = readPermit(t, h)
	if c, ok := findCheck(p.Checks, "separation_of_duties"); !p.Allow || !ok || c.Outcome != policy.Pass || c.Mechanism != "config_commit" {
		t.Fatalf("allow %v, sod %+v", p.Allow, c)
	}
}

// A guard mismatch still produces a signed deny PERMIT.
func TestGateOpsGuardMismatchDenies(t *testing.T) {
	h, fp := opsHarness(t, "")
	fp.describe = func(tg providers.Target) (providers.TargetInfo, error) {
		return providers.TargetInfo{ID: "00D00000000000ZZZZ", Kind: providers.KindProduction}, nil
	}
	if code := h.ops("heartbeat"); code == exitcode.OK {
		t.Fatalf("exit 0 on a guard mismatch. output:\n%s", h.out)
	}
	p := readPermit(t, h)
	if p.Allow {
		t.Fatalf("PERMIT allows after a guard mismatch: %+v", p)
	}
}

// gate removes an earlier PERMIT first, so a refusal never leaves an older one in place.
func TestGateOpsRemovesEarlierPermit(t *testing.T) {
	h, _ := opsHarness(t, "")
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if code := h.ops("nope"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2", code)
	}
	noPermitFile(t, h)
}

// A deploy gate writes permit.kind deploy into the facts, and no kind into the PERMIT.
func TestDeployGateRecordsPermitKindFactOnly(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	if code := h.gate("--target", "prod"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if k, _ := readFacts(t, h).String("permit.kind"); k != "deploy" {
		t.Fatalf("permit.kind fact = %q", k)
	}
	data, err := os.ReadFile(filepath.Join(h.dir, ".glassops", "permit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"operations"`) || strings.Contains(string(data), "\"kind\": \"operations\"") {
		t.Fatalf("a deploy PERMIT carries operations fields:\n%s", data)
	}
	if p := readPermit(t, h); p.Kind != "" || p.KindOf() != "deploy" {
		t.Fatalf("kind %q", p.Kind)
	}
}

// A person's approval of a run of schedule_ok operations is recorded as evidence, never
// required (B-019). The reviewed config stays the approval.
func TestGateOpsRecordsAnApprovalOfAScheduleOKRun(t *testing.T) {
	h, _ := opsHarness(t, "")
	gs := newGitHubServer(t, defaultRoutes())
	h.useAPI(gs)
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	s := p.SeparationOfDuties
	if s == nil || s.Mode != "reviewed_config" || s.Mechanism != "config_commit:"+opsConfigCommit || s.Approver != "rdbumstead" {
		t.Fatalf("sod %+v", s)
	}
	c, ok := findCheck(p.Checks, "separation_of_duties")
	if !ok || c.Outcome != policy.Pass || c.Mechanism != "config_commit" ||
		!strings.Contains(c.Detail, "on main is the approval") ||
		!strings.Contains(c.Detail, "rdbumstead also approved this run in environment glassops-deploy") {
		t.Fatalf("separation_of_duties = %+v", c)
	}
	if got := readFacts(t, h).Approvals(); len(got) != 1 || got[0].Approver != "rdbumstead" {
		t.Fatalf("ci.approvals fact %+v", got)
	}
	// Only the run's approvals are read, not the pull request.
	for _, hit := range gs.hits {
		if !strings.HasSuffix(hit, "/approvals") {
			t.Fatalf("gate --ops read %s, want only the run approvals", hit)
		}
	}
}

// A scheduled run has no person to approve it, so nothing is read.
func TestGateOpsScheduledRunReadsNoApprovals(t *testing.T) {
	h, _ := opsHarness(t, "")
	gs := newGitHubServer(t, defaultRoutes())
	h.useAPI(gs)
	h.env["GITHUB_EVENT_NAME"] = "schedule"
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if n := gs.count(); n != 0 {
		t.Fatalf("%d API calls on a scheduled run, want 0: %v", n, gs.hits)
	}
	if s := readPermit(t, h).SeparationOfDuties; s == nil || s.Approver != "" || s.Mode != "reviewed_config" {
		t.Fatalf("sod %+v", s)
	}
}

// A failed read is a warning and never denies, because the approval was never required.
func TestGateOpsApprovalReadFailureStillAllows(t *testing.T) {
	h, _ := opsHarness(t, "")
	routes := defaultRoutes()
	routes["/repos/"+gateRepo+"/actions/runs/"+gateRunID+"/approvals"] = "500 issue-labels.json"
	h.useAPI(newGitHubServer(t, routes))
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, want 0 with the approval read failing. output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if !p.Allow || p.SeparationOfDuties == nil || p.SeparationOfDuties.Approver != "" {
		t.Fatalf("allow %v sod %+v", p.Allow, p.SeparationOfDuties)
	}
	c, _ := findCheck(p.Checks, "separation_of_duties")
	if c.Outcome != policy.Pass || !strings.Contains(c.Detail, "approvals could not be read, so none is recorded") {
		t.Fatalf("separation_of_duties = %+v", c)
	}
	for _, ch := range p.Checks {
		if strings.HasPrefix(ch.Rule, "evidence.") {
			t.Fatalf("a failed optional read added %+v", ch)
		}
	}
	if !strings.Contains(h.out.String(), "::warning::gate: This run's approvals could not be read") {
		t.Fatalf("no warning annotation:\n%s", h.out)
	}
}

// With approval.environment set, only an approval in that environment is recorded.
func TestGateOpsApprovalInAnotherEnvironmentIsNotRecorded(t *testing.T) {
	h, _ := opsHarness(t, "policy:\n  rules:\n    separation_of_duties:\n      tiers: [prod]\n      approval:\n        environment: ops-approvals\n")
	h.useAPI(newGitHubServer(t, defaultRoutes()))
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if s := p.SeparationOfDuties; s == nil || s.Approver != "" {
		t.Fatalf("sod %+v, want no approver from environment glassops-deploy", s)
	}
	if c, _ := findCheck(p.Checks, "separation_of_duties"); strings.Contains(c.Detail, "also approved") {
		t.Fatalf("detail %q", c.Detail)
	}
}

// A rejected approval is not an approval, so it is not recorded. The fixtures are real
// captures, so this one review is served inline.
func TestGateOpsRejectedApprovalIsNotRecorded(t *testing.T) {
	h, _ := opsHarness(t, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+gateRepo+"/actions/runs/"+gateRunID+"/approvals" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`[{"user":{"login":"reviewer-one"},"state":"rejected","comment":"no","environments":[{"name":"glassops-deploy"}]}]`))
	}))
	t.Cleanup(srv.Close)
	h.env["GITHUB_TOKEN"] = syntheticToken
	h.env["GITHUB_API_URL"] = srv.URL
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if s := p.SeparationOfDuties; s == nil || s.Approver != "" {
		t.Fatalf("sod %+v, want no approver from a rejected review", s)
	}
	if got := readFacts(t, h).Approvals(); len(got) != 1 || got[0].State != "rejected" {
		t.Fatalf("the review read is still evidence in ci.approvals: %+v", got)
	}
}
