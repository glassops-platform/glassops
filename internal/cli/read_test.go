package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

const (
	readPR       = 7
	readPRHead   = "abcdef0123456789abcdef0123456789abcdef01"
	readDataPath = "artifacts/reads.json"
	readDataBody = `[{"call":"site.home","params":{}}]`
	readClassSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// readConfig has a prod target with a read-only login, its inspector, a read operation that
// takes a data param, a second read operation, and an ordinary operation. policy is appended.
func readConfig(permitBlock, extra string) string {
	return `version: 1
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_AUTH_URL }
    reserve: { api_requests: 0.4 }
    logins:
      site-build:
        method: sfdx-url
        url: $SF_SITE_AUTH_URL
        read_only:
          inspector: inspector
          apex: [SiteExportResource]
          allow_write: [Audit_Log__c]
      inspector:
        method: sfdx-url
        url: $SF_INSPECT_AUTH_URL
operations:
  site-export:
    target: prod
    login: site-build
    read: true
    run: [node, web/read.mjs, "{reads}"]
    params:
      reads: { data: true, max_bytes: 65536, format: json }
  other-read:
    target: prod
    login: site-build
    read: true
    run: [node, web/other.mjs]
  heartbeat:
    target: prod
    run: node scripts/heartbeat.js
    schedule_ok: true
policy:
` + permitBlock + extra
}

const readSigstorePermit = "  permit:\n    signing: sigstore\n    identity: " + sigstoreIdentity + "\n    issuer: https://token.actions.githubusercontent.com\n"

// readEnv is a clean checkout of gateSHA on main with the real Sigstore signing code, driven by a
// fake cosign, a fake GitHub API for the pull request and a fake provider.
type readEnv struct {
	*harness
	fp *fakeProvider

	mu sync.Mutex
	pr struct {
		state, head string
		fork        bool
		labels      []string
	}
	facts  providers.ReadOnlyFacts
	rsv    providers.ReserveResult
	rsvErr error
	// logins records the login of every sign in, in order.
	logins []string
	// inspected records the logins of the inspector and the subject of each ReadOnlyFacts call.
	inspected [][2]string
	reads     int
}

func newReadEnv(t *testing.T, permitBlock, extra string) *readEnv {
	t.Helper()
	fakeCosignOnPath(t)
	h, fp := gateHarness(t, readConfig(permitBlock, extra))
	delete(h.env, permit.KeyEnv)
	if err := os.Remove(filepath.Join(h.dir, ".glassops", "plan.json")); err != nil {
		t.Fatal(err)
	}
	h.tools[opsHead] = gateSHA + "\n"
	h.tools[opsStatus] = ""
	h.tools[opsConfigLogCmd] = opsConfigCommit + "\n"
	h.write(t, readDataPath, readDataBody)

	e := &readEnv{harness: h, fp: fp}
	e.pr.state, e.pr.head = "open", readPRHead
	e.facts = providers.ReadOnlyFacts{
		APIEnabled: true,
		Code:       []providers.ExecutableCode{{Type: providers.CodeApex, Name: "SiteExportResource", SHA256: readClassSHA}},
	}
	e.rsv = providers.ReserveResult{Remaining: 70, Max: 100, Floor: 40, Detail: "70 of 100 daily requests left, reserve 40"}

	fp.auth = func(tg providers.Target) error {
		e.mu.Lock()
		e.logins = append(e.logins, tg.Login)
		e.mu.Unlock()
		return nil
	}
	fp.readOnly = func(insp, subj providers.Session) (providers.ReadOnlyFacts, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.reads++
		e.inspected = append(e.inspected, [2]string{insp.Target().Login, subj.Target().Login})
		return e.facts, nil
	}
	fp.apiReserve = func(insp providers.Session, _ providers.ReserveRequest) (providers.ReserveResult, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if insp.Target().Login != "inspector" {
			return providers.ReserveResult{}, fmt.Errorf("the reserve was read as login %q, not the inspector", insp.Target().Login)
		}
		return e.rsv, e.rsvErr
	}
	h.app.Providers = providers.Registry{sessionProvider{fp}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+syntheticToken || r.URL.Path != fmt.Sprintf("/repos/%s/pulls/%d", gateRepo, readPR) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		head := gateRepo
		if e.pr.fork {
			head = "someone/fork"
		}
		var labels []string
		for _, l := range e.pr.labels {
			labels = append(labels, fmt.Sprintf(`{"name":%q}`, l))
		}
		fmt.Fprintf(w, `{"number":%d,"state":%q,"head":{"sha":%q,"repo":{"full_name":%q}},"base":{"repo":{"full_name":%q}},"labels":[%s]}`,
			readPR, e.pr.state, e.pr.head, head, gateRepo, strings.Join(labels, ","))
	}))
	t.Cleanup(srv.Close)
	h.env["GITHUB_TOKEN"] = syntheticToken
	h.env["GITHUB_API_URL"] = srv.URL
	return e
}

