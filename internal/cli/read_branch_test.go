package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/opresults"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
	"github.com/glassops-platform/glassops/schemas"
)

// branchReadEnv is outputReadEnv for a run on main that event started, with site-export marked
// schedule_ok. It has no GitHub token, because a default branch read must not need one.
func branchReadEnv(t *testing.T, event string) *readEnv {
	t.Helper()
	e := outputReadEnv(t)
	cfg := mustRead(t, filepath.Join(e.dir, "glassops.yaml"))
	marked := strings.Replace(cfg, "    read: true\n    run: [node, web/read.mjs", "    read: true\n    schedule_ok: true\n    run: [node, web/read.mjs", 1)
	if marked == cfg {
		t.Fatal("site-export was not marked schedule_ok")
	}
	e.write(t, "glassops.yaml", marked)
	delete(e.env, "GITHUB_TOKEN")
	e.started(event)
	return e
}

// started makes the run one that event started on main.
func (e *readEnv) started(event string) {
	e.env["GITHUB_EVENT_NAME"] = event
	_ = os.WriteFile(e.evPath, []byte(`{"repository":{"default_branch":"main"}}`), 0o600)
}

func (e *readEnv) gateBranch(extra ...string) int {
	return e.gate(append([]string{"--read", "site-export", "--default-branch", "--param", "reads=" + readDataPath}, extra...)...)
}

func (e *readEnv) mustGateBranch(t *testing.T) permit.Permit {
	t.Helper()
	if code := e.gateBranch(); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, e.out)
	}
	p := readPermit(t, e.harness)
	if !p.Allow {
		t.Fatalf("PERMIT denies:\n%s", e.out)
	}
	return p
}

func (e *readEnv) opBranch(name string) int {
	e.out.Reset()
	return e.op(name)
}

// permitVerify runs permit verify as a step of a GitHub Actions run.
func (e *readEnv) permitVerify(args ...string) int {
	e.out.Reset()
	return Execute(e.app, append([]string{"permit", "verify", "--target", "prod", "--dir", e.dir, "--ci", "github"}, args...))
}

func validates(t *testing.T, schema []byte, file string) {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("schema.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(strings.NewReader(mustRead(t, file)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(inst); err != nil {
		t.Fatalf("%s does not match its schema: %v\n%s", file, err, mustRead(t, file))
	}
}

