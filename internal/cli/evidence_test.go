package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/evidence"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

func readEvidenceIndex(t *testing.T, dir string) evidence.Index {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, evidence.IndexFile))
	if err != nil {
		t.Fatal(err)
	}
	var idx evidence.Index
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestEvidencePackOnGitHubUsesTheRunID(t *testing.T) {
	h := permitHarness(t)
	writePermit(t, h, 1, nil)
	outFile := filepath.Join(h.dir, "gh-output")
	h.env["GITHUB_OUTPUT"] = outFile
	h.env["GITHUB_RUN_ID"] = "47120963337"
	h.env["GITHUB_REPOSITORY"] = "o/r"

	if code := h.execGitHub("evidence", "pack"); code != exitcode.OK {
		t.Fatalf("exit %d\n%s", code, h.out)
	}
	dir := filepath.Join(h.dir, ".glassops", "evidence", "47120963337")
	idx := readEvidenceIndex(t, dir)
	if idx.Run != "47120963337" || idx.CI.Name != "github" || idx.CI.Repository != "o/r" || idx.Commit != testCommit {
		t.Fatalf("index %+v", idx)
	}
	if idx.Decision != evidence.DecisionAllow || idx.Target == nil || idx.Target.Name != "qa" {
		t.Fatalf("index %+v", idx)
	}
	if _, err := os.Stat(filepath.Join(dir, evidence.PermitFile)); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(outFile)
	if !strings.Contains(string(out), "evidence="+dir) {
		t.Fatalf("GITHUB_OUTPUT has no evidence folder: %q", out)
	}
	if !strings.Contains(h.out.String(), "evidence: 2 files in "+dir+", decision allow") {
		t.Fatalf("stdout %q", h.out)
	}
	// It writes no result of its own, so a later report does not count it.
	if _, err := os.Stat(filepath.Join(h.dir, ".glassops", "results", "evidence.json")); err == nil {
		t.Fatal("evidence pack wrote a result")
	}
}

func TestEvidencePackLocalNamesTheRunByTime(t *testing.T) {
	h := newHarness(t)
	seedResult(t, h, "gate", run.StatusFail)
	if code := h.exec("evidence", "pack"); code != exitcode.OK {
		t.Fatalf("a failed run still packs, exit %d\n%s", code, h.out)
	}
	idx := readEvidenceIndex(t, filepath.Join(h.dir, ".glassops", "evidence", "local-20261026T120000Z"))
	if idx.Decision != evidence.DecisionNone || idx.Status != "fail" || idx.CI.Name != "local" {
		t.Fatalf("index %+v", idx)
	}
}

func TestEvidencePackFlags(t *testing.T) {
	h := newHarness(t)
	seedResult(t, h, "gate", run.StatusPass)
	out := filepath.Join(h.dir, "upload")
	if code := h.exec("evidence", "pack", "--run", "nightly-7", "--out", out); code != exitcode.OK {
		t.Fatalf("exit %d\n%s", code, h.out)
	}
	if idx := readEvidenceIndex(t, out); idx.Run != "nightly-7" {
		t.Fatalf("run %q", idx.Run)
	}
}

func TestEvidencePackErrorsExitTwo(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, h *harness)
		args  []string
		want  string
	}{
		{"nothing to pack", func(*testing.T, *harness) {}, nil, "nothing to pack"},
		{"bad run name", func(t *testing.T, h *harness) { seedResult(t, h, "gate", run.StatusPass) }, []string{"--run", "../up"}, "run name"},
		{"folder holds files", func(t *testing.T, h *harness) {
			seedResult(t, h, "gate", run.StatusPass)
			h.write(t, "full/old.json", "{}")
		}, []string{"--out", "full"}, "not empty"},
		{"only an unreadable permit", func(t *testing.T, h *harness) {
			h.write(t, ".glassops/permit.json", "{not json")
		}, nil, "no readable PERMIT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			tc.setup(t, h)
			args := append([]string{"evidence", "pack"}, tc.args...)
			for i, a := range args {
				if a == "full" {
					args[i] = filepath.Join(h.dir, "full")
				}
			}
			if code := h.exec(args...); code != exitcode.Error {
				t.Fatalf("exit %d, want %d\n%s", code, exitcode.Error, h.out)
			}
			if !strings.Contains(h.out.String(), tc.want) {
				t.Fatalf("output does not say %q:\n%s", tc.want, h.out)
			}
		})
	}
}

func TestEvidencePackIsRegistered(t *testing.T) {
	root := NewRootCommand(newHarness(t).app)
	c, _, err := root.Find([]string{"evidence", "pack"})
	if err != nil || c.Name() != "pack" {
		t.Fatalf("evidence pack not registered: %v", err)
	}
	for _, f := range []string{"out", "run", "permit"} {
		if c.Flags().Lookup(f) == nil {
			t.Fatalf("evidence pack has no --%s", f)
		}
	}
}

