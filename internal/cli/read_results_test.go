package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/evidence"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/opresults"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// outputReadEnv is newReadEnv with site-export writing to {output}, the pull request's run on
// its second attempt and this run on its third.
func outputReadEnv(t *testing.T) *readEnv {
	t.Helper()
	e := newReadEnv(t, readSigstorePermit, "")
	cfg := strings.Replace(readConfig(readSigstorePermit, ""), `run: [node, web/read.mjs, "{reads}"]`, `run: [node, web/read.mjs, "{reads}", "{output}/results.json"]`, 1)
	e.write(t, "glassops.yaml", cfg)
	e.ev.attempt = 2
	e.env["GITHUB_RUN_ATTEMPT"] = "3"
	return e
}

func (e *readEnv) resultsDir() string { return filepath.Join(e.dir, ".glassops", "results") }

// writingRead makes the read command write files into its output folder, and records the folder
// it was given in the environment and in its arguments.
func writingRead(t *testing.T, code int, files map[string]string) (calls *int, envDir, argDir *string) {
	t.Helper()
	var n int
	var fromEnv, fromArg string
	saved := sessionArgvRunner
	t.Cleanup(func() { sessionArgvRunner = saved })
	sessionArgvRunner = func(_ context.Context, _ string, env []string, argv []string, _, _ io.Writer) (int, error) {
		n++
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, opresults.OutputEnv+"="); ok {
				fromEnv = v
			}
		}
		fromArg = strings.TrimSuffix(argv[len(argv)-1], "/results.json")
		for name, body := range files {
			p := filepath.Join(fromEnv, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Error(err)
			}
		}
		return code, nil
	}
	return &n, &fromEnv, &fromArg
}

func (e *readEnv) runOp(name string) int {
	e.writeEvent()
	e.out.Reset()
	return e.op(name)
}

func (e *readEnv) verifyResults(extra ...string) int {
	e.out.Reset()
	args := append([]string{"evidence", "verify-results", filepath.Join(e.resultsDir(), opresults.StatementName("site-export")), "--dir", e.dir, "--ci", "github"}, extra...)
	return Execute(e.app, args)
}

