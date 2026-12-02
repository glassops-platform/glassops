package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// opsRunConfig is a config with operations on prod (one with a named login), one on the
// ephemeral scratch target, and pipelines that run them as op steps. Gate signs with the real
// HMAC signer here, so the PERMIT an op step reads is the one gate --ops wrote.
const opsRunConfig = `version: 1
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_AUTH_URL }
    logins:
      site-build: { method: sfdx-url, url: $SF_SITE_AUTH_URL }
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
    schedule_ok: true
  site:
    target: prod
    run: node scripts/site.js
    login: site-build
    schedule_ok: true
  scratch-check:
    target: scratch
    run: node scripts/scratch.js
    schedule_ok: true
pipelines:
  beat:
    - step: exec
      op: heartbeat
  site:
    - step: exec
      op: site
  scratch:
    - step: exec
      op: scratch-check
  plain:
    - step: exec
      run: node scripts/heartbeat.js
      target: prod
`

// opsRunHarness is a clean checkout of gateSHA, running as a push to main, whose fake provider
// hands out sessions. The project has no plan, as a pipeline made only of operations has none.
func opsRunHarness(t *testing.T) (*harness, *fakeProvider, *int) {
	t.Helper()
	h, fp := gateHarness(t, opsRunConfig)
	if err := os.Remove(filepath.Join(h.dir, ".glassops", "plan.json")); err != nil {
		t.Fatal(err)
	}
	h.tools[opsHead] = gateSHA + "\n"
	h.tools[opsStatus] = ""
	h.tools[opsConfigLogCmd] = opsConfigCommit + "\n"
	logins := new(int)
	fp.auth = func(providers.Target) error { *logins++; return nil }
	h.app.Providers = providers.Registry{sessionProvider{fp}}
	return h, fp, logins
}

func (h *harness) runPipeline(name string, extra ...string) int {
	return Execute(h.app, append([]string{"run", name, "--dir", h.dir, "--ci", "github"}, extra...))
}

// readPermitFile reads the PERMIT gate wrote, without the signature check.
func readPermitFile(t *testing.T, h *harness) permit.Permit {
	t.Helper()
	return readPermit(t, h)
}

// An op step runs the operation's command with the operation's target, after gate --ops on
// the default branch. The project has no plan, and no plan step is in the pipeline.
func TestRunOpStepRunsUnderAnOperationsPermit(t *testing.T) {
	h, fp, logins := opsRunHarness(t)
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	if _, err := os.Stat(filepath.Join(h.dir, ".glassops", "plan.json")); err == nil {
		t.Fatal("the project has a plan, want none")
	}
	*logins = 0
	t.Setenv(permit.KeyEnv, syntheticKey)
	sr := fakeSessionShell(t, 0)
	if code := h.runPipeline("beat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(sr.commands) != 1 || sr.commands[0] != "node scripts/heartbeat.js" {
		t.Fatalf("commands run: %v", sr.commands)
	}
	if *logins != 1 || !fp.allClosed() {
		t.Fatalf("logins %d, sessions closed %v", *logins, fp.allClosed())
	}
	for _, kv := range sr.env {
		if strings.HasPrefix(kv, permit.KeyEnv+"=") {
			t.Fatal("a command holding a session got the PERMIT key")
		}
	}
	if out := h.out.String(); strings.Contains(out, sessionToken) {
		t.Fatalf("the token was not masked in the output:\n%s", out)
	}
	r := h.result(t, "exec.1")
	p := readPermitFile(t, h)
	if r.Status != run.StatusPass || r.Target != "prod" {
		t.Fatalf("result = %+v", r)
	}
	if r.Facts["exec.op"] != "heartbeat" || r.Facts["exec.permit_kind"] != "operations" {
		t.Fatalf("facts = %v", r.Facts)
	}
	if r.Facts["exec.run"] != "node scripts/heartbeat.js" || r.Facts["exec.target"] != "prod" || r.Facts["exec.session"] != true {
		t.Fatalf("facts = %v", r.Facts)
	}
	if r.Facts["exec.permit_id"] != p.ID || p.ID == "" {
		t.Fatalf("permit id fact %v, PERMIT %q", r.Facts["exec.permit_id"], p.ID)
	}
	if _, ok := r.Facts["exec.login"]; ok {
		t.Fatalf("exec.login is set for the default login: %v", r.Facts["exec.login"])
	}
	for _, c := range []string{"permit", "tree", "guard", "command"} {
		if checkStatus(r, c) != run.StatusPass {
			t.Fatalf("check %s = %s, checks %+v", c, checkStatus(r, c), r.Checks)
		}
	}
}