func (e *readEnv) gateRead(extra ...string) int {
	args := append([]string{"--read", "site-export", "--pr", fmt.Sprint(readPR), "--pr-head", readPRHead, "--param", "reads=" + readDataPath}, extra...)
	return e.gate(args...)
}

func (e *readEnv) mustGate(t *testing.T) permit.Permit {
	t.Helper()
	if code := e.gateRead(); code != exitcode.OK {
		t.Fatalf("gate --read exit %d, output:\n%s", code, e.out)
	}
	p := readPermit(t, e.harness)
	if !p.Allow {
		t.Fatalf("PERMIT denies:\n%s", e.out)
	}
	return p
}

func (e *readEnv) opRun(t *testing.T, name string) (int, *argvRun) {
	t.Helper()
	ar := fakeSessionArgv(t, 0)
	e.out.Reset()
	return e.op(name), ar
}

func denied(t *testing.T, e *readEnv, code int, rule string) permit.Permit {
	t.Helper()
	if code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, e.out)
	}
	p := readPermit(t, e.harness)
	c, ok := findCheck(p.Checks, rule)
	if p.Allow || !ok || !c.Outcome.Denies() {
		t.Fatalf("want a deny on %s, got allow=%v check=%+v", rule, p.Allow, c)
	}
	return p
}

