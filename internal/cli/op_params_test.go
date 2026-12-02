package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// paramsRunConfig has list run operations with params: an enum, a file and a pattern with a
// default, and one string run operation. Each is schedule_ok, so gate needs no approval.
const paramsRunConfig = `version: 1
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_AUTH_URL }
operations:
  publish-site:
    target: prod
    run: [sf, community, publish, --name, "{site}", --json]
    params:
      site: { enum: [Portfolio, Docs] }
    writes: true
    schedule_ok: true
  run-apex:
    target: prod
    run: [sf, apex, run, --file, "{script}", --json]
    params:
      script: { file: true, pattern: '^scripts/apex/[a-z0-9-]+\.apex$' }
    schedule_ok: true
  note:
    target: prod
    run: [node, scripts/note.js, "--text={text}"]
    params:
      text: { pattern: '.+', default: hello }
    schedule_ok: true
  heartbeat:
    target: prod
    run: node scripts/heartbeat.js
    schedule_ok: true
pipelines:
  publish:
    - step: exec
      op: publish-site
  apex:
    - step: exec
      op: run-apex
`

const (
	apexScript = "scripts/apex/fix-owner.apex"
	apexBlob   = "8ab686eafeb1f44702738c8b0f24f2567c36da6d"
	otherBlob  = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
)

func lsTreeKey(rev, path string) string { return "git ls-tree -z " + rev + " -- " + path }
func hashObjectKey(path string) string  { return "git hash-object --no-filters -- " + path }
func lsTreeLine(blob, path string) string {
	return "100644 blob " + blob + "\t" + path + "\x00"
}

// paramsHarness is a clean checkout of gateSHA on main, signing with the real HMAC signer,
// whose fake provider hands out sessions. apexScript is tracked at the commit and at HEAD and is
// unchanged in the working tree.
func paramsHarness(t *testing.T) (*harness, *fakeProvider, *int) {
	t.Helper()
	h, fp := gateHarness(t, paramsRunConfig)
	if err := os.Remove(filepath.Join(h.dir, ".glassops", "plan.json")); err != nil {
		t.Fatal(err)
	}
	h.tools[opsHead] = gateSHA + "\n"
	h.tools[opsStatus] = ""
	h.tools[opsConfigLogCmd] = opsConfigCommit + "\n"
	h.tools[lsTreeKey(gateSHA, apexScript)] = lsTreeLine(apexBlob, apexScript)
	h.tools[lsTreeKey("HEAD", apexScript)] = lsTreeLine(apexBlob, apexScript)
	h.tools[hashObjectKey(apexScript)] = apexBlob + "\n"
	logins := new(int)
	fp.auth = func(providers.Target) error { *logins++; return nil }
	h.app.Providers = providers.Registry{sessionProvider{fp}}
	return h, fp, logins
}

type argvRun struct {
	calls int
	argv  [][]string
	env   []string
}

// fakeSessionArgv replaces sessionArgvRunner. The program prints a token shaped value and exits
// code. Neither shell runner may be used for a list run.
func fakeSessionArgv(t *testing.T, code int) *argvRun {
	t.Helper()
	ar := &argvRun{}
	saved, savedShell, savedPlain := sessionArgvRunner, sessionShellRunner, shellRunner
	t.Cleanup(func() { sessionArgvRunner, sessionShellRunner, shellRunner = saved, savedShell, savedPlain })
	sessionArgvRunner = func(_ context.Context, _ string, env []string, argv []string, stdout, _ io.Writer) (int, error) {
		ar.calls++
		ar.env = env
		ar.argv = append(ar.argv, append([]string(nil), argv...))
		io.WriteString(stdout, "token "+sessionToken+"\n")
		return code, nil
	}
	sessionShellRunner = func(context.Context, string, []string, string, io.Writer, io.Writer) (int, error) {
		t.Fatal("a list run went through sh -c")
		return -1, nil
	}
	shellRunner = sessionShellRunner
	return ar
}