// The whole path of a build of main: gate, op, the statement, both verify commands and the pack.
func TestDefaultBranchReadEndToEnd(t *testing.T) {
	for _, event := range []string{"push", "schedule", "workflow_dispatch"} {
		t.Run(event, func(t *testing.T) {
			e := branchReadEnv(t, event)
			p := e.mustGateBranch(t)
			want := permit.Run{CI: "github", Repository: gateRepo, ID: gateRunID}
			if p.Kind != permit.KindRead || p.PullRequest != nil || p.DefaultBranch == nil ||
				*p.DefaultBranch != (permit.DefaultBranch{Name: "main", Event: event}) || p.Run == nil || *p.Run != want {
				t.Fatalf("PERMIT %+v", p)
			}
			if c, ok := findCheck(p.Checks, checkReadEvent); !ok || c.Outcome.Denies() {
				t.Fatalf("read_event %+v", c)
			}
			if _, ok := findCheck(p.Checks, checkPullRequest); ok {
				t.Fatal("a default branch read has a pull_request check")
			}
			// The proof is the one a pull request read gets.
			for _, rule := range []string{"guard", "guard.inspector", "default_branch", "tree", "config_commit", "read_only.objects", "read_only.system", "read_only.code", "reserve"} {
				if c, ok := findCheck(p.Checks, rule); !ok || c.Outcome.Denies() {
					t.Errorf("check %s: %+v", rule, c)
				}
			}

			reads := e.reads
			calls, _, _ := writingRead(t, 0, map[string]string{"results.json": `{}`})
			if code := e.opBranch("site-export"); code != exitcode.OK || *calls != 1 {
				t.Fatalf("op exit %d, ran %d, output:\n%s", code, *calls, e.out)
			}
			if e.reads != reads+1 {
				t.Fatalf("op proved the login %d times, want once", e.reads-reads)
			}
			if r := e.result(t, "op.site-export"); checkStatus(r, checkReadEvent) != run.StatusPass || checkStatus(r, checkResults) != run.StatusPass {
				t.Fatalf("checks %+v", r.Checks)
			}

			statement := filepath.Join(e.resultsDir(), opresults.StatementName("site-export"))
			st, err := opresults.Parse([]byte(mustRead(t, statement)))
			if err != nil {
				t.Fatal(err)
			}
			if st.Schema != opresults.SchemaDefaultBranch || st.PullRequest != nil || st.DefaultBranch == nil ||
				*st.DefaultBranch != (opresults.DefaultBranch{Name: "main", Commit: gateSHA, Event: event}) || st.Run == nil || st.Run.ID != gateRunID {
				t.Fatalf("statement %+v", st)
			}
			validates(t, schemas.OpResults, statement)

			permitPath := filepath.Join(e.dir, ".glassops", "permit.json")
			if code := e.verifyResults("--permit", permitPath, "--default-branch"); code != exitcode.OK || !strings.Contains(e.out.String(), "it is this run") {
				t.Fatalf("verify-results exit %d, output:\n%s", code, e.out)
			}
			if code := e.permitVerify("--default-branch"); code != exitcode.OK {
				t.Fatalf("permit verify exit %d, output:\n%s", code, e.out)
			}
			if r := e.result(t, "permit-verify"); r.Facts["permit.default_branch"] != "main" || r.Facts["permit.event"] != event {
				t.Fatalf("facts %v", r.Facts)
			}

			e.out.Reset()
			if code := e.exec("evidence", "pack", "--run", "r1"); code != exitcode.OK {
				t.Fatalf("pack exit %d, output:\n%s", code, e.out)
			}
			dir := filepath.Join(e.dir, ".glassops", "evidence", "r1")
			if mustRead(t, filepath.Join(dir, "data.site-export.reads")) != readDataBody {
				t.Fatal("the pack lacks the request file")
			}
			idx := filepath.Join(dir, "index.json")
			validates(t, schemas.EvidenceIndex, idx)
			if s := mustRead(t, idx); !strings.Contains(s, `"default_branch"`) || !strings.Contains(s, `"SiteExportResource"`) {
				t.Fatalf("index:\n%s", s)
			} else if strings.Contains(s, `"skipped"`) || !strings.Contains(s, `"read-results"`) {
				t.Fatalf("the statement was not packed:\n%s", s)
			}
			if mustRead(t, filepath.Join(dir, opresults.StatementName("site-export"))) != mustRead(t, statement) {
				t.Fatal("the packed statement differs")
			}
		})
	}
}

// Being on the default branch is not enough: GitHub runs jobs there for events an outsider can
// cause. Each is a signed deny, and nothing it signs can run.
func TestDefaultBranchReadDeniesEveryOtherEvent(t *testing.T) {
	for _, event := range []string{"workflow_run", "pull_request_target", "pull_request", "issues", "issue_comment", "discussion_comment", "repository_dispatch", "merge_group", "release", "", "Push"} {
		t.Run("event "+event, func(t *testing.T) {
			e := branchReadEnv(t, event)
			p := denied(t, e, e.gateBranch(), checkReadEvent)
			if c, _ := findCheck(p.Checks, "default_branch"); c.Outcome.Denies() {
				t.Fatalf("the ref is main, so only the event can refuse: %+v", c)
			}
			calls, _, _ := writingRead(t, 0, nil)
			if code := e.opBranch("site-export"); code == exitcode.OK || *calls != 0 {
				t.Fatalf("op exit %d, ran %d times on a denied PERMIT", code, *calls)
			}
		})
	}
}