func TestReadGateAllowsAndRecordsTheProof(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	p := e.mustGate(t)
	if p.Kind != permit.KindRead || p.Signature.Alg != permit.SigstoreAlgorithm || p.PlanSHA256 != "" {
		t.Fatalf("PERMIT %+v", p)
	}
	if p.PullRequest == nil || p.PullRequest.Number != readPR || p.PullRequest.HeadSHA != readPRHead || p.PullRequest.Fork {
		t.Fatalf("pull_request %+v", p.PullRequest)
	}
	if ro := p.ReadOnly; ro == nil || ro.Login != "site-build" || len(ro.Code) != 1 || ro.Code[0].SHA256 != readClassSHA {
		t.Fatalf("read_only %+v", p.ReadOnly)
	}
	if p.Reserve == nil || p.Reserve.Remaining != 70 || p.Reserve.Floor != 40 {
		t.Fatalf("reserve %+v", p.Reserve)
	}
	sum := sha256.Sum256([]byte(readDataBody))
	if v := p.OperationParams["site-export"]["reads"]; v.Value != readDataPath || v.SHA256 != hex.EncodeToString(sum[:]) || v.Blob != "" {
		t.Fatalf("operation_params %+v", p.OperationParams)
	}
	if got := p.ExpiresAt.Sub(p.IssuedAt); got != 10*time.Minute {
		t.Fatalf("lifetime %s", got)
	}
	for _, rule := range []string{"guard", "guard.inspector", "default_branch", "tree", "config_commit", "pull_request", "read_only.objects", "read_only.system", "read_only.code", "reserve", "blackout", "separation_of_duties"} {
		c, ok := findCheck(p.Checks, rule)
		if rule == "blackout" && c.Outcome == policy.Skipped {
			continue
		}
		if !ok || c.Outcome != policy.Pass {
			t.Errorf("%s = %+v (found %v)", rule, c, ok)
		}
	}
	for _, rule := range []string{"plan_not_empty", "coverage_min", "validate_passed"} {
		if c, _ := findCheck(p.Checks, rule); c.Outcome != policy.Skipped || c.Detail != "read PERMIT, no plan" {
			t.Errorf("%s = %+v", rule, c)
		}
	}
	if s := p.SeparationOfDuties; s == nil || s.Mode != "reviewed_config" {
		t.Fatalf("sod %+v", s)
	}
	// The read login is never the default login, and the inspector reads it.
	for _, l := range e.logins {
		if l == "" {
			t.Fatalf("a login used the default auth: %v", e.logins)
		}
	}
	if len(e.inspected) != 1 || e.inspected[0] != [2]string{"inspector", "site-build"} {
		t.Fatalf("inspected %v", e.inspected)
	}
	f := readFacts(t, e.harness)
	if k, _ := f.String("permit.kind"); k != "read" {
		t.Fatalf("permit.kind fact %q", k)
	}
	if n, _ := f.Int("read.pr.number"); n != readPR {
		t.Fatalf("read.pr.number %v", n)
	}
	if l, _ := f.String("read.login"); l != "site-build" {
		t.Fatalf("read.login %q", l)
	}
	if n, _ := f.Int("read.reserve_left"); n != 70 {
		t.Fatalf("read.reserve_left %v", n)
	}
	if v, ok := f.Bool("read.pr.fork"); !ok || v {
		t.Fatalf("read.pr.fork %v %v", v, ok)
	}
	if c, ok := f.Strings("read.code"); !ok || len(c) != 1 || c[0] != "apex:SiteExportResource" {
		t.Fatalf("read.code %v", c)
	}
}

// Attack: a read PERMIT made while HMAC is the signing method. gate stops with exit 2 and no PERMIT.
func TestReadGateRefusesHMACSigning(t *testing.T) {
	e := newReadEnv(t, "  permit_ttl: 90m\n", "")
	e.env[permit.KeyEnv] = syntheticKey
	if code := e.gateRead(); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, e.out)
	}
	noPermitFile(t, e.harness)
	if !strings.Contains(e.out.String(), "Sigstore only") {
		t.Fatalf("output does not say why:\n%s", e.out)
	}
}

func TestReadGateStopsBeforeAnyPermitOnBadInput(t *testing.T) {
	cases := map[string][]string{
		"not a read operation":    {"--read", "heartbeat", "--pr", "7", "--pr-head", readPRHead},
		"undeclared":              {"--read", "nope", "--pr", "7", "--pr-head", readPRHead},
		"no pr":                   {"--read", "other-read", "--pr-head", readPRHead},
		"short head":              {"--read", "other-read", "--pr", "7", "--pr-head", "abc"},
		"no connect":              {"--read", "other-read", "--pr", "7", "--pr-head", readPRHead, "--no-connect"},
		"with a plan flag":        {"--read", "other-read", "--pr", "7", "--pr-head", readPRHead, "--plan", "x"},
		"ops and read":            {"--read", "other-read", "--ops", "heartbeat", "--pr", "7", "--pr-head", readPRHead},
		"a value of the wrong op": {"--read", "other-read", "--pr", "7", "--pr-head", readPRHead, "--param", "reads=x"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			e := newReadEnv(t, readSigstorePermit, "")
			if code := e.gate(args...); code != exitcode.Error {
				t.Fatalf("exit %d, want 2. output:\n%s", code, e.out)
			}
			noPermitFile(t, e.harness)
		})
	}
	// gate --ops refuses a read operation by name.
	e := newReadEnv(t, readSigstorePermit, "")
	if code := e.gate("--ops", "other-read"); code != exitcode.Error || !strings.Contains(e.out.String(), "read operation") {
		t.Fatalf("gate --ops of a read operation: exit %d, output:\n%s", code, e.out)
	}
	noPermitFile(t, e.harness)
}