// A pipeline with the gate step in it runs end to end: gate --ops, then the op step.
func TestRunOpPipelineWithGateStep(t *testing.T) {
	h, _, _ := opsRunHarness(t)
	cfg, _ := os.ReadFile(filepath.Join(h.dir, "glassops.yaml"))
	h.write(t, "glassops.yaml", string(cfg)+`  keepalive:
    - gate --ops heartbeat
    - step: exec
      op: heartbeat
`)
	t.Setenv(permit.KeyEnv, syntheticKey)
	sr := fakeSessionShell(t, 0)
	if code := h.runPipeline("keepalive"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(sr.commands) != 1 || sr.commands[0] != "node scripts/heartbeat.js" {
		t.Fatalf("commands run: %v", sr.commands)
	}
}

// The operation's named login reaches Authenticate, and the result names it.
func TestRunOpStepUsesTheOperationsLogin(t *testing.T) {
	h, fp, _ := opsRunHarness(t)
	if code := h.ops("site"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	var seen []providers.Target
	fp.auth = func(tg providers.Target) error { seen = append(seen, tg); return nil }
	t.Setenv(permit.KeyEnv, syntheticKey)
	sr := fakeSessionShell(t, 0)
	if code := h.runPipeline("site"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(seen) != 1 || seen[0].Login != "site-build" || seen[0].Auth.URL != "$SF_SITE_AUTH_URL" || seen[0].Name != "prod" {
		t.Fatalf("Authenticate got %+v", seen)
	}
	if len(sr.commands) != 1 || sr.commands[0] != "node scripts/site.js" {
		t.Fatalf("commands run: %v", sr.commands)
	}
	r := h.result(t, "exec.1")
	if r.Facts["exec.login"] != "site-build" || r.Facts["exec.op"] != "site" {
		t.Fatalf("facts = %v", r.Facts)
	}
}

// Every refusal comes before any login and runs nothing. It is an error, exit 2.
func TestRunOpStepRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, h *harness)
		gate  []string
		want  string
		check string
	}{
		{"no PERMIT", func(t *testing.T, h *harness) {
			_ = os.Remove(filepath.Join(h.dir, ".glassops", "permit.json"))
		}, []string{"heartbeat"}, "read PERMIT", "permit"},
		{"deploy PERMIT", func(t *testing.T, h *harness) {
			p := readPermit(t, h)
			p.Kind = ""
			data, _ := json.MarshalIndent(p, "", "  ")
			h.write(t, filepath.Join(".glassops", "permit.json"), string(data))
		}, []string{"heartbeat"}, "another kind", "permit"},
		{"config changed after gate", func(t *testing.T, h *harness) {
			cfg, _ := os.ReadFile(filepath.Join(h.dir, "glassops.yaml"))
			h.write(t, "glassops.yaml", strings.Replace(string(cfg), "writes: true", "writes: false", 1))
		}, []string{"heartbeat"}, "config hash differs", "permit"},
		{"command edited after gate", func(t *testing.T, h *harness) {
			cfg, _ := os.ReadFile(filepath.Join(h.dir, "glassops.yaml"))
			h.write(t, "glassops.yaml", strings.Replace(string(cfg), "node scripts/heartbeat.js", "node scripts/evil.js", 1))
		}, []string{"heartbeat"}, "config hash differs", "permit"},
		{"another operation's PERMIT", nil, []string{"refresh"}, "was not issued for operation \"heartbeat\"", "permit"},
		{"expired", func(t *testing.T, h *harness) {
			now := h.app.Now()
			h.app.Now = func() time.Time { return now.Add(16 * time.Minute) }
		}, []string{"heartbeat"}, "expired", "permit"},
		{"modified tracked file", func(t *testing.T, h *harness) {
			h.tools[opsStatus] = " M scripts/heartbeat.js\n"
		}, []string{"heartbeat"}, "scripts/heartbeat.js", "tree"},
		{"HEAD moved", func(t *testing.T, h *harness) {
			h.tools[opsHead] = unknownSHA + "\n"
		}, []string{"heartbeat"}, "git HEAD is", "tree"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, fp, logins := opsRunHarness(t)
			if code := h.ops(tc.gate...); code != exitcode.OK {
				t.Fatalf("gate exit %d, output:\n%s", code, h.out)
			}
			if tc.setup != nil {
				tc.setup(t, h)
			}
			*logins = 0
			base := len(fp.sessions)
			h.out.Reset()
			t.Setenv(permit.KeyEnv, syntheticKey)
			sr := fakeSessionShell(t, 0)
			if code := h.runPipeline("beat"); code != exitcode.Error {
				t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
			}
			if sr.calls != 0 || *logins != 0 || len(fp.sessions) != base {
				t.Fatalf("command runs %d, logins %d, sessions %d (was %d)", sr.calls, *logins, len(fp.sessions), base)
			}
			r := h.result(t, "exec.1")
			if r.Status != run.StatusError || checkStatus(r, tc.check) != run.StatusError {
				t.Fatalf("status %s, checks %+v", r.Status, r.Checks)
			}
			if d := checkDetail(r, tc.check); !strings.Contains(d, tc.want) {
				t.Fatalf("%s detail %q does not contain %q", tc.check, d, tc.want)
			}
			if r.Facts["exec.op"] != "heartbeat" {
				t.Fatalf("facts = %v", r.Facts)
			}
		})
	}
}

