package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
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
type labelEvent struct {
	event, label string
	at           time.Time
}

var readT0 = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

type readEnv struct {
	*harness
	fp *fakeProvider

	mu sync.Mutex
	pr struct {
		state, head string
		fork        bool
	}
	// ev is the workflow_run event the trusted job was started by. noEvent leaves the payload
	// file out, and evName is the event name.
	ev struct {
		name, sha, repo string
		event           string
		id              int64
		attempt         int64
		prs             []int
		noEvent         bool
		drop            string
	}
	evPath string
	// labelEvents are the label events of the pull request, and runs the creation times of the
	// pull_request workflow runs of the head.
	labelEvents []labelEvent
	runs        []time.Time
	facts       providers.ReadOnlyFacts
	rsv         providers.ReserveResult
	rsvErr      error
	// logins records the login of every sign in, in order.
	logins []string
	// inspected records the logins of the inspector and the subject of each ReadOnlyFacts call.
	inspected [][2]string
	reads     int
	// identified records the login of every LoginIdentity call, and readOrgID, when set, is the
	// org Id the read login reports instead of the target's.
	identified []string
	readOrgID  string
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
	// The read login is least privilege, as the portfolio's is: it cannot query the org record,
	// so the guard must never Describe as it. Its Id comes from its own login.
	describe := fp.describe
	fp.describe = func(tg providers.Target) (providers.TargetInfo, error) {
		if tg.Login == "site-build" {
			return providers.TargetInfo{}, errors.New("salesforce: could not query the organization: sf data query: INVALID_TYPE: sObject type 'Organization' is not supported")
		}
		return describe(tg)
	}
	fp.loginIdentity = func(tg providers.Target) (providers.LoginIdentity, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.identified = append(e.identified, tg.Login)
		id := tg.ID
		if e.readOrgID != "" {
			id = e.readOrgID
		}
		return providers.LoginIdentity{ID: id, Facts: map[string]any{"salesforce.username": "s***@example.com"}}, nil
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
		if r.Header.Get("Authorization") != "Bearer "+syntheticToken || !strings.HasPrefix(r.URL.Path, "/repos/"+gateRepo+"/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/issues/7/events"):
			var evs []string
			for i, le := range e.labelEvents {
				evs = append(evs, fmt.Sprintf(`{"id":%d,"event":%q,"created_at":%q,"actor":{"login":"maintainer"},"label":{"name":%q}}`, i+1, le.event, le.at.Format(time.RFC3339), le.label))
			}
			fmt.Fprintf(w, `[%s]`, strings.Join(evs, ","))
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			if r.URL.Query().Get("head_sha") != e.pr.head || r.URL.Query().Get("event") != "pull_request" {
				fmt.Fprint(w, `{"workflow_runs":[]}`)
				return
			}
			var runs []string
			for _, at := range e.runs {
				runs = append(runs, fmt.Sprintf(`{"created_at":%q,"head_sha":%q,"event":"pull_request"}`, at.Format(time.RFC3339), e.pr.head))
			}
			fmt.Fprintf(w, `{"workflow_runs":[%s]}`, strings.Join(runs, ","))
		default:
			head := gateRepo
			if e.pr.fork {
				head = "someone/fork"
			}
			fmt.Fprintf(w, `{"number":%d,"state":%q,"head":{"sha":%q,"repo":{"full_name":%q}},"base":{"repo":{"full_name":%q}},"labels":[]}`,
				readPR, e.pr.state, e.pr.head, head, gateRepo)
		}
	}))
	t.Cleanup(srv.Close)
	h.env["GITHUB_TOKEN"] = syntheticToken
	h.env["GITHUB_API_URL"] = srv.URL
	e.ev.name, e.ev.event, e.ev.id, e.ev.sha, e.ev.repo, e.ev.prs = "workflow_run", "pull_request", 4242, readPRHead, gateRepo, []int{readPR}
	e.evPath = filepath.Join(t.TempDir(), "event.json")
	h.env["GITHUB_EVENT_PATH"] = e.evPath
	return e
}

