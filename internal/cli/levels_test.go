package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

func TestPickLevel(t *testing.T) {
	levels := map[string]config.LevelList{
		"prod":    {"RunLocalTests", "RunRelevantTests"},
		"default": {"RunSpecifiedTests"},
	}
	cases := []struct {
		name, tier, chosen string
		want               levelPick
		err                string
	}{
		{"tier default", "prod", "", levelPick{"RunLocalTests", "default"}, ""},
		{"listed choice", "prod", "RunRelevantTests", levelPick{"RunRelevantTests", "argument"}, ""},
		{"the default chosen by name is still an argument", "prod", "RunLocalTests", levelPick{"RunLocalTests", "argument"}, ""},
		{"default entry", "qa", "", levelPick{"RunSpecifiedTests", "default"}, ""},
		{"not listed", "prod", "NoTestRun", levelPick{}, "allowed: RunLocalTests, RunRelevantTests"},
		{"listed for another tier only", "qa", "RunRelevantTests", levelPick{}, "allowed: RunSpecifiedTests"},
	}
	for _, tc := range cases {
		got, err := pickLevel(settingSalesforceLevel, levels, tc.tier, tc.chosen)
		if tc.err != "" {
			var ee *exitcode.ExitError
			if err == nil || !strings.Contains(err.Error(), tc.err) || !errorsAs(err, &ee) || ee.Code != exitcode.Error {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: %+v, %v", tc.name, got, err)
		}
	}
	// A tier with no list, and no setting at all: the default is empty and a choice is refused.
	if got, err := pickLevel(settingSalesforceLevel, nil, "prod", ""); err != nil || got.Level != "" || got.Source != "default" {
		t.Errorf("no setting: %+v, %v", got, err)
	}
	if _, err := pickLevel(settingSalesforceLevel, nil, "prod", "RunLocalTests"); err == nil || !strings.Contains(err.Error(), "lists none") {
		t.Errorf("a choice with no list: %v", err)
	}
}

func TestChosenTestLevelFlagBeatsEnv(t *testing.T) {
	h := newHarness(t)
	g := &globals{}
	if got := h.app.chosenTestLevel(g); got != "" {
		t.Fatalf("nothing set: %q", got)
	}
	h.env[testLevelEnv] = " RunRelevantTests "
	if got := h.app.chosenTestLevel(g); got != "RunRelevantTests" {
		t.Fatalf("env: %q", got)
	}
	g.testLevel = "RunLocalTests"
	if got := h.app.chosenTestLevel(g); got != "RunLocalTests" {
		t.Fatalf("flag: %q", got)
	}
}

const levelConfig = `version: 1
targets:
  qa:
    id: 00D000000000002AAA
    tier: qa
    auth: { method: sfdx-url, url: $SF_QA_AUTH_URL }
  scratch:
    id: 00D000000000003AAA
    tier: ephemeral
    auth: { method: sfdx-url, url: $SF_SCRATCH_AUTH_URL }
salesforce:
  test_level:
    qa: [RunLocalTests, RunRelevantTests]
    ephemeral: NoTestRun
test:
  level:
    qa: [RunLocalTests, RunAllTestsInOrg]
`

func TestValidateUsesTheChosenLevel(t *testing.T) {
	h, fp := validateHarness(t)
	h.write(t, "glassops.yaml", levelConfig)
	var passed []string
	fp.validateFn = func(_ providers.Target, _ providers.ChangeSet, o providers.ValidateOptions) (providers.ValidateResult, error) {
		passed = append(passed, o.TestLevel)
		return passingResult(), nil
	}
	if code := h.exec("validate", "--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d", code)
	}
	if r := h.result(t, "validate"); r.Facts["validate.test_level"] != "RunLocalTests" || r.Facts["validate.test_level_source"] != "default" {
		t.Fatalf("facts %v", r.Facts)
	}
	if code := h.exec("validate", "--target", "qa", "--test-level", "RunRelevantTests"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if r := h.result(t, "validate"); r.Facts["validate.test_level"] != "RunRelevantTests" || r.Facts["validate.test_level_source"] != "argument" {
		t.Fatalf("facts %v", r.Facts)
	}
	// The environment is the fallback.
	h.env[testLevelEnv] = "RunRelevantTests"
	if code := h.exec("validate", "--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d", code)
	}
	if want := []string{"RunLocalTests", "RunRelevantTests", "RunRelevantTests"}; strings.Join(passed, ",") != strings.Join(want, ",") {
		t.Fatalf("levels passed %v, want %v", passed, want)
	}
}