// The trusted job of a fork's pull request runs on main. Asking there for a default branch read
// must not get past the fork label.
func TestDefaultBranchReadIsNoWayAroundTheForkLabel(t *testing.T) {
	e := branchReadEnv(t, "push")
	e.env["GITHUB_TOKEN"] = syntheticToken
	e.forkLabelled("glassops:read")
	e.labelEvents = nil
	denied(t, e, e.gateRead(), checkPullRequest)
	e.writeEvent()
	denied(t, e, e.gateBranch(), checkReadEvent)
}

func TestDefaultBranchReadIsAskedForByName(t *testing.T) {
	for name, args := range map[string][]string{
		"neither":              {"--read", "site-export"},
		"with a pull request":  {"--read", "site-export", "--default-branch", "--pr", "7", "--pr-head", readPRHead},
		"with only --pr":       {"--read", "site-export", "--default-branch", "--pr", "0"},
		"with an empty head":   {"--read", "site-export", "--default-branch", "--pr-head", ""},
		"without --read":       {"--default-branch", "--target", "prod"},
		"with --ops":           {"--ops", "heartbeat", "--default-branch"},
		"with --no-connect":    {"--read", "site-export", "--default-branch", "--no-connect"},
		"not a read operation": {"--read", "heartbeat", "--default-branch"},
	} {
		t.Run(name, func(t *testing.T) {
			e := branchReadEnv(t, "push")
			if code := e.gate(append(args, "--param", "reads="+readDataPath)...); code != exitcode.Error {
				t.Fatalf("exit %d, want 2. output:\n%s", code, e.out)
			}
			noPermitFile(t, e.harness)
		})
	}
}

func TestDefaultBranchReadDenials(t *testing.T) {
	t.Run("the operation is not schedule_ok", func(t *testing.T) {
		e := outputReadEnv(t)
		e.started("push")
		p := denied(t, e, e.gateBranch(), checkReadEvent)
		if c, _ := findCheck(p.Checks, checkReadEvent); !strings.Contains(c.Detail, "schedule_ok") {
			t.Fatalf("detail %q", c.Detail)
		}
	})
	t.Run("another branch, by hand", func(t *testing.T) {
		e := branchReadEnv(t, "workflow_dispatch")
		e.env["GITHUB_REF"] = "refs/heads/feature"
		denied(t, e, e.gateBranch(), "default_branch")
	})
	t.Run("no run Id", func(t *testing.T) {
		e := branchReadEnv(t, "push")
		delete(e.env, "GITHUB_RUN_ID")
		if p := denied(t, e, e.gateBranch(), checkReadEvent); p.Run != nil {
			t.Fatalf("run %+v", p.Run)
		}
	})
	t.Run("a login that can write", func(t *testing.T) {
		e := branchReadEnv(t, "push")
		e.facts.ObjectGrants = []providers.ObjectGrant{{Object: "Account", Via: "Site_Editor"}}
		denied(t, e, e.gateBranch(), "read_only.objects")
	})
	t.Run("under the reserve", func(t *testing.T) {
		e := branchReadEnv(t, "schedule")
		e.rsv.Remaining, e.rsv.Reached = 10, true
		denied(t, e, e.gateBranch(), "reserve")
	})
}

