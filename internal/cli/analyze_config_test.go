package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/run"
)

func TestAnalyzePassesConfigFileAndTargets(t *testing.T) {
	h := newHarness(t)
	h.write(t, "sfdx-project.json", "{}")
	h.write(t, "config/code-analyzer.yml", "engines: {}\n")
	h.write(t, "glassops.yaml", "version: 1\nanalyze:\n  enabled: true\n  config_file: config/code-analyzer.yml\n  target: [packages, \"force-app/**/*.cls\"]\n")
	var args []string
	analyzerRunner(t, h, &args, nil, true)
	if code := h.exec("analyze"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := flagValues(args, "--config-file"); len(got) != 1 || got[0] != "config/code-analyzer.yml" {
		t.Fatalf("config file %v", got)
	}
	if got := flagValues(args, "--target"); len(got) != 2 || got[0] != "packages" || got[1] != "force-app/**/*.cls" {
		t.Fatalf("targets %v", got)
	}
	if got := flagValues(args, "--workspace"); len(got) != 1 || got[0] != "." {
		t.Fatalf("workspace %v", got)
	}
	r := h.result(t, "analyze")
	if r.Facts["analyze.config_file"] != "config/code-analyzer.yml" || r.Facts["analyze.target"] != "packages,force-app/**/*.cls" {
		t.Fatalf("facts %v", r.Facts)
	}
}

func TestAnalyzeWithoutConfigFilePassesNone(t *testing.T) {
	h := newHarness(t)
	h.write(t, "sfdx-project.json", "{}")
	h.write(t, "glassops.yaml", analyzeOn)
	var args []string
	analyzerRunner(t, h, &args, nil, true)
	if code := h.exec("analyze"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := flagValues(args, "--config-file"); got != nil {
		t.Fatalf("config file %v", got)
	}
	if got := flagValues(args, "--target"); got != nil {
		t.Fatalf("targets %v", got)
	}
	r := h.result(t, "analyze")
	if _, ok := r.Facts["analyze.config_file"]; ok {
		t.Fatalf("facts %v", r.Facts)
	}
	if _, ok := r.Facts["analyze.target"]; ok {
		t.Fatalf("facts %v", r.Facts)
	}
}

func TestAnalyzeMissingConfigFileExits2BeforeRunning(t *testing.T) {
	for _, tc := range []struct{ name, setup string }{
		{"missing", ""},
		{"a folder", "dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.write(t, "sfdx-project.json", "{}")
			if tc.setup == "dir" {
				h.write(t, "config/code-analyzer.yml/inner.txt", "x")
			}
			h.write(t, "glassops.yaml", "version: 1\nanalyze:\n  enabled: true\n  config_file: config/code-analyzer.yml\n")
			var args []string
			analyzerRunner(t, h, &args, nil, true)
			if code := h.exec("analyze"); code != exitcode.Error {
				t.Fatalf("exit %d, output:\n%s", code, h.out)
			}
			if args != nil {
				t.Fatalf("ran the analyzer: %v", args)
			}
			r := h.result(t, "analyze")
			if r.Status != run.StatusError || !strings.Contains(r.Checks[0].Detail, "analyze.config_file config/code-analyzer.yml") {
				t.Fatalf("result %+v", r)
			}
		})
	}
}

// engineErrorOutput is analyzer output in the shape Code Analyzer 5 writes when the PMD engine
// cannot start: sf exits 0 and the failure is one severity 1 violation.
const engineErrorOutput = `{
  "violationCounts": {"total": 2, "sev1": 1, "sev2": 0, "sev3": 0, "sev4": 1, "sev5": 0},
  "violations": [
    {"rule": "UninstantiableEngineError", "engine": "pmd", "severity": 1, "message": "Failed to create engine with name 'pmd'.\nError: custom ruleset not found"},
    {"rule": "no-var", "engine": "eslint", "severity": 4, "message": "Unexpected var"}
  ]
}`

func TestAnalyzeEngineErrorExits2(t *testing.T) {
	for _, rule := range []string{"UninstantiableEngineError", "UnexpectedEngineError"} {
		t.Run(rule, func(t *testing.T) {
			h := newHarness(t)
			h.write(t, "sfdx-project.json", "{}")
			h.write(t, "glassops.yaml", analyzeOn)
			out := strings.Replace(engineErrorOutput, "UninstantiableEngineError", rule, 1)
			h.app.Run = func(_ string, name string, a ...string) ([]byte, error) {
				if name == "sf" && a[0] == "code-analyzer" {
					for i, v := range a {
						if v == "--output-file" {
							if err := os.WriteFile(a[i+1], []byte(out), 0o644); err != nil {
								t.Fatal(err)
							}
						}
					}
					return nil, nil
				}
				return h.tools.run(name, a...)
			}
			if code := h.exec("analyze"); code != exitcode.Error {
				t.Fatalf("exit %d, output:\n%s", code, h.out)
			}
			r := h.result(t, "analyze")
			last := r.Checks[len(r.Checks)-1]
			if r.Status != run.StatusError || !strings.Contains(last.Detail, "pmd "+rule+": Failed to create engine with name 'pmd'. Error: custom ruleset not found") {
				t.Fatalf("result %+v", r)
			}
			// The counts stay in the result as evidence of what the engines that ran found.
			if r.Facts["analyze.sev1"] != float64(1) {
				t.Fatalf("facts %v", r.Facts)
			}
		})
	}
}

func TestEngineErrors(t *testing.T) {
	if got := engineErrors([]byte(`not json`)); got != nil {
		t.Fatalf("bad json gave %v", got)
	}
	if got := engineErrors([]byte(`{"violations":[{"rule":"ApexDoc","engine":"pmd","message":"x"}]}`)); got != nil {
		t.Fatalf("ordinary violation gave %v", got)
	}
	long := strings.Repeat("é", 400)
	got := engineErrors([]byte(`{"violations":[{"rule":"UnexpectedEngineError","engine":"cpd","message":"` + long + `"}]}`))
	if len(got) != 1 || !strings.HasSuffix(got[0], "...") || len([]rune(got[0])) != len([]rune("cpd UnexpectedEngineError: "))+300+3 {
		t.Fatalf("got %q", got)
	}
}