func (h *harness) op(name string, extra ...string) int {
	return Execute(h.app, append([]string{"op", name, "--dir", h.dir, "--ci", "github"}, extra...))
}

func TestGateOpsBindsParamValues(t *testing.T) {
	h, _, _ := paramsHarness(t)
	if code := h.ops("publish-site", "--param", "publish-site.site=Portfolio"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	want := []string{"sf", "community", "publish", "--name", "Portfolio", "--json"}
	if !p.Allow || len(p.ExecCommandsSHA256) != 1 || p.ExecCommandsSHA256[0] != permit.ArgvDigest(want) {
		t.Fatalf("PERMIT allow %v, digests %v", p.Allow, p.ExecCommandsSHA256)
	}
	if v := p.OperationParams["publish-site"]["site"]; v.Value != "Portfolio" || v.Blob != "" {
		t.Fatalf("operation_params %+v", p.OperationParams)
	}
	c, ok := findCheck(p.Checks, "command.publish-site")
	if !ok || c.Outcome != policy.Pass || !strings.Contains(c.Detail, `["sf","community","publish","--name","Portfolio","--json"]`) {
		t.Fatalf("command check %+v", c)
	}
	if v, _ := readFacts(t, h).String("permit.params.publish-site.site"); v != "Portfolio" {
		t.Fatalf("permit.params fact = %q", v)
	}
	r := h.result(t, "gate")
	pp, _ := r.Facts["gate.operation_params"].(map[string]any)
	if site, _ := pp["publish-site"].(map[string]any)["site"].(string); site != "Portfolio" {
		t.Fatalf("gate.operation_params = %v", r.Facts["gate.operation_params"])
	}
	// The short form is the same value when one operation is named.
	h.out.Reset()
	if code := h.ops("publish-site", "--param", "site=Portfolio"); code != exitcode.OK {
		t.Fatalf("short form exit %d, output:\n%s", code, h.out)
	}
	if p2 := readPermit(t, h); p2.ExecCommandsSHA256[0] != p.ExecCommandsSHA256[0] {
		t.Fatal("the short form bound another command")
	}
}

// A param's default is used when no --param gives one, and the PERMIT records it. A string run
// operation in the same PERMIT keeps its v1.3 digest.
func TestGateOpsUsesTheDefaultAndKeepsStringRuns(t *testing.T) {
	h, _, _ := paramsHarness(t)
	if code := h.ops("note,heartbeat"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if v := p.OperationParams["note"]["text"].Value; v != "hello" {
		t.Fatalf("operation_params %+v", p.OperationParams)
	}
	if _, ok := p.OperationParams["heartbeat"]; ok {
		t.Fatal("a string run operation has params")
	}
	wantDigests := []string{permit.ArgvDigest([]string{"node", "scripts/note.js", "--text=hello"}), permit.ExecCommandDigest("node scripts/heartbeat.js")}
	slices.Sort(wantDigests)
	if !slices.Equal(p.ExecCommandsSHA256, wantDigests) {
		t.Fatalf("digests %v, want %v", p.ExecCommandsSHA256, wantDigests)
	}
}

// Every bad or missing value stops gate with exit 2 before any rule runs, with no PERMIT.
func TestGateOpsParamRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		setup func(h *harness)
		want  string
	}{
		{"value outside the enum", []string{"publish-site", "--param", "site=Evil"}, nil, "not one of"},
		{"missing value with no default", []string{"publish-site"}, nil, "needs --param publish-site.site=<value>"},
		{"value starting with -", []string{"note", "--param", "text=--target-org=other"}, nil, "starts with -"},
		{"value too long", []string{"note", "--param", "text=" + strings.Repeat("a", 257)}, nil, "the limit is 256"},
		{"unknown param", []string{"publish-site", "--param", "site=Portfolio", "--param", "name=x"}, nil, "has no param name"},
		{"param for a string run", []string{"heartbeat", "--param", "x=y"}, nil, "takes no params"},
		{"param for an operation not named", []string{"publish-site", "--param", "note.text=x", "--param", "site=Portfolio"}, nil, "is not named by --ops"},
		{"short form with two operations", []string{"publish-site,note", "--param", "site=Portfolio"}, nil, "names more than one operation"},
		{"given twice", []string{"publish-site", "--param", "site=Portfolio", "--param", "publish-site.site=Docs"}, nil, "more than once"},
		{"no =", []string{"publish-site", "--param", "site"}, nil, "is not <operation>.<param>=<value>"},
		{"file not tracked", []string{"run-apex", "--param", "script=scripts/apex/new-one.apex"}, func(h *harness) {
			// git ls-tree prints nothing for a path the commit does not hold.
			h.tools[lsTreeKey(gateSHA, "scripts/apex/new-one.apex")] = ""
		}, "is not tracked in git"},
		{"file modified in the working tree", []string{"run-apex", "--param", "script=" + apexScript}, func(h *harness) {
			h.tools[hashObjectKey(apexScript)] = otherBlob + "\n"
		}, "differs from"},
		{"file is a symlink", []string{"run-apex", "--param", "script=" + apexScript}, func(h *harness) {
			h.tools[lsTreeKey(gateSHA, apexScript)] = "120000 blob " + apexBlob + "\t" + apexScript + "\x00"
		}, "not a regular file"},
		{"file outside the pattern", []string{"run-apex", "--param", "script=scripts/other.apex"}, nil, "does not match"},
		{"file with ..", []string{"run-apex", "--param", "script=scripts/apex/../../x.apex"}, nil, "does not match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, logins := paramsHarness(t)
			if tc.setup != nil {
				tc.setup(h)
			}
			if code := h.ops(tc.args...); code != exitcode.Error {
				t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
			}
			noPermitFile(t, h)
			if *logins != 0 {
				t.Fatalf("logged in %d times before the values were checked", *logins)
			}
			r := h.result(t, "gate")
			if d := checkDetail(r, "params"); checkStatus(r, "params") != run.StatusError || !strings.Contains(d, tc.want) {
				t.Fatalf("params check %q (%s), want %q", d, checkStatus(r, "params"), tc.want)
			}
		})
	}
}