// What gate allowed is checked again by op, and a PERMIT is good only in its own run.
func TestDefaultBranchReadAtOp(t *testing.T) {
	refused := func(t *testing.T, e *readEnv, check string) {
		t.Helper()
		calls, _, _ := writingRead(t, 0, map[string]string{"results.json": `{}`})
		if code := e.opBranch("site-export"); code == exitcode.OK || *calls != 0 {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, *calls, e.out)
		}
		if r := e.result(t, "op.site-export"); checkStatus(r, check) != run.StatusError {
			t.Fatalf("want the refusal on %s, got %+v", check, r.Checks)
		}
		if _, err := os.Stat(filepath.Join(e.resultsDir(), opresults.StatementName("site-export"))); err == nil {
			t.Fatal("a refused read left a statement")
		}
	}
	t.Run("another run", func(t *testing.T) {
		e := branchReadEnv(t, "push")
		e.mustGateBranch(t)
		e.env["GITHUB_RUN_ID"] = "1"
		refused(t, e, "permit")
	})
	t.Run("another event", func(t *testing.T) {
		e := branchReadEnv(t, "push")
		e.mustGateBranch(t)
		e.started("workflow_run")
		refused(t, e, checkReadEvent)
	})
	t.Run("another operation", func(t *testing.T) {
		e := branchReadEnv(t, "push")
		e.mustGateBranch(t)
		calls, _, _ := writingRead(t, 0, nil)
		if code := e.opBranch("other-read"); code == exitcode.OK || *calls != 0 {
			t.Fatalf("exit %d, ran %d", code, *calls)
		}
	})
	t.Run("a login that gained a write permission", func(t *testing.T) {
		e := branchReadEnv(t, "push")
		e.mustGateBranch(t)
		e.facts.ObjectGrants = []providers.ObjectGrant{{Object: "Account", Via: "Site_Editor"}}
		refused(t, e, "read_only.objects")
	})
	t.Run("a request file edited after gate", func(t *testing.T) {
		e := branchReadEnv(t, "push")
		e.mustGateBranch(t)
		e.write(t, readDataPath, `[1]`)
		refused(t, e, "data")
	})
}

// A preview's results and main's can never stand in for each other.
func TestVerifyResultsKeepsTheTwoKindsApart(t *testing.T) {
	branch := branchReadEnv(t, "push")
	branch.mustGateBranch(t)
	writingRead(t, 0, map[string]string{"results.json": `{}`})
	if code := branch.opBranch("site-export"); code != exitcode.OK {
		t.Fatalf("op exit %d:\n%s", code, branch.out)
	}
	pr := outputReadEnv(t)
	pr.mustGate(t)
	if code := pr.runOp("site-export"); code != exitcode.OK {
		t.Fatalf("op exit %d:\n%s", code, pr.out)
	}
	for _, tc := range []struct {
		name string
		e    *readEnv
		args []string
		code int
		text string
	}{
		{"main's with --pr", branch, []string{"--pr", "7"}, exitcode.Fail, "not for a pull request"},
		{"main's with --pr-head", branch, []string{"--pr-head", readPRHead}, exitcode.Fail, "not for a pull request"},
		{"main's with no flag says so", branch, nil, exitcode.OK, "not checked without --default-branch"},
		{"a preview's with --default-branch", pr, []string{"--default-branch"}, exitcode.Fail, "not for the default branch"},
		{"a preview's with no flag says so", pr, nil, exitcode.OK, "not checked without --pr"},
		{"both flags", branch, []string{"--default-branch", "--pr", "7"}, exitcode.Error, "give only one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code := tc.e.verifyResults(tc.args...); code != tc.code || !strings.Contains(tc.e.out.String(), tc.text) {
				t.Fatalf("exit %d, want %d with %q, output:\n%s", code, tc.code, tc.text, tc.e.out)
			}
		})
	}
	t.Run("main's from another run", func(t *testing.T) {
		branch.env["GITHUB_RUN_ID"] = "1"
		if code := branch.verifyResults("--default-branch"); code != exitcode.Fail || !strings.Contains(branch.out.String(), "the statement is from") {
			t.Fatalf("exit %d, output:\n%s", code, branch.out)
		}
	})
	// A container that was not given GITHUB_ACTIONS is detected as local, and so is --ci local.
	// The flag asks for this run, so it must not pass where the run is not known.
	t.Run("CI not detected as GitHub is an error", func(t *testing.T) {
		args := []string{"evidence", "verify-results", filepath.Join(branch.resultsDir(), opresults.StatementName("site-export")), "--dir", branch.dir, "--ci", "local"}
		branch.out.Reset()
		if code := Execute(branch.app, append(args, "--default-branch")); code != exitcode.Error || !strings.Contains(branch.out.String(), "this run is not known") {
			t.Fatalf("exit %d, output:\n%s", code, branch.out)
		}
		branch.out.Reset()
		if code := Execute(branch.app, args); code != exitcode.OK || !strings.Contains(branch.out.String(), "not checked without --default-branch") {
			t.Fatalf("without the flag: exit %d, output:\n%s", code, branch.out)
		}
	})
	t.Run("a run GitHub does not name is an error", func(t *testing.T) {
		delete(branch.env, "GITHUB_RUN_ID")
		if code := branch.verifyResults("--default-branch"); code != exitcode.Error || !strings.Contains(branch.out.String(), "GITHUB_RUN_ID") {
			t.Fatalf("exit %d, output:\n%s", code, branch.out)
		}
	})
}