func TestValidateRefusesALevelOutsideTheListBeforeAnyLogin(t *testing.T) {
	h, fp := validateHarness(t)
	h.write(t, "glassops.yaml", levelConfig)
	logins := 0
	fp.auth = func(providers.Target) error { logins++; return nil }
	if code := h.exec("validate", "--target", "qa", "--test-level", "RunAllTestsInOrg"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if logins != 0 || len(fp.sessions) != 0 {
		t.Fatalf("logins %d, sessions %d", logins, len(fp.sessions))
	}
	if !strings.Contains(h.out.String(), "allowed: RunLocalTests, RunRelevantTests") {
		t.Fatalf("the message does not name the allowed levels:\n%s", h.out)
	}
	// The ephemeral tier lists one level, so it is checked against that list.
	if code := h.exec("validate", "--target", "scratch", "--test-level", "RunRelevantTests"); code != exitcode.Error || logins != 0 {
		t.Fatalf("exit %d, logins %d", code, logins)
	}
}

func TestTestCommandUsesAndChecksTheChosenLevel(t *testing.T) {
	h, fp := testHarness(t, "")
	h.write(t, "glassops.yaml", levelConfig)
	var got string
	fp.runTests = func(_ providers.Session, r providers.TestRequest) (providers.TestResult, error) {
		got = r.TestLevel
		return goodTestResult(), nil
	}
	if code := h.exec("test", "--target", "qa"); code != exitcode.OK || got != "RunLocalTests" {
		t.Fatalf("exit %d, level %q", code, got)
	}
	if r := h.result(t, "test"); r.Facts["test.level"] != "RunLocalTests" || r.Facts["test.level_source"] != "default" {
		t.Fatalf("facts %v", r.Facts)
	}
	if code := h.exec("test", "--target", "qa", "--test-level", "RunAllTestsInOrg"); code != exitcode.OK || got != "RunAllTestsInOrg" {
		t.Fatalf("exit %d, level %q", code, got)
	}
	if r := h.result(t, "test"); r.Facts["test.level_source"] != "argument" {
		t.Fatalf("facts %v", r.Facts)
	}
	logins := len(fp.sessions)
	if code := h.exec("test", "--target", "qa", "--test-level", "RunRelevantTests"); code != exitcode.Error || len(fp.sessions) != logins {
		t.Fatalf("exit %d, sessions %d to %d", code, logins, len(fp.sessions))
	}
}

// --level is the older flag of test. It wins over --test-level, and the tier's list holds it too.
// A tier with no list takes any level, as before lists existed.
func TestTestLevelFlagIsHeldToTheTiersList(t *testing.T) {
	list := "test: { level: { qa: [RunLocalTests, RunAllTestsInOrg] } }\n"
	byDefault := "test: { level: { default: RunLocalTests } }\n"
	cases := []struct {
		name, test string
		args       []string
		code       int
		level      string
	}{
		{"listed", list, []string{"--level", "RunAllTestsInOrg"}, exitcode.OK, "RunAllTestsInOrg"},
		{"not listed", list, []string{"--level", "RunSpecifiedTests", "--tests", "A"}, exitcode.Error, ""},
		{"not listed, with a listed --test-level", list, []string{"--level", "RunSpecifiedTests", "--test-level", "RunLocalTests"}, exitcode.Error, ""},
		{"wins over --test-level", list, []string{"--level", "RunAllTestsInOrg", "--test-level", "RunLocalTests"}, exitcode.OK, "RunAllTestsInOrg"},
		{"the default list holds it", byDefault, []string{"--level", "RunSpecifiedTests"}, exitcode.Error, ""},
		{"no list", "", []string{"--level", "RunSpecifiedTests", "--tests", "A"}, exitcode.OK, "RunSpecifiedTests"},
		{"no list, --test-level", "", []string{"--test-level", "RunSpecifiedTests"}, exitcode.Error, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, fp := testHarness(t, "")
			base, _, _ := strings.Cut(testConfigHead, "test:")
			h.write(t, "glassops.yaml", base+tc.test)
			got := ""
			fp.runTests = func(_ providers.Session, r providers.TestRequest) (providers.TestResult, error) {
				got = r.TestLevel
				return goodTestResult(), nil
			}
			code := h.exec(append([]string{"test", "--target", "qa"}, tc.args...)...)
			if code != tc.code || got != tc.level {
				t.Fatalf("exit %d, level %q, want %d and %q. output:\n%s", code, got, tc.code, tc.level, h.out)
			}
			if tc.code != exitcode.OK && len(fp.sessions) != 0 {
				t.Fatal("logged in before refusing the level")
			}
		})
	}
}