// --param belongs to --ops.
func TestGateParamNeedsOps(t *testing.T) {
	h, _, _ := paramsHarness(t)
	if code := h.gate("--target", "prod", "--param", "site=Portfolio"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2", code)
	}
	if !strings.Contains(h.out.String(), "needs --ops") {
		t.Fatalf("output:\n%s", h.out)
	}
}

// A file param records the file's blob at the commit, and the op step checks it at HEAD.
func TestFileParamBlobIsBoundAndChecked(t *testing.T) {
	h, _, logins := paramsHarness(t)
	if code := h.ops("run-apex", "--param", "script="+apexScript); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	if v := p.OperationParams["run-apex"]["script"]; v.Value != apexScript || v.Blob != apexBlob {
		t.Fatalf("operation_params %+v", p.OperationParams)
	}
	data, _ := os.ReadFile(filepath.Join(h.dir, ".glassops", "permit.json"))
	if !strings.Contains(string(data), `"blob": "`+apexBlob+`"`) {
		t.Fatalf("the PERMIT file does not record the blob:\n%s", data)
	}
	t.Setenv(permit.KeyEnv, syntheticKey)

	ar := fakeSessionArgv(t, 0)
	if code := h.runPipeline("apex"); code != exitcode.OK {
		t.Fatalf("run exit %d, output:\n%s", code, h.out)
	}
	if len(ar.argv) != 1 || !slices.Equal(ar.argv[0], []string{"sf", "apex", "run", "--file", apexScript, "--json"}) {
		t.Fatalf("argv %q", ar.argv)
	}
	if checkStatus(h.result(t, "exec.1"), "files") != run.StatusPass {
		t.Fatalf("checks %+v", h.result(t, "exec.1").Checks)
	}

	// The file changed at HEAD or in the working tree after gate: nothing runs.
	for name, setup := range map[string]func(){
		"blob at HEAD": func() { h.tools[lsTreeKey("HEAD", apexScript)] = lsTreeLine(otherBlob, apexScript) },
		"working copy": func() { h.tools[hashObjectKey(apexScript)] = otherBlob + "\n" },
		"untracked":    func() { h.tools[lsTreeKey("HEAD", apexScript)] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			saved := map[string]string{}
			for k, v := range h.tools {
				saved[k] = v
			}
			t.Cleanup(func() {
				for k := range h.tools {
					delete(h.tools, k)
				}
				for k, v := range saved {
					h.tools[k] = v
				}
			})
			setup()
			*logins = 0
			before := ar.calls
			if code := h.runPipeline("apex"); code != exitcode.Error {
				t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
			}
			if ar.calls != before || *logins != 0 {
				t.Fatalf("command runs %d (was %d), logins %d", ar.calls, before, *logins)
			}
			if r := h.result(t, "exec.1"); checkStatus(r, "files") != run.StatusError {
				t.Fatalf("checks %+v", r.Checks)
			}
		})
	}
}