// writeEvent writes the workflow_run payload the job is started by, and sets the event name.
func (e *readEnv) writeEvent() {
	e.env["GITHUB_EVENT_NAME"] = e.ev.name
	_ = os.Remove(e.evPath)
	if e.ev.noEvent {
		return
	}
	prs := "[]"
	if len(e.ev.prs) > 0 {
		var n []string
		for _, p := range e.ev.prs {
			n = append(n, fmt.Sprintf(`{"number":%d}`, p))
		}
		prs = "[" + strings.Join(n, ",") + "]"
	}
	body := fmt.Sprintf(`{"workflow_run":{"id":%d,"run_attempt":%d,"event":%q,"head_sha":%q,"head_repository":{"full_name":%q},"pull_requests":%s}}`, e.ev.id, e.ev.attempt, e.ev.event, e.ev.sha, e.ev.repo, prs)
	if e.ev.drop == "head_repository" {
		body = fmt.Sprintf(`{"workflow_run":{"id":%d,"event":%q,"head_sha":%q}}`, e.ev.id, e.ev.event, e.ev.sha)
	}
	_ = os.WriteFile(e.evPath, []byte(body), 0o600)
}

// forkLabelled makes the pull request a fork's, with its head first seen at readT0 and the label
// added an hour later. The workflow_run event of a fork lists no pull request.
func (e *readEnv) forkLabelled(label string) {
	e.pr.fork = true
	e.ev.repo, e.ev.prs = "someone/fork", nil
	e.runs = []time.Time{readT0}
	e.labelEvents = []labelEvent{{"labeled", label, readT0.Add(time.Hour)}}
}

func (e *readEnv) gateRead(extra ...string) int {
	e.writeEvent()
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
	e.writeEvent()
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
		e.forkLabelled("x")
		e.labelEvents = nil
		p := denied(t, e, e.gateRead(), "pull_request")
		if !p.PullRequest.Fork || p.PullRequest.Label != "" {
			t.Fatalf("pull_request %+v", p.PullRequest)
		}
	})
	t.Run("a fork with another label", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.forkLabelled("bug")
		denied(t, e, e.gateRead(), "pull_request")
	})
	t.Run("a fork with the label after the head", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.forkLabelled("glassops:read")
		p := e.mustGate(t)
		if !p.PullRequest.Fork || p.PullRequest.Label != "glassops:read" || p.PullRequest.RunID != "4242" {
			t.Fatalf("pull_request %+v", p.PullRequest)
		}
	})
	t.Run("a fork labelled before its head", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.forkLabelled("glassops:read")
		e.runs = []time.Time{readT0.Add(2 * time.Hour)}
		p := denied(t, e, e.gateRead(), "pull_request")
		if c, _ := findCheck(p.Checks, "pull_request"); !strings.Contains(c.Detail, "earlier head") {
			t.Fatalf("detail %q", c.Detail)
		}
	})
	t.Run("a label removed and added again after a new push", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.forkLabelled("glassops:read")
		e.runs = []time.Time{readT0.Add(2 * time.Hour)}
		e.labelEvents = append(e.labelEvents,
			labelEvent{"unlabeled", "glassops:read", readT0.Add(150 * time.Minute)},
			labelEvent{"labeled", "glassops:read", readT0.Add(3 * time.Hour)})
		e.mustGate(t)
	})
	t.Run("a label removed", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.forkLabelled("glassops:read")
		e.labelEvents = append(e.labelEvents, labelEvent{"unlabeled", "glassops:read", readT0.Add(2 * time.Hour)})
		denied(t, e, e.gateRead(), "pull_request")
	})
	t.Run("a fork head with no workflow run", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.forkLabelled("glassops:read")
		e.runs = nil
		p := denied(t, e, e.gateRead(), "pull_request")
		if c, _ := findCheck(p.Checks, "pull_request"); !strings.Contains(c.Detail, "no pull_request workflow run") {
			t.Fatalf("detail %q", c.Detail)
		}
	})
	t.Run("a configured fork label", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit+"  reads:\n    fork_label: ok-to-read\n", "")
		e.forkLabelled("glassops:read")
		denied(t, e, e.gateRead(), "pull_request")
		e.forkLabelled("ok-to-read")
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