func TestGateBindsTheChosenLevelInThePermit(t *testing.T) {
	cfg := strings.Replace(gateConfig, "test_level: { prod: RunLocalTests }", "test_level: { prod: [RunLocalTests, RunRelevantTests] }", 1)
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, cfg)
	if code := h.gate("--target", "prod"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p := readPermit(t, h)
	d := readFacts(t, h)
	if v, _ := d.String(factPermitTestLevel); p.TestLevel != "RunLocalTests" || v != "RunLocalTests" {
		t.Fatalf("PERMIT level %q, fact %q", p.TestLevel, v)
	}
	if v, _ := d.String(factPermitTestLevelSource); v != "default" {
		t.Fatalf("source %q", v)
	}
	if code := h.gate("--target", "prod", "--test-level", "RunRelevantTests"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	p = readPermit(t, h)
	d = readFacts(t, h)
	if v, _ := d.String(factPermitTestLevel); p.TestLevel != "RunRelevantTests" || v != "RunRelevantTests" {
		t.Fatalf("PERMIT level %q, fact %q", p.TestLevel, v)
	}
	if v, _ := d.String(factPermitTestLevelSource); v != "argument" {
		t.Fatalf("source %q", v)
	}
	// A level outside the list stops gate before any login and writes no PERMIT.
	h2, fp := gateHarness(t, cfg)
	logins := 0
	fp.auth = func(providers.Target) error { logins++; return nil }
	if code := h2.gate("--target", "prod", "--test-level", "NoTestRun"); code != exitcode.Error || logins != 0 {
		t.Fatalf("exit %d, logins %d", code, logins)
	}
	if r := h2.result(t, "gate"); r.Status != run.StatusError {
		t.Fatalf("status %s", r.Status)
	}
}

// A tier with no list gives a PERMIT with no test level, so it has the bytes it always had.
func TestGateWithNoConfiguredLevelWritesNoTestLevel(t *testing.T) {
	installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
	h, _ := gateHarness(t, gateConfig)
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if p := readPermit(t, h); p.TestLevel != "" {
		t.Fatalf("level %q", p.TestLevel)
	}
	canon, err := permit.Canonical(readPermit(t, h))
	if err != nil || strings.Contains(strings.ReplaceAll(string(canon), `"test_level":"RunLocalTests"`, ""), "test_level") {
		t.Fatalf("canonical bytes carry a level: %s %v", canon, err)
	}
	if _, ok := readFacts(t, h).Get(factPermitTestLevel); ok {
		t.Fatal("permit.test_level is set with no level")
	}
}

// A validation binds only at the PERMIT's level.
func TestGateBindsAValidationOnlyAtThePermitsLevel(t *testing.T) {
	cfg := strings.Replace(gateConfig, "test_level: { prod: RunLocalTests }", "test_level: { prod: [RunLocalTests, RunRelevantTests] }", 1)
	for _, tc := range []struct {
		chosen string
		bound  bool
	}{{"", true}, {"RunRelevantTests", false}} {
		installGateFakes(t, fixedRule("plan_not_empty", policy.Pass))
		h, _ := gateHarness(t, cfg)
		r := run.New("validate", nil)
		r.Target, r.Status = "prod", run.StatusPass
		r.Facts["salesforce.deploy_id"] = "0Af000000000001AAA"
		r.Facts["salesforce.check_only"] = true
		r.Facts["validate.test_level"] = "RunLocalTests"
		r.Facts["validate.plan_sha256"] = planHash(t, h)
		r.Facts["validate.change_set_sha256"] = changeSetHash(t, h)
		writeResult(t, h, r)
		args := []string{"--target", "prod"}
		if tc.chosen != "" {
			args = append(args, "--test-level", tc.chosen)
		}
		if code := h.gate(args...); code != exitcode.OK {
			t.Fatalf("exit %d, output:\n%s", code, h.out)
		}
		p := readPermit(t, h)
		c, _ := findCheck(p.Checks, "validation.bound")
		if (p.Validation != nil) != tc.bound {
			t.Fatalf("chosen %q: validation %+v, check %+v", tc.chosen, p.Validation, c)
		}
		if !tc.bound && (c.Outcome != policy.Skipped || !strings.Contains(c.Detail, `"RunLocalTests"`) || !strings.Contains(c.Detail, `"RunRelevantTests"`)) {
			t.Fatalf("the reason does not name both levels: %+v", c)
		}
	}
}

const deployLevelConfig = `version: 1
targets:
  qa:
    id: 00D000000000002AAA
    tier: qa
    auth: { method: sfdx-url, url: $SF_QA_AUTH_URL }
salesforce:
  test_level: { qa: [RunLocalTests, RunRelevantTests] }
`

func TestDeployRunsAtThePermitsLevel(t *testing.T) {
	// The PERMIT's level wins over the config's default.
	h := newDeployHarness(t, deployLevelConfig, func(p *permit.Permit) { p.TestLevel, p.Validation = "RunRelevantTests", nil })
	if code := h.run(); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if h.opts.TestLevel != "RunRelevantTests" {
		t.Fatalf("deploy ran at %q", h.opts.TestLevel)
	}
	if r := h.result(t, "deploy"); r.Facts["deploy.test_level"] != "RunRelevantTests" {
		t.Fatalf("fact %v", r.Facts["deploy.test_level"])
	}
	// An older PERMIT has none, so the config's default stands.
	old := newDeployHarness(t, deployLevelConfig, func(p *permit.Permit) { p.Validation = nil })
	if code := old.run(); code != exitcode.OK || old.opts.TestLevel != "RunLocalTests" {
		t.Fatalf("exit %d, level %q", code, old.opts.TestLevel)
	}
}

func TestDeployRefusesALevelThatDiffersFromThePermit(t *testing.T) {
	cases := []struct {
		name, chosen, permitLevel, want string
		code                            int
	}{
		{"differs", "RunRelevantTests", "RunLocalTests", "run gate again", exitcode.Error},
		{"matches", "RunRelevantTests", "RunRelevantTests", "", exitcode.OK},
		{"outside the list", "RunAllTestsInOrg", "RunLocalTests", "allowed: RunLocalTests, RunRelevantTests", exitcode.Error},
		{"an older PERMIT binds none", "RunRelevantTests", "", "binds no test level", exitcode.Error},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newDeployHarness(t, deployLevelConfig, func(p *permit.Permit) { p.TestLevel, p.Validation = tc.permitLevel, nil })
			if code := h.run("--test-level", tc.chosen); code != tc.code {
				t.Fatalf("exit %d, want %d. output:\n%s", code, tc.code, h.out)
			}
			if tc.code == exitcode.Error && (h.authCalls != 0 || h.fp.deployCalls != 0) {
				t.Fatalf("logged in (%d) or deployed (%d)", h.authCalls, h.fp.deployCalls)
			}
			if !strings.Contains(strings.ToLower(h.out.String()), strings.ToLower(tc.want)) {
				t.Fatalf("output lacks %q:\n%s", tc.want, h.out)
			}
		})
	}
}