func TestReadGateDataParamLimits(t *testing.T) {
	cases := map[string]func(*readEnv){
		"too big":  func(e *readEnv) { e.write(t0, readDataPath, strings.Repeat("1", 65537)) },
		"not json": func(e *readEnv) { e.write(t0, readDataPath, "[not json") },
		"missing":  func(e *readEnv) { _ = os.Remove(filepath.Join(e.dir, readDataPath)) },
		"a directory": func(e *readEnv) {
			_ = os.Remove(filepath.Join(e.dir, readDataPath))
			_ = os.Mkdir(filepath.Join(e.dir, readDataPath), 0o755)
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			e := newReadEnv(t, readSigstorePermit, "")
			t0 = t
			edit(e)
			if code := e.gateRead(); code != exitcode.Error {
				t.Fatalf("exit %d, want 2. output:\n%s", code, e.out)
			}
			noPermitFile(t, e.harness)
		})
	}
}

// t0 lets the table above write files from its edit funcs.
var t0 *testing.T

func TestReadGateDeniesOnThePullRequest(t *testing.T) {
	t.Run("a fork with no label", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.pr.fork = true
		p := denied(t, e, e.gateRead(), "pull_request")
		if !p.PullRequest.Fork || p.PullRequest.Label != "" {
			t.Fatalf("pull_request %+v", p.PullRequest)
		}
	})
	t.Run("a fork with another label", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.pr.fork, e.pr.labels = true, []string{"bug"}
		denied(t, e, e.gateRead(), "pull_request")
	})
	t.Run("a fork with the label", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.pr.fork, e.pr.labels = true, []string{"glassops:read"}
		p := e.mustGate(t)
		if !p.PullRequest.Fork || p.PullRequest.Label != "glassops:read" {
			t.Fatalf("pull_request %+v", p.PullRequest)
		}
	})
	t.Run("a configured fork label", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit+"  reads:\n    fork_label: ok-to-read\n", "")
		e.pr.fork, e.pr.labels = true, []string{"glassops:read"}
		denied(t, e, e.gateRead(), "pull_request")
		e.pr.labels = []string{"ok-to-read"}
		e.mustGate(t)
	})
	t.Run("the head moved", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.pr.head = strings.Repeat("9", 40)
		p := denied(t, e, e.gateRead(), "pull_request")
		if c, _ := findCheck(p.Checks, "pull_request"); !strings.Contains(c.Detail, "moved") {
			t.Fatalf("detail %q", c.Detail)
		}
	})
	t.Run("closed", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.pr.state = "closed"
		denied(t, e, e.gateRead(), "pull_request")
	})
	t.Run("no API access is evidence that could not be read", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		delete(e.env, "GITHUB_TOKEN")
		if code := e.gateRead(); code != exitcode.Error {
			t.Fatalf("exit %d, output:\n%s", code, e.out)
		}
		if p := readPermit(t, e.harness); p.Allow {
			t.Fatal("allowed without reading the pull request")
		}
	})
}