// The pull request and head come from --pr and --pr-head, which a trusted workflow usually takes
// from an artifact the pull request's own workflow made. Only the workflow_run event is GitHub's.
func TestReadGateTiesThePullRequestToTheWorkflowRun(t *testing.T) {
	cases := []struct {
		name, want string
		edit       func(*readEnv)
	}{
		{"another pull request's head", "not the", func(e *readEnv) { e.ev.sha = strings.Repeat("7", 40) }},
		{"another head repository", "has its head in", func(e *readEnv) { e.ev.repo = "attacker/fork" }},
		{"a number not in the run's list", "lists pull requests", func(e *readEnv) { e.ev.prs = []int{99} }},
		{"a run of another event", "run that started this job", func(e *readEnv) { e.ev.event = "push" }},
		{"another event name", "workflow_run event started", func(e *readEnv) { e.ev.name = "pull_request" }},
		{"no payload", "cannot be read", func(e *readEnv) { e.ev.noEvent = true }},
		{"a payload without a field", "lacks its id", func(e *readEnv) { e.ev.drop = "head_repository" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newReadEnv(t, readSigstorePermit, "")
			tc.edit(e)
			p := denied(t, e, e.gateRead(), "pull_request")
			if c, _ := findCheck(p.Checks, "pull_request"); !strings.Contains(c.Detail, tc.want) {
				t.Fatalf("detail %q, want %q", c.Detail, tc.want)
			}
		})
	}
	// An attacker's pull request names a labelled pull request of someone else. GitHub's event
	// says another head repository built that head, so the PERMIT is denied.
	t.Run("a fork naming a labelled same-repo pull request", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.ev.repo, e.ev.prs = "attacker/fork", nil
		denied(t, e, e.gateRead(), "pull_request")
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
		if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), "Sigstore only") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
	})
	t.Run("the legitimate run", func(t *testing.T) {
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.OK || ar.calls != 1 {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
		// The command is given a private copy of the data file, not the original.
		if a := ar.argv[0]; len(a) != 3 || a[0] != "node" || a[1] != "web/read.mjs" || a[2] == readDataPath || !filepath.IsAbs(a[2]) {
			t.Fatalf("argv %q", a)
		}
		if got := e.result(t, "op.site-export").Facts["exec.argv"]; !strings.Contains(fmt.Sprint(got), readDataPath) {
			t.Fatalf("exec.argv fact %v", got)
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
		if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), "read_only.code") || !strings.Contains(e.out.String(), "Apex class Writer") {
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

func TestReadOpRechecksThePullRequest(t *testing.T) {
	cases := []struct {
		name, want string
		edit       func(*readEnv)
	}{
		{"the head moved", "moved", func(e *readEnv) { e.pr.head = strings.Repeat("9", 40) }},
		{"closed", "closed", func(e *readEnv) { e.pr.state = "closed" }},
		{"the label was removed", "no \"glassops:read\" label", func(e *readEnv) {
			e.labelEvents = append(e.labelEvents, labelEvent{"unlabeled", "glassops:read", readT0.Add(2 * time.Hour)})
		}},
		{"the head was pushed again and not relabelled", "earlier head", func(e *readEnv) { e.runs = []time.Time{readT0.Add(2 * time.Hour)} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newReadEnv(t, readSigstorePermit, "")
			e.forkLabelled("glassops:read")
			e.mustGate(t)
			tc.edit(e)
			code, ar := e.opRun(t, "site-export")
			if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), tc.want) {
				t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
			}
			if checkStatus(e.result(t, "op.site-export"), "pull_request") != run.StatusError {
				t.Fatalf("checks %+v", e.result(t, "op.site-export").Checks)
			}
		})
	}
	// Nothing changed: the run goes ahead, and says the pull request was checked again.
	e := newReadEnv(t, readSigstorePermit, "")
	e.forkLabelled("glassops:read")
	e.mustGate(t)
	if code, ar := e.opRun(t, "site-export"); code != exitcode.OK || ar.calls != 1 || checkStatus(e.result(t, "op.site-export"), "pull_request") != run.StatusPass {
		t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
	}
}

func TestReadOpGivesTheCommandACopyOfTheData(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "")
	e.mustGate(t)
	var seen, content string
	saved := sessionArgvRunner
	t.Cleanup(func() { sessionArgvRunner = saved })
	sessionArgvRunner = func(ctx context.Context, dir string, env []string, argv []string, stdout, stderr io.Writer) (int, error) {
		seen = argv[len(argv)-1]
		// The original is swapped while the command runs. The copy is the bound bytes.
		e.write(t, readDataPath, `[{"call":"swapped"}]`)
		b, err := os.ReadFile(seen)
		if err != nil {
			t.Errorf("copy: %v", err)
		}
		content = string(b)
		return 0, nil
	}
	e.writeEvent()
	e.out.Reset()
	if code := e.op("site-export"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, e.out)
	}
	if content != readDataBody || seen == filepath.Join(e.dir, readDataPath) {
		t.Fatalf("the command read %q from %s", content, seen)
	}
	if _, err := os.Stat(seen); err == nil {
		t.Fatalf("the copy %s was left behind", seen)
	}
}