func TestPermitVerifyKeepsTheTwoKindsApart(t *testing.T) {
	check := func(name string, e *readEnv, code int, text string, args ...string) {
		t.Helper()
		if got := e.permitVerify(args...); got != code || !strings.Contains(e.out.String(), text) {
			t.Errorf("%s: exit %d, want %d with %q, output:\n%s", name, got, code, text, e.out)
		}
	}
	branch := branchReadEnv(t, "push")
	branch.mustGateBranch(t)
	check("main's with no flag", branch, exitcode.OK, "the default branch main, asked for by a push event")
	check("main's with --pr", branch, exitcode.Fail, "not for pull request 7", "--pr", "7")
	check("both flags", branch, exitcode.Error, "give only one", "--pr", "7", "--default-branch")
	branch.env["GITHUB_RUN_ID"] = "1"
	check("another run", branch, exitcode.Fail, "Run gate --read in this run")
	delete(branch.env, "GITHUB_RUN_ID")
	check("a run GitHub does not name", branch, exitcode.Fail, "outside a GitHub Actions run")
	check("a run GitHub does not name, asked for", branch, exitcode.Error, "this run is not known", "--default-branch")
	// GitLab gives a commit, so this gets as far as the run.
	branch.env["CI_COMMIT_SHA"] = gateSHA
	check("another CI, asked for", branch, exitcode.Error, "this run is not known", "--ci", "gitlab", "--default-branch")
	check("another CI says the run was not checked", branch, exitcode.OK, "so the run was not checked", "--ci", "gitlab")

	pr := outputReadEnv(t)
	pr.mustGate(t)
	check("a preview's with --default-branch", pr, exitcode.Fail, "not for the default branch", "--default-branch")
}

// A pull request read is unchanged: the same fields, the v1 statement, and an index that fits
// the published schema.
func TestPullRequestReadIsUnchanged(t *testing.T) {
	e := outputReadEnv(t)
	p := e.mustGate(t)
	raw := mustRead(t, filepath.Join(e.dir, ".glassops", "permit.json"))
	if p.DefaultBranch != nil || p.Run != nil || strings.Contains(raw, `"default_branch":`) {
		t.Fatalf("PERMIT:\n%s", raw)
	}
	writingRead(t, 0, map[string]string{"results.json": `{}`})
	if code := e.runOp("site-export"); code != exitcode.OK {
		t.Fatalf("op exit %d:\n%s", code, e.out)
	}
	statement := filepath.Join(e.resultsDir(), opresults.StatementName("site-export"))
	validates(t, schemas.OpResults, statement)
	if s := mustRead(t, statement); !strings.Contains(s, `"schema":"glassops.op-results/v1"`) || strings.Contains(s, "default_branch") {
		t.Fatalf("statement:\n%s", s)
	}
	e.out.Reset()
	if code := e.exec("evidence", "pack", "--run", "r1"); code != exitcode.OK {
		t.Fatalf("pack exit %d:\n%s", code, e.out)
	}
	validates(t, schemas.EvidenceIndex, filepath.Join(e.dir, ".glassops", "evidence", "r1", "index.json"))
}