func TestReadGateDeniesALoginThatCouldWrite(t *testing.T) {
	t.Run("one writable object", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.facts.ObjectGrants = []providers.ObjectGrant{{Object: "Account", Via: "Site_Editor"}}
		p := denied(t, e, e.gateRead(), "read_only.objects")
		c, _ := findCheck(p.Checks, "read_only.objects")
		if !strings.Contains(c.Detail, "Account") || !strings.Contains(c.Detail, "Site_Editor") {
			t.Fatalf("detail %q", c.Detail)
		}
	})
	t.Run("an object allow_write names", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.facts.ObjectGrants = []providers.ObjectGrant{{Object: "Audit_Log__c", Via: "Site_Editor"}}
		p := e.mustGate(t)
		if len(p.ReadOnly.WritableObjects) != 1 || p.ReadOnly.WritableObjects[0] != "Audit_Log__c" {
			t.Fatalf("read_only %+v", p.ReadOnly)
		}
	})
	t.Run("one unlisted Apex class", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.facts.Code = append(e.facts.Code, providers.ExecutableCode{Type: providers.CodeApex, Name: "Writer", SHA256: readClassSHA})
		p := denied(t, e, e.gateRead(), "read_only.code")
		c, _ := findCheck(p.Checks, "read_only.code")
		if !strings.Contains(c.Detail, "Writer") || !strings.Contains(c.Detail, "system mode") {
			t.Fatalf("detail %q", c.Detail)
		}
	})
	t.Run("an unlisted page", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.facts.Code = append(e.facts.Code, providers.ExecutableCode{Type: providers.CodePage, Name: "Form", SHA256: readClassSHA})
		denied(t, e, e.gateRead(), "read_only.code")
	})
	t.Run("a system permission", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.facts.SystemPermissions = []string{"ModifyAllData"}
		denied(t, e, e.gateRead(), "read_only.system")
	})
	t.Run("no API permission", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.facts.APIEnabled = false
		denied(t, e, e.gateRead(), "read_only.system")
	})
	t.Run("the provider cannot report", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.fp.readOnly = func(_, _ providers.Session) (providers.ReadOnlyFacts, error) {
			return providers.ReadOnlyFacts{}, fmt.Errorf("not implemented")
		}
		if code := e.gateRead(); code != exitcode.Error {
			t.Fatalf("exit %d, output:\n%s", code, e.out)
		}
		p := readPermit(t, e.harness)
		if c, ok := findCheck(p.Checks, "evidence.read_only"); p.Allow || !ok || !c.Outcome.Denies() {
			t.Fatalf("PERMIT allow %v, check %+v", p.Allow, c)
		}
	})
}

func TestReadGateDeniesUnderTheReserve(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.rsv = providers.ReserveResult{Reached: true, Remaining: 30, Max: 100, Floor: 40, Detail: "API reserve reached: 30 of 100 daily requests left, reserve 40"}
	p := denied(t, e, e.gateRead(), "reserve")
	if p.Reserve == nil || p.Reserve.Remaining != 30 {
		t.Fatalf("reserve %+v", p.Reserve)
	}
}

func TestReadGateSkipsTheReserveWhenNoneIsSet(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	cfg, _ := os.ReadFile(filepath.Join(e.dir, "glassops.yaml"))
	e.write(t, "glassops.yaml", strings.Replace(string(cfg), "    reserve: { api_requests: 0.4 }\n", "", 1))
	p := e.mustGate(t)
	if c, _ := findCheck(p.Checks, "reserve"); c.Outcome != policy.Skipped || p.Reserve != nil {
		t.Fatalf("reserve %+v %+v", c, p.Reserve)
	}
}

func TestReadGateDeniesOffTheDefaultBranch(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.env["GITHUB_REF"] = "refs/pull/7/merge"
	denied(t, e, e.gateRead(), "default_branch")
}