func TestReadOpSignsAResultsStatement(t *testing.T) {
	e := outputReadEnv(t)
	p := e.mustGate(t)
	calls, envDir, argDir := writingRead(t, 0, map[string]string{"results.json": `{"rows":2}`, "pages/home.json": "{}"})
	if code := e.runOp("site-export"); code != exitcode.OK || *calls != 1 {
		t.Fatalf("exit %d, ran %d, output:\n%s", code, *calls, e.out)
	}
	out := filepath.Join(e.resultsDir(), opresults.OutputName("site-export"))
	if *envDir != out || *argDir != out {
		t.Fatalf("the command got %q in %s and %q in its arguments, want %q", *envDir, opresults.OutputEnv, *argDir, out)
	}
	r := e.result(t, "op.site-export")
	if checkStatus(r, checkResults) != run.StatusPass || r.Facts["op.results_files"] != float64(2) {
		t.Fatalf("checks %+v facts %v", r.Checks, r.Facts)
	}

	data, err := os.ReadFile(filepath.Join(e.resultsDir(), opresults.StatementName("site-export")))
	if err != nil {
		t.Fatal(err)
	}
	st, err := opresults.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := permit.Digest(p)
	switch {
	case st.Operation != "site-export", st.Permit.ID != p.ID, st.Permit.SHA256 != digest, st.Permit.Kind != permit.KindRead:
		t.Fatalf("permit: %+v", st)
	case st.Request.ArgvSHA256 == "" || st.Request.Params["reads"].SHA256 != p.OperationParams["site-export"]["reads"].SHA256:
		t.Fatalf("request: %+v", st.Request)
	case st.Target != opresults.Target{Name: "prod", ID: p.Target.ID, Login: "site-build"}:
		t.Fatalf("target: %+v", st.Target)
	case st.PullRequest == nil || *st.PullRequest != opresults.PullRequest{Number: readPR, HeadSHA: readPRHead, RunID: "4242", RunAttempt: "2"}:
		t.Fatalf("pull request: %+v", st.PullRequest)
	case st.Run == nil || st.Run.ID != gateRunID || st.Run.Attempt != "3":
		t.Fatalf("run: %+v", st.Run)
	case len(st.Files) != 2 || st.Files[0].Path != "pages/home.json" || st.Files[1].Path != "results.json":
		t.Fatalf("files: %+v", st.Files)
	case st.ExitCode != 0 || st.FinishedAt.Before(st.StartedAt):
		t.Fatalf("times or exit: %+v", st)
	}
	// The login's username is never in the statement.
	if bytes.Contains(data, []byte("example.com")) {
		t.Fatalf("the statement holds a username: %s", data)
	}

	permitPath := filepath.Join(e.dir, ".glassops", "permit.json")
	if code := e.verifyResults("--permit", permitPath, "--pr", "7", "--pr-head", readPRHead); code != exitcode.OK {
		t.Fatalf("verify exit %d, output:\n%s", code, e.out)
	}
	for _, want := range []string{"signed by " + sigstoreIdentity, "2 files", "PERMIT " + p.ID, "verify-results: pass"} {
		if !strings.Contains(e.out.String(), want) {
			t.Fatalf("want %q in:\n%s", want, e.out)
		}
	}
	if code := e.verifyResults("--pr", "8"); code != exitcode.Fail || !strings.Contains(e.out.String(), "not 8") {
		t.Fatalf("another pull request: exit %d, output:\n%s", code, e.out)
	}

	// A changed file, a file added after the read, and a changed statement each fail.
	results := filepath.Join(out, "results.json")
	_ = os.WriteFile(results, []byte(`{"rows":3}`), 0o644)
	if code := e.verifyResults(); code != exitcode.Fail || !strings.Contains(e.out.String(), "results.json differs") {
		t.Fatalf("changed file: exit %d, output:\n%s", code, e.out)
	}
	_ = os.WriteFile(results, []byte(`{"rows":2}`), 0o644)
	_ = os.WriteFile(filepath.Join(out, "extra.json"), []byte("{}"), 0o644)
	if code := e.verifyResults(); code != exitcode.Fail || !strings.Contains(e.out.String(), "extra.json is not in the statement") {
		t.Fatalf("added file: exit %d, output:\n%s", code, e.out)
	}
	_ = os.Remove(filepath.Join(out, "extra.json"))
	if code := e.verifyResults(); code != exitcode.OK {
		t.Fatalf("restored: exit %d, output:\n%s", code, e.out)
	}
	statement := filepath.Join(e.resultsDir(), opresults.StatementName("site-export"))
	_ = os.WriteFile(statement, bytes.Replace(data, []byte(`"number":7`), []byte(`"number":8`), 1), 0o644)
	if code := e.verifyResults(); code != exitcode.Fail || !strings.Contains(e.out.String(), "signature:") {
		t.Fatalf("changed statement: exit %d, output:\n%s", code, e.out)
	}
	_ = os.WriteFile(statement, data, 0o644)
	if code := e.verifyResults("--bundle", filepath.Join(e.dir, "missing.json")); code != exitcode.Error {
		t.Fatalf("missing bundle: exit %d, output:\n%s", code, e.out)
	}

	// The pack carries the statement and its bundle.
	e.out.Reset()
	ev := filepath.Join(t.TempDir(), "ev")
	if code := Execute(e.app, []string{"evidence", "pack", "--dir", e.dir, "--ci", "github", "--out", ev}); code != exitcode.OK {
		t.Fatalf("pack exit %d, output:\n%s", code, e.out)
	}
	raw, err := os.ReadFile(filepath.Join(ev, evidence.IndexFile))
	if err != nil {
		t.Fatal(err)
	}
	var idx evidence.Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, f := range idx.Files {
		kinds[f.Name] = f.Kind
	}
	if kinds[opresults.StatementName("site-export")] != evidence.KindReadResults || kinds[opresults.BundleName("site-export")] != evidence.KindReadResultsBundle {
		t.Fatalf("index files %v, skipped %+v", kinds, idx.Skipped)
	}
	packed, err := os.ReadFile(filepath.Join(ev, opresults.StatementName("site-export")))
	if err != nil || !bytes.Equal(packed, data) {
		t.Fatalf("the packed statement differs: %v", err)
	}
}