// A deny or a failed step is evidence too, so evidence pack runs as a when: always step and
// packs every result the pipeline wrote before it.
func TestEvidencePackAsAnAlwaysPipelineStep(t *testing.T) {
	var calls []shellCall
	fakeShell(t, map[string]int{"lint": 1}, &calls, nil)
	h, _, cfgPath := runHarness(t, providers.ChangeSet{Manifest: "package.xml"}, `  pr:
    - plan
    - step: exec
      run: lint
    - step: evidence pack
      when: always
`)
	results := filepath.Join(t.TempDir(), "out")
	code := Execute(h.app, []string{"run", "pr", "--dir", h.dir, "--config", cfgPath, "--results-dir", results, "--ci", "local"})
	if code != exitcode.Fail {
		t.Fatalf("exit %d, want the failed lint's 1\n%s", code, h.out)
	}
	idx := readEvidenceIndex(t, filepath.Join(h.dir, ".glassops", "evidence", "local-20261026T120000Z"))
	var files []string
	for _, f := range idx.Files {
		files = append(files, f.Name)
	}
	// The harness clock is fixed, so both results start at once and sort by step name.
	sort.Strings(files)
	if strings.Join(files, " ") != "exec.1.json plan.json" || idx.Status != "fail" || idx.Decision != evidence.DecisionNone {
		t.Fatalf("index files %v, status %q, decision %q", files, idx.Status, idx.Decision)
	}
}

// A re-run keeps GITHUB_RUN_ID, so each later attempt gets its own folder and the attempts never
// mix. The first attempt keeps the plain run id.
func TestEvidencePackReRunGetsItsOwnFolder(t *testing.T) {
	for attempt, want := range map[string]string{"1": "555", "2": "555-2", "": "555"} {
		t.Run("attempt "+attempt, func(t *testing.T) {
			h := newHarness(t)
			seedResult(t, h, "gate", run.StatusPass)
			h.env["GITHUB_ACTIONS"] = "true"
			h.env["GITHUB_RUN_ID"] = "555"
			h.env["GITHUB_RUN_ATTEMPT"] = attempt
			if code := Execute(h.app, []string{"evidence", "pack", "--dir", h.dir, "--ci", "github"}); code != exitcode.OK {
				t.Fatalf("exit %d\n%s", code, h.out)
			}
			idx := readEvidenceIndex(t, filepath.Join(h.dir, ".glassops", "evidence", want))
			if idx.Run != want || idx.CI.RunID != "555" || idx.CI.RunAttempt != attempt {
				t.Fatalf("index run %q ci %+v", idx.Run, idx.CI)
			}
		})
	}
}

// An unreadable PERMIT warns, and the step results are still packed.
func TestEvidencePackUnreadablePermitWarns(t *testing.T) {
	h := newHarness(t)
	seedResult(t, h, "gate", run.StatusFail)
	h.write(t, ".glassops/permit.json", "{not json")
	if code := h.exec("evidence", "pack"); code != exitcode.OK {
		t.Fatalf("exit %d\n%s", code, h.out)
	}
	if !strings.Contains(h.out.String(), "left out permit.json: it is not a readable PERMIT") {
		t.Fatalf("no warning:\n%s", h.out)
	}
}

func TestEvidenceRollupCountsARealPermit(t *testing.T) {
	h := permitHarness(t)
	writePermit(t, h, 1, func(p *permit.Permit) {
		p.Checks = []policy.Result{
			{Rule: "plan_not_empty", Outcome: policy.Pass},
			{Rule: "coverage_min", Outcome: policy.Skipped},
		}
	})
	glassops := filepath.Join(h.dir, ".glassops")

	if code := h.exec("evidence", "rollup", glassops, "--json"); code != exitcode.OK {
		t.Fatalf("exit %d\n%s", code, h.out)
	}
	var r evidence.Rollup
	if err := json.Unmarshal(h.out.Bytes(), &r); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if r.Permits != 1 || r.Decisions.Allow != 1 || r.ByTier["qa"] == nil || r.ByKind["deploy"] == nil ||
		r.Signing["HMAC-SHA256"] != 1 || len(r.Rules) != 2 || r.Rules[0].Rule != "coverage_min" || r.Rules[0].Skipped != 1 {
		t.Fatalf("rollup %+v", r)
	}
	if r.SignaturesChecked || !r.Created.Equal(h.app.Now()) {
		t.Fatalf("header %+v", r)
	}

	h.out.Reset()
	if code := h.exec("evidence", "rollup", glassops, "--since", "2026-10-26", "--until", "2026-10-27T00:00:00Z"); code != exitcode.OK {
		t.Fatalf("exit %d\n%s", code, h.out)
	}
	for _, s := range []string{"evidence rollup: 1 PERMITs issued", "Signatures were not checked.", "plan_not_empty", "Range: issued from 2026-10-26T00:00:00Z until before 2026-10-27T00:00:00Z"} {
		if !strings.Contains(h.out.String(), s) {
			t.Fatalf("text has no %q:\n%s", s, h.out)
		}
	}
	// It writes no result of its own.
	if entries, _ := os.ReadDir(filepath.Join(glassops, "results")); len(entries) != 0 {
		t.Fatalf("evidence rollup wrote results: %v", entries)
	}
}

func TestEvidenceRollupRefuses(t *testing.T) {
	h := newHarness(t)
	empty := t.TempDir()
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no permit", []string{empty}, "no readable PERMIT"},
		{"missing path", []string{filepath.Join(empty, "missing")}, "missing"},
		{"bad since", []string{empty, "--since", "yesterday"}, "--since \"yesterday\" is neither"},
		{"since after until", []string{empty, "--since", "2026-12-02", "--until", "2026-12-01"}, "is not before --until"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.out.Reset()
			if code := h.exec(append([]string{"evidence", "rollup"}, tc.args...)...); code != exitcode.Error {
				t.Fatalf("exit %d\n%s", code, h.out)
			}
			if !strings.Contains(h.out.String(), tc.want) {
				t.Fatalf("output has no %q:\n%s", tc.want, h.out)
			}
		})
	}
	h.out.Reset()
	if code := h.exec("evidence", "rollup"); code == exitcode.OK {
		t.Fatalf("no path accepted\n%s", h.out)
	}
}