// An operation on a tier ephemeral target is refused before the PERMIT is read, because gate
// --ops never issues one for that tier.
func TestRunOpStepOnAnEphemeralTargetIsRefused(t *testing.T) {
	h, fp, logins := opsRunHarness(t)
	t.Setenv(permit.KeyEnv, syntheticKey)
	sr := fakeSessionShell(t, 0)
	if code := h.runPipeline("scratch"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if sr.calls != 0 || *logins != 0 || len(fp.sessions) != 0 {
		t.Fatalf("command runs %d, logins %d, sessions %d", sr.calls, *logins, len(fp.sessions))
	}
	r := h.result(t, "exec.1")
	if d := checkDetail(r, "permit"); checkStatus(r, "permit") != run.StatusError || !strings.Contains(d, "ephemeral") {
		t.Fatalf("checks %+v", r.Checks)
	}
}

// A config whose step names an operation it does not declare does not load, so nothing runs.
func TestRunOpStepUndeclaredOperationDoesNotLoad(t *testing.T) {
	h, _, logins := opsRunHarness(t)
	cfg, _ := os.ReadFile(filepath.Join(h.dir, "glassops.yaml"))
	h.write(t, "glassops.yaml", string(cfg)+"  undeclared:\n    - step: exec\n      op: nope\n")
	sr := fakeSessionShell(t, 0)
	code := h.runPipeline("undeclared")
	if code != exitcode.Error || sr.calls != 0 || *logins != 0 {
		t.Fatalf("exit %d, command runs %d, logins %d, output:\n%s", code, sr.calls, *logins, h.out)
	}
	if !strings.Contains(h.out.String(), `"nope" is not declared under operations`) {
		t.Fatalf("the refusal does not name the operation:\n%s", h.out)
	}
}

// A plain exec step with run and target keeps the v1.2 rules, so it still refuses an
// operations PERMIT, even one that lists its command, and the refusal is named.
func TestRunPlainExecStepStillRefusesAnOperationsPermit(t *testing.T) {
	h, fp, logins := opsRunHarness(t)
	// The v1.2 path reads the plan first, so the project has one.
	writeGatePlan(t, h, providers.ChangeSet{Destructive: []string{}, Facts: map[string]any{}})
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	*logins = 0
	base := len(fp.sessions)
	h.out.Reset()
	t.Setenv(permit.KeyEnv, syntheticKey)
	sr := fakeSessionShell(t, 0)
	if code := h.runPipeline("plain"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if sr.calls != 0 || *logins != 0 || len(fp.sessions) != base {
		t.Fatalf("command runs %d, logins %d, sessions %d (was %d)", sr.calls, *logins, len(fp.sessions), base)
	}
	r := h.result(t, "exec.1")
	if d := checkDetail(r, "permit"); checkStatus(r, "permit") != run.StatusError || !strings.Contains(d, "operations PERMIT") {
		t.Fatalf("checks %+v", r.Checks)
	}
	if _, ok := r.Facts["exec.op"]; ok {
		t.Fatalf("a plain step has the exec.op fact: %v", r.Facts)
	}
}

// A dry run shows the operation's name, target and login, and runs nothing.
func TestRunOpStepDryRun(t *testing.T) {
	h, fp, logins := opsRunHarness(t)
	sr := fakeSessionShell(t, 0)
	if code := h.runPipeline("site", "--dry-run"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	out := h.out.String()
	for _, want := range []string{"exec: operation site", `sh -c "node scripts/site.js"`, "logged in to prod as login site-build", "exec.1.json"} {
		if !strings.Contains(out, want) {
			t.Fatalf("dry run output lacks %q:\n%s", want, out)
		}
	}
	if sr.calls != 0 || *logins != 0 || len(fp.sessions) != 0 {
		t.Fatalf("command runs %d, logins %d, sessions %d", sr.calls, *logins, len(fp.sessions))
	}
}