// The op step runs the argv the PERMIT's values make, with the session, no shell and no PERMIT
// key, and records what it ran.
func TestOpStepRunsTheArgvFromThePermit(t *testing.T) {
	h, fp, logins := paramsHarness(t)
	if code := h.ops("publish-site", "--param", "site=Docs"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	*logins = 0
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)
	if code := h.runPipeline("publish"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	want := []string{"sf", "community", "publish", "--name", "Docs", "--json"}
	if ar.calls != 1 || !slices.Equal(ar.argv[0], want) {
		t.Fatalf("argv %q", ar.argv)
	}
	if *logins != 1 || !fp.allClosed() {
		t.Fatalf("logins %d, closed %v", *logins, fp.allClosed())
	}
	if !slices.Contains(ar.env, "SF_TARGET_ORG=glassops-target") {
		t.Fatalf("no session env: %v", ar.env)
	}
	for _, kv := range ar.env {
		if strings.HasPrefix(kv, permit.KeyEnv+"=") {
			t.Fatal("the command got the PERMIT key")
		}
	}
	if strings.Contains(h.out.String(), sessionToken) {
		t.Fatalf("the token was not masked:\n%s", h.out)
	}
	r := h.result(t, "exec.1")
	if r.Facts["exec.argv_sha256"] != permit.ArgvDigest(want) {
		t.Fatalf("facts %v", r.Facts)
	}
	if _, ok := r.Facts["exec.run"]; ok {
		t.Fatalf("a list run has exec.run: %v", r.Facts["exec.run"])
	}
	if got, _ := json.Marshal(r.Facts["exec.argv"]); string(got) != `["sf","community","publish","--name","Docs","--json"]` {
		t.Fatalf("exec.argv = %s", got)
	}
	if ps, _ := r.Facts["op.params"].(map[string]any); ps["site"] != "Docs" {
		t.Fatalf("op.params = %v", r.Facts["op.params"])
	}
	if d := checkDetail(r, "permit"); !strings.Contains(d, `site="Docs"`) {
		t.Fatalf("permit detail %q", d)
	}
	if d := checkDetail(r, "command"); !strings.Contains(d, `["sf","community","publish","--name","Docs","--json"]: exit 0`) {
		t.Fatalf("command detail %q", d)
	}
}

// glassops op runs the same way as the op step, writes op.<name>.json, and takes no values of its
// own: --param is not a flag of op.
func TestOpCommandRunsAGatedOperation(t *testing.T) {
	h, fp, logins := paramsHarness(t)
	if code := h.ops("publish-site", "--param", "site=Portfolio"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	gateFile := filepath.Join(h.dir, ".glassops", "results", "gate.json")
	gateBefore, _ := os.ReadFile(gateFile)
	*logins = 0
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)

	if code := h.op("publish-site", "--param", "site=Docs"); code != exitcode.Error || ar.calls != 0 {
		t.Fatalf("--param was taken: exit %d, runs %d", code, ar.calls)
	}

	if code := h.op("publish-site"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if ar.calls != 1 || !slices.Equal(ar.argv[0], []string{"sf", "community", "publish", "--name", "Portfolio", "--json"}) {
		t.Fatalf("argv %q", ar.argv)
	}
	if *logins != 1 || !fp.allClosed() {
		t.Fatalf("logins %d, closed %v", *logins, fp.allClosed())
	}
	r := h.result(t, "op.publish-site")
	if r.Status != run.StatusPass || r.Target != "prod" || r.Facts["exec.op"] != "publish-site" || r.Facts["exec.permit_kind"] != "operations" {
		t.Fatalf("result %+v", r)
	}
	if ps, _ := r.Facts["op.params"].(map[string]any); ps["site"] != "Portfolio" {
		t.Fatalf("op.params = %v", r.Facts["op.params"])
	}
	for _, c := range []string{"permit", "tree", "guard", "command"} {
		if checkStatus(r, c) != run.StatusPass {
			t.Fatalf("check %s = %s", c, checkStatus(r, c))
		}
	}
	// op never gates: the gate result is untouched.
	if after, _ := os.ReadFile(gateFile); string(after) != string(gateBefore) {
		t.Fatal("glassops op wrote a gate result")
	}

	// A failing command is a fail, exit 1.
	ar2 := fakeSessionArgv(t, 4)
	if code := h.op("publish-site"); code != exitcode.Fail || ar2.calls != 1 {
		t.Fatalf("exit %d, runs %d", code, ar2.calls)
	}
}

func TestOpCommandRefusesWithNoPermit(t *testing.T) {
	h, fp, logins := paramsHarness(t)
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)
	if code := h.op("publish-site"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if ar.calls != 0 || *logins != 0 || len(fp.sessions) != 0 {
		t.Fatalf("runs %d, logins %d, sessions %d", ar.calls, *logins, len(fp.sessions))
	}
	noPermitFile(t, h)
	r := h.result(t, "op.publish-site")
	if d := checkDetail(r, "permit"); !strings.Contains(d, "never gates") || !strings.Contains(d, "gate --ops publish-site") {
		t.Fatalf("permit detail %q", d)
	}
	if _, err := os.Stat(filepath.Join(h.dir, ".glassops", "results", "gate.json")); err == nil {
		t.Fatal("glassops op gated")
	}
	// A name that could leave the results dir is refused before anything is written.
	if code := h.op("../evil"); code != exitcode.Error {
		t.Fatalf("exit %d", code)
	}
}

// A PERMIT for publish-site with Portfolio cannot be used for another value: a value edited in
// the file fails the signature, and the run never sees it.
func TestOpStepRefusesAnEditedValue(t *testing.T) {
	h, _, logins := paramsHarness(t)
	if code := h.ops("publish-site", "--param", "site=Portfolio"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	path := filepath.Join(h.dir, ".glassops", "permit.json")
	data, _ := os.ReadFile(path)
	h.write(t, filepath.Join(".glassops", "permit.json"), strings.Replace(string(data), `"site": "Portfolio"`, `"site": "Docs"`, 1))
	*logins = 0
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)
	if code := h.runPipeline("publish"); code != exitcode.Error || ar.calls != 0 || *logins != 0 {
		t.Fatalf("exit %d, runs %d, logins %d", code, ar.calls, *logins)
	}
	if d := checkDetail(h.result(t, "exec.1"), "permit"); !strings.Contains(d, "signature") {
		t.Fatalf("permit detail %q", d)
	}
}

func TestOpStepDryRunShowsTheArgvTemplate(t *testing.T) {
	h, _, _ := paramsHarness(t)
	ar := fakeSessionArgv(t, 0)
	if code := h.runPipeline("publish", "--dry-run"); code != exitcode.OK {
		t.Fatalf("exit %d", code)
	}
	if out := h.out.String(); !strings.Contains(out, `argv ["sf","community","publish","--name","{site}","--json"], values from the PERMIT for site, logged in to prod`) {
		t.Fatalf("dry run:\n%s", out)
	}
	if ar.calls != 0 {
		t.Fatal("a dry run ran the command")
	}
}

// permit verify of an operations PERMIT with values shows them and the command.
func TestPermitVerifyShowsParamValues(t *testing.T) {
	h, _, _ := paramsHarness(t)
	if code := h.ops("publish-site", "--param", "site=Portfolio"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	if code := h.verifyPermit("prod"); code != exitcode.OK {
		t.Fatalf("permit verify exit %d, output:\n%s", code, h.out)
	}
	r := h.result(t, "permit-verify")
	if d := checkDetail(r, "permit"); !strings.Contains(d, `publish-site (site="Portfolio") as ["sf","community","publish","--name","Portfolio","--json"]`) {
		t.Fatalf("permit detail %q", d)
	}
	pp, _ := r.Facts["permit.params"].(map[string]any)
	if pp["publish-site"].(map[string]any)["site"] != "Portfolio" {
		t.Fatalf("permit.params = %v", r.Facts["permit.params"])
	}
	// The same PERMIT after the template changed is refused.
	cfg, _ := os.ReadFile(filepath.Join(h.dir, "glassops.yaml"))
	h.write(t, "glassops.yaml", strings.Replace(string(cfg), `--name, "{site}"`, `--name, "{site}", --force`, 1))
	if code := h.verifyPermit("prod"); code != exitcode.Fail {
		t.Fatalf("exit %d after the template changed, want 1", code)
	}
}

// The real argv runner hands each value to the program as one argument. Shell syntax in a value
// reaches the program literally. The program is this test binary standing in for sf.
func TestArgvRunnerPassesValuesLiterally(t *testing.T) {
	if os.Getenv("GLASSOPS_ARGV_HELPER_OUT") != "" {
		t.Skip("running as the helper")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	value := `a; touch pwned | echo $(id) && 'q' "d" {x} * > out` + "`id`"
	h, _, _ := paramsHarness(t)
	h.write(t, "glassops.yaml", `version: 1
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_AUTH_URL }
operations:
  echo:
    target: prod
    run: ['`+exe+`', '-test.run=^TestArgvHelperProcess$', '--', "{v}", "x={v}"]
    params:
      v: { pattern: '.+' }
    schedule_ok: true
pipelines:
  echo:
    - step: exec
      op: echo
`)
	if code := h.ops("echo", "--param", "v="+value); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	out := filepath.Join(t.TempDir(), "argv.json")
	t.Setenv("GLASSOPS_ARGV_HELPER_OUT", out)
	t.Setenv(permit.KeyEnv, syntheticKey)
	if code := h.runPipeline("echo"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the helper did not run: %v\noutput:\n%s", err, h.out)
	}
	var got []string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{value, "x=" + value}) {
		t.Fatalf("the program got %q", got)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "pwned")); err == nil {
		t.Fatal("a shell ran the value")
	}
}

// TestArgvHelperProcess is the program TestArgvRunnerPassesValuesLiterally runs. It writes the
// arguments after -- to the file GLASSOPS_ARGV_HELPER_OUT names.
func TestArgvHelperProcess(t *testing.T) {
	out := os.Getenv("GLASSOPS_ARGV_HELPER_OUT")
	if out == "" {
		return
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	data, _ := json.Marshal(args)
	_ = os.WriteFile(out, data, 0o644)
	os.Exit(0)
}