func TestReadOpResultsRefusals(t *testing.T) {
	t.Run("an output folder left behind", func(t *testing.T) {
		e := outputReadEnv(t)
		e.mustGate(t)
		if err := os.MkdirAll(filepath.Join(e.resultsDir(), opresults.OutputName("site-export")), 0o755); err != nil {
			t.Fatal(err)
		}
		calls, _, _ := writingRead(t, 0, nil)
		if code := e.runOp("site-export"); code != exitcode.Error || *calls != 0 || !strings.Contains(e.out.String(), "already exists") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, *calls, e.out)
		}
	})
	t.Run("another workflow run", func(t *testing.T) {
		e := outputReadEnv(t)
		e.mustGate(t)
		e.ev.id = 9999
		calls, _, _ := writingRead(t, 0, nil)
		if code := e.runOp("site-export"); code != exitcode.Error || *calls != 0 || !strings.Contains(e.out.String(), "was made for workflow run 4242") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, *calls, e.out)
		}
	})
	t.Run("the command failed", func(t *testing.T) {
		e := outputReadEnv(t)
		e.mustGate(t)
		calls, _, _ := writingRead(t, 1, map[string]string{"results.json": "partial"})
		if code := e.runOp("site-export"); code != exitcode.Fail || *calls != 1 {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, *calls, e.out)
		}
		if checkStatus(e.result(t, "op.site-export"), checkResults) != run.StatusSkipped {
			t.Fatalf("checks %+v", e.result(t, "op.site-export").Checks)
		}
		if _, err := os.Stat(filepath.Join(e.resultsDir(), opresults.StatementName("site-export"))); err == nil {
			t.Fatal("a failed read got a statement")
		}
	})
	t.Run("signing failed", func(t *testing.T) {
		e := outputReadEnv(t)
		e.mustGate(t)
		t.Setenv(permit.OIDCRequestTokenEnv, "")
		calls, _, _ := writingRead(t, 0, map[string]string{"results.json": "{}"})
		if code := e.runOp("site-export"); code != exitcode.Error || *calls != 1 || !strings.Contains(e.out.String(), "not vouched for") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, *calls, e.out)
		}
		if checkStatus(e.result(t, "op.site-export"), checkResults) != run.StatusError {
			t.Fatalf("checks %+v", e.result(t, "op.site-export").Checks)
		}
		if _, err := os.Stat(filepath.Join(e.resultsDir(), opresults.StatementName("site-export"))); err == nil {
			t.Fatal("an unsigned statement was written")
		}
	})
	t.Run("a read with no {output} still gets a folder and a statement", func(t *testing.T) {
		e := newReadEnv(t, readSigstorePermit, "")
		e.mustGate(t)
		calls, envDir, _ := writingRead(t, 0, map[string]string{"r.json": "{}"})
		if code := e.runOp("site-export"); code != exitcode.OK || *calls != 1 || *envDir == "" {
			t.Fatalf("exit %d, ran %d, env %q, output:\n%s", code, *calls, *envDir, e.out)
		}
		if !slices.Contains(e.result(t, "op.site-export").Artifacts, filepath.Join(e.resultsDir(), opresults.StatementName("site-export"))) {
			t.Fatalf("artifacts %v", e.result(t, "op.site-export").Artifacts)
		}
	})
}

func TestVerifyResultsRefusesAnEmptyFlag(t *testing.T) {
	e := outputReadEnv(t)
	e.mustGate(t)
	writingRead(t, 0, map[string]string{"results.json": "{}"})
	if code := e.runOp("site-export"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, e.out)
	}
	for _, args := range [][]string{{"--pr-head", ""}, {"--pr", "0"}, {"--permit", ""}} {
		if code := e.verifyResults(args...); code != exitcode.Error || strings.Contains(e.out.String(), "verify-results: pass") {
			t.Errorf("%v: exit %d, output:\n%s", args, code, e.out)
		}
	}
}

func TestReadOpLeavesNoStatementItDidNotSign(t *testing.T) {
	t.Run("a statement left from an earlier run", func(t *testing.T) {
		e := outputReadEnv(t)
		e.mustGate(t)
		e.write(t, ".glassops/results/"+opresults.StatementName("site-export"), "{}")
		calls, _, _ := writingRead(t, 0, nil)
		if code := e.runOp("site-export"); code != exitcode.Error || *calls != 0 || !strings.Contains(e.out.String(), "already exists") {
			t.Fatalf("exit %d, ran %d, output:\n%s", code, *calls, e.out)
		}
		if _, err := os.Stat(filepath.Join(e.resultsDir(), opresults.OutputName("site-export"))); err == nil {
			t.Fatal("the output folder was made anyway")
		}
	})
	t.Run("a statement the failed command planted", func(t *testing.T) {
		e := outputReadEnv(t)
		e.mustGate(t)
		saved := sessionArgvRunner
		t.Cleanup(func() { sessionArgvRunner = saved })
		sessionArgvRunner = func(_ context.Context, _ string, _ []string, _ []string, _, _ io.Writer) (int, error) {
			for _, n := range []string{opresults.StatementName("site-export"), opresults.BundleName("site-export")} {
				_ = os.WriteFile(filepath.Join(e.resultsDir(), n), []byte("{}"), 0o644)
			}
			return 1, nil
		}
		if code := e.runOp("site-export"); code != exitcode.Fail {
			t.Fatalf("exit %d, output:\n%s", code, e.out)
		}
		for _, n := range []string{opresults.StatementName("site-export"), opresults.BundleName("site-export")} {
			if _, err := os.Stat(filepath.Join(e.resultsDir(), n)); err == nil {
				t.Errorf("%s was left behind", n)
			}
		}
	})
}