// A read PERMIT carries one pull request, and every kind of use but the one it was made for is
// refused by name.
func TestReadPermitEndToEndAndAttacks(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	p := e.mustGate(t)

	t.Run("permit verify prints the kind and the pull request", func(t *testing.T) {
		e.out.Reset()
		if code := Execute(e.app, []string{"permit", "verify", "--target", "prod", "--pr", "7", "--dir", e.dir, "--ci", "github"}); code != exitcode.OK {
			t.Fatalf("exit %d, output:\n%s", code, e.out)
		}
		r := e.result(t, "permit-verify")
		if r.Facts["permit.kind"] != "read" || checkDetail(r, "permit.kind") != "read" || checkStatus(r, "permit") != run.StatusPass {
			t.Fatalf("facts %v checks %+v", r.Facts, r.Checks)
		}
	})
	t.Run("another pull request", func(t *testing.T) {
		e.out.Reset()
		if code := Execute(e.app, []string{"permit", "verify", "--target", "prod", "--pr", "8", "--dir", e.dir, "--ci", "github"}); code != exitcode.Fail {
			t.Fatalf("exit %d, output:\n%s", code, e.out)
		}
		if !strings.Contains(e.out.String(), "pull request 7, not 8") {
			t.Fatalf("output:\n%s", e.out)
		}
	})
	t.Run("deploy", func(t *testing.T) {
		writeGatePlan(t, e.harness, providers.ChangeSet{Destructive: []string{}, Facts: map[string]any{}})
		sessions := len(e.fp.sessions)
		e.out.Reset()
		code := Execute(e.app, []string{"deploy", "--target", "prod", "--dir", e.dir, "--ci", "github"})
		if code != exitcode.Error || !strings.Contains(e.out.String(), "read PERMIT") || len(e.fp.sessions) != sessions {
			t.Fatalf("exit %d, sessions %d (was %d), output:\n%s", code, len(e.fp.sessions), sessions, e.out)
		}
		_ = os.Remove(filepath.Join(e.dir, ".glassops", "plan.json"))
	})
	t.Run("an ordinary operation", func(t *testing.T) {
		code, ar := e.opRun(t, "heartbeat")
		if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), "read PERMIT") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
	})
	t.Run("another read operation", func(t *testing.T) {
		code, ar := e.opRun(t, "other-read")
		if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), "was not issued for operation") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
	})
	t.Run("an edited data file", func(t *testing.T) {
		path := filepath.Join(e.dir, readDataPath)
		e.write(t, readDataPath, `[{"call":"other"}]`)
		defer e.write(t, readDataPath, readDataBody)
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), "the PERMIT bound") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
		_ = path
		e.out.Reset()
		if code := Execute(e.app, []string{"permit", "verify", "--target", "prod", "--dir", e.dir, "--ci", "github"}); code == exitcode.OK {
			t.Fatalf("permit verify passed with an edited data file:\n%s", e.out)
		}
	})
	t.Run("expired", func(t *testing.T) {
		old := e.app.Now
		e.app.Now = func() time.Time { return p.ExpiresAt.Add(time.Second) }
		defer func() { e.app.Now = old }()
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), "expired") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
	})
	t.Run("HMAC configured later", func(t *testing.T) {
		cfg := mustRead(t, filepath.Join(e.dir, "glassops.yaml"))
		defer e.write(t, "glassops.yaml", cfg)
		e.write(t, "glassops.yaml", strings.Replace(cfg, "    signing: sigstore\n", "", 1))
		e.env[permit.KeyEnv] = syntheticKey
		defer delete(e.env, permit.KeyEnv)
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.Error || ar.calls != 0 {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
	})
	t.Run("the legitimate run", func(t *testing.T) {
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.OK || ar.calls != 1 {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
		if got := strings.Join(ar.argv[0], " "); got != "node web/read.mjs "+readDataPath {
			t.Fatalf("argv %q", got)
		}
		// The command ran as the read login, and the inspector only inspected.
		r := e.result(t, "op.site-export")
		if r.Facts["exec.login"] != "site-build" || checkStatus(r, "read_only") != run.StatusPass || checkStatus(r, "reserve") != run.StatusPass {
			t.Fatalf("facts %v checks %+v", r.Facts, r.Checks)
		}
	})
	t.Run("a listed class whose body changed since gate", func(t *testing.T) {
		old := e.facts.Code[0].SHA256
		e.facts.Code[0].SHA256 = strings.Repeat("b", 64)
		defer func() { e.facts.Code[0].SHA256 = old }()
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), "SiteExportResource has a different body than at gate") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
	})
	t.Run("a class added since gate", func(t *testing.T) {
		old := e.facts.Code
		e.facts.Code = append(append([]providers.ExecutableCode(nil), old...), providers.ExecutableCode{Type: providers.CodeApex, Name: "Writer", SHA256: readClassSHA})
		defer func() { e.facts.Code = old }()
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.Error || ar.calls != 0 {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
	})
	t.Run("the reserve reached before the run exits with its own code", func(t *testing.T) {
		old := e.rsv
		e.rsv = providers.ReserveResult{Reached: true, Remaining: 10, Max: 100, Floor: 40, Detail: "API reserve reached: 10 of 100 daily requests left, reserve 40"}
		defer func() { e.rsv = old }()
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.Reserve || ar.calls != 0 {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
		r := e.result(t, "op.site-export")
		if checkStatus(r, "reserve") != run.StatusFail {
			t.Fatalf("checks %+v", r.Checks)
		}
	})
	t.Run("the inspector is read as the inspector", func(t *testing.T) {
		for _, in := range e.inspected {
			if in != [2]string{"inspector", "site-build"} {
				t.Fatalf("inspected %v", e.inspected)
			}
		}
	})
}

func TestReadEvidencePackHoldsTheDataAndTheProof(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.mustGate(t)
	e.out.Reset()
	if code := e.exec("evidence", "pack", "--run", "r1"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, e.out)
	}
	dir := filepath.Join(e.dir, ".glassops", "evidence", "r1")
	data, err := os.ReadFile(filepath.Join(dir, "data.site-export.reads"))
	if err != nil || string(data) != readDataBody {
		t.Fatalf("data file %q, %v", data, err)
	}
	idx := mustRead(t, filepath.Join(dir, "index.json"))
	for _, want := range []string{`"read"`, `"pull_request"`, `"read_only"`, `"SiteExportResource"`, `"data"`, `"kind": "read"`} {
		if !strings.Contains(idx, want) {
			t.Errorf("index.json lacks %s:\n%s", want, idx)
		}
	}
	// A data file that no longer matches the PERMIT is left out, with the reason.
	e.write(t, readDataPath, `[1]`)
	e.out.Reset()
	if code := e.exec("evidence", "pack", "--run", "r2"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, e.out)
	}
	if _, err := os.Stat(filepath.Join(e.dir, ".glassops", "evidence", "r2", "data.site-export.reads")); err == nil {
		t.Fatal("a changed data file was packed")
	}
	if !strings.Contains(mustRead(t, filepath.Join(e.dir, ".glassops", "evidence", "r2", "index.json")), "differs from the digest") {
		t.Fatal("the index does not say why the data file is missing")
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// doctor fails when read operations exist and the signing method is not sigstore, and checks the
// read identity when it is.
func TestDoctorReadSigning(t *testing.T) {
	gh := map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": "push", permit.RepositoryEnv: sigstoreRepo,
		permit.OIDCRequestURLEnv: "https://example.invalid/token", permit.OIDCRequestTokenEnv: "syntheticRequestToken"}
	for name, tc := range map[string]struct {
		policy string
		want   map[string]run.Status
	}{
		"hmac":     {"  permit_ttl: 90m\n", map[string]run.Status{"reads.signing": run.StatusFail}},
		"sigstore": {readSigstorePermit, map[string]run.Status{"reads.identity": run.StatusPass, "reads.signing": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := gateHarness(t, readConfig(tc.policy, ""))
			h.env = gh
			h.tools["cosign version"] = "GitVersion:    v2.4.1\n"
			h.exec("doctor")
			r := h.result(t, "doctor")
			for check, want := range tc.want {
				if got := checkStatus(r, check); got != want {
					t.Errorf("%s: %q, want %q (%s)", check, got, want, detailOf(r, check))
				}
			}
		})
	}
}