func TestStageDataParams(t *testing.T) {
	dir := t.TempDir()
	body := []byte(readDataBody)
	if err := os.MkdirAll(filepath.Join(dir, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, readDataPath), body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	op := config.Operation{Params: map[string]config.Param{"reads": {Data: true, MaxBytes: 1024, Format: "json"}}}
	ps := map[string]permit.ParamValue{"reads": {Value: readDataPath, SHA256: hex.EncodeToString(sum[:])}}
	paths, cleanup, err := stageDataParams(dir, "x", op, ps)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(paths["reads"])
	if err != nil || string(got) != readDataBody {
		t.Fatalf("copy %q, %v", got, err)
	}
	cleanup()
	cleanup()
	if _, err := os.Stat(paths["reads"]); err == nil {
		t.Fatal("cleanup left the copy")
	}
	bad := map[string]permit.ParamValue{"reads": {Value: readDataPath, SHA256: strings.Repeat("0", 64)}}
	if _, _, err := stageDataParams(dir, "x", op, bad); err == nil || !strings.Contains(err.Error(), "PERMIT bound") {
		t.Fatalf("a changed file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(dir, readDataPath), filepath.Join(dir, "artifacts", "link.json")); err != nil {
			t.Fatal(err)
		}
		link := map[string]permit.ParamValue{"reads": {Value: "artifacts/link.json", SHA256: hex.EncodeToString(sum[:])}}
		if _, _, err := stageDataParams(dir, "x", op, link); err == nil {
			t.Fatal("a symbolic link was accepted")
		}
	}
}

func TestReadGateAndOpHoldFlowsToTheList(t *testing.T) {
	t.Run("an unlisted flow", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.facts.Code = append(e.facts.Code, providers.ExecutableCode{Type: providers.CodeFlow, Name: "Export", SHA256: "301000000000001AAA"})
		p := denied(t, e, e.gateRead(), "read_only.code")
		if c, _ := findCheck(p.Checks, "read_only.code"); !strings.Contains(c.Detail, "flow Export") {
			t.Fatalf("detail %q", c.Detail)
		}
	})
	t.Run("RunFlow", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.facts.SystemPermissions = []string{"RunFlow"}
		denied(t, e, e.gateRead(), "read_only.system")
	})
	t.Run("a listed flow whose active version changed since gate", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		cfg := mustRead(t, filepath.Join(e.dir, "glassops.yaml"))
		e.write(t, "glassops.yaml", strings.Replace(cfg, "          apex: [SiteExportResource]\n", "          apex: [SiteExportResource]\n          flows: [Export]\n", 1))
		e.facts.Code = append(e.facts.Code, providers.ExecutableCode{Type: providers.CodeFlow, Name: "Export", SHA256: "301000000000001AAA"})
		e.mustGate(t)
		e.facts.Code[1].SHA256 = "301000000000002AAA"
		code, ar := e.opRun(t, "site-export")
		if code != exitcode.Error || ar.calls != 0 || !strings.Contains(e.out.String(), "flow Export has a different body than at gate") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, ar.calls, e.out)
		}
	})
}

// A plain exec step with a target and its own run is a deploy-kind use, and a read PERMIT is
// refused by name before any login.
func TestExecStepRefusesAReadPermit(t *testing.T) {
	e := newReadEnv(t, readSigstorePermit, "pipelines:\n  scripts:\n    - step: exec\n      target: prod\n      run: node scripts/x.js\n")
	e.mustGate(t)
	writeGatePlan(t, e.harness, providers.ChangeSet{Destructive: []string{}, Facts: map[string]any{}})
	sr := fakeSessionShell(t, 0)
	sessions := len(e.fp.sessions)
	e.out.Reset()
	if code := e.exec("run", "scripts"); code == exitcode.OK {
		t.Fatalf("the step ran:\n%s", e.out)
	}
	if sr.calls != 0 || len(e.fp.sessions) != sessions || !strings.Contains(e.out.String(), "read PERMIT") {
		t.Fatalf("ran %d, sessions %d (was %d), output:\n%s", sr.calls, len(e.fp.sessions), sessions, e.out)
	}
}