func errorsAs(err error, target **exitcode.ExitError) bool { return errors.As(err, target) }

func TestRunForwardsTheChosenLevelToEveryStep(t *testing.T) {
	h, _, cfgPath := runHarness(t, providers.ChangeSet{Manifest: "package.xml"}, "  pr:\n    - plan\n")
	if code := h.exec("run", "pr", "--config", cfgPath, "--dry-run"); code != exitcode.OK {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(h.out.String(), "--test-level") {
		t.Fatalf("a level was forwarded with none chosen:\n%s", h.out)
	}
	h.out.Reset()
	if code := h.exec("run", "pr", "--config", cfgPath, "--dry-run", "--test-level", "RunRelevantTests"); code != exitcode.OK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(h.out.String(), "--test-level=RunRelevantTests") {
		t.Fatalf("the flag was not forwarded:\n%s", h.out)
	}
	h.out.Reset()
	h.env[testLevelEnv] = "RunLocalTests"
	if code := h.exec("run", "pr", "--config", cfgPath, "--dry-run"); code != exitcode.OK || !strings.Contains(h.out.String(), "--test-level=RunLocalTests") {
		t.Fatalf("exit %d, the environment level was not forwarded:\n%s", code, h.out)
	}
}

func TestDoctorReportsTheAllowedLevels(t *testing.T) {
	h := newHarness(t)
	h.write(t, "glassops.yaml", levelConfig)
	useProviders(h)
	if code := Execute(h.app, []string{"doctor", "--dir", h.dir, "--ci", "local"}); code == exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	r := h.result(t, "doctor")
	d := checkDetail(r, "config.salesforce.test_level")
	if checkStatus(r, "config.salesforce.test_level") != run.StatusPass ||
		!strings.Contains(d, "qa: RunLocalTests (default), RunRelevantTests") || !strings.Contains(d, "ephemeral: NoTestRun (default)") {
		t.Fatalf("salesforce.test_level: %q", d)
	}
	if d := checkDetail(r, "config.test.level"); !strings.Contains(d, "qa: RunLocalTests (default), RunAllTestsInOrg") {
		t.Fatalf("test.level: %q", d)
	}
	// Nothing is reported for a config that sets no level.
	h2 := newHarness(t)
	h2.write(t, "glassops.yaml", doctorPolicyConfig)
	useProviders(h2)
	Execute(h2.app, []string{"doctor", "--dir", h2.dir, "--ci", "local"})
	if got := checkStatus(h2.result(t, "doctor"), "config.salesforce.test_level"); got != "" {
		t.Fatalf("a check for no setting: %s", got)
	}
}
