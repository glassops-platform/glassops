package salesforce

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/junit"
	"github.com/glassops-platform/glassops/internal/providers"
)

const (
	runTestPrefix = "sf apex run test"
	getTestPrefix = "sf apex get test"
)

func testerSetup(t *testing.T, replies map[string]fakeReply) (*Provider, *fakeExec, *session) {
	t.Helper()
	f := newFakeExec(replies)
	p := newTestProvider(t, f, nil)
	return p, f, newTestSession(t, providers.Target{Name: "qa", ID: "00D000000000001AAA", Tier: "qa"})
}

func TestRunTestsPass(t *testing.T) {
	p, f, s := testerSetup(t, map[string]fakeReply{runTestPrefix: {Stdout: fixture(t, "apex-test-pass.json")}})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{
		Dir: t.TempDir(), TestLevel: "RunLocalTests", Wait: 90 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Passed || !res.Finished || res.Ran != 1 || res.Failed != 0 || res.OrgCoverage != 100 || res.RunID != "707000000000001" {
		t.Fatalf("result: %+v", res)
	}
	if len(res.Classes) != 1 || res.Classes[0] != (providers.ClassCoverage{Name: "Greeter", Lines: 2, Covered: 2, Percent: 100}) {
		t.Fatalf("classes: %+v", res.Classes)
	}
	cmds := f.commands()
	if len(cmds) != 2 || !strings.HasPrefix(cmds[1], "sf data query --use-tooling-api") {
		t.Fatalf("commands: %v", cmds)
	}
	if _, ok := res.Facts["test.coverage_unavailable"]; !ok {
		t.Fatalf("the unanswered aggregate query was not recorded: %v", res.Facts)
	}
	for _, frag := range []string{"apex run test", "--test-level RunLocalTests", "--code-coverage",
		"--result-format json", "--target-org glassops-target", "--wait 2", "--json"} {
		if !strings.Contains(cmds[0], frag) {
			t.Errorf("command lacks %q: %s", frag, cmds[0])
		}
	}
	if strings.Contains(cmds[0], "--tests") {
		t.Errorf("no tests were named: %s", cmds[0])
	}
}

func TestRunTestsNamesTests(t *testing.T) {
	p, f, s := testerSetup(t, map[string]fakeReply{runTestPrefix: {Stdout: fixture(t, "apex-test-pass.json")}})
	_, err := p.RunTests(context.Background(), s, providers.TestRequest{
		Dir: t.TempDir(), TestLevel: "RunSpecifiedTests", Tests: []string{"GreeterTest", "OtherTest.one"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c := f.commands()[0]; !strings.Contains(c, "--tests GreeterTest,OtherTest.one") || !strings.Contains(c, "--wait 60") {
		t.Fatalf("command: %s", c)
	}
}

func TestRunTestsFailureReadsBodyOnExit100(t *testing.T) {
	p, _, s := testerSetup(t, map[string]fakeReply{runTestPrefix: {Stdout: fixture(t, "apex-test-fail.json"), ExitCode: 100}})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("a failing test is a result, not an error: %v", err)
	}
	if res.Passed || !res.Finished || res.Ran != 2 || res.Failed != 1 || res.OrgCoverage != 100 {
		t.Fatalf("result: %+v", res)
	}
	if len(res.Failures) != 1 || !strings.HasPrefix(res.Failures[0], "FailingTest.fails: System.AssertException") {
		t.Fatalf("failures: %v", res.Failures)
	}
	var back junit.Suites
	if err := xml.Unmarshal(res.JUnit, &back); err != nil {
		t.Fatalf("junit does not parse: %v", err)
	}
	if back.Tests != 2 || back.Failures != 1 {
		t.Fatalf("junit totals: %+v", back)
	}
	if strings.Contains(string(res.JUnit), "user@example.com") {
		t.Fatalf("junit holds a username: %s", res.JUnit)
	}
}

func TestRunTestsUnfinishedThenResumed(t *testing.T) {
	p, f, s := testerSetup(t, map[string]fakeReply{
		runTestPrefix: {Stdout: fixture(t, "apex-test-async.json")},
		getTestPrefix: {Stdout: fixture(t, "apex-get-test-fail.json"), ExitCode: 100},
	})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir(), TestLevel: "RunLocalTests"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Passed || !res.Finished || res.Failed != 1 || res.RunID != "707000000000005" {
		t.Fatalf("result: %+v", res)
	}
	cmds := f.commands()
	if len(cmds) != 3 || !strings.Contains(cmds[1], "apex get test --test-run-id 707000000000005") ||
		!strings.Contains(cmds[1], "--code-coverage") {
		t.Fatalf("commands: %v", cmds)
	}
}

func TestRunTestsStaysUnfinished(t *testing.T) {
	async := fixture(t, "apex-test-async.json")
	p, _, s := testerSetup(t, map[string]fakeReply{runTestPrefix: {Stdout: async}, getTestPrefix: {Stdout: async}})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Finished || res.Passed || res.RunID != "707000000000005" {
		t.Fatalf("result: %+v", res)
	}
}

func TestRunTestsResume(t *testing.T) {
	p, f, s := testerSetup(t, map[string]fakeReply{getTestPrefix: {Stdout: fixture(t, "apex-get-test-fail.json"), ExitCode: 100}})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir(), ResumeID: "707000000000005"})
	if err != nil || res.Failed != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	if cmds := f.commands(); len(cmds) != 2 || strings.Contains(cmds[0], "apex run test") {
		t.Fatalf("commands: %v", cmds)
	}
}

func TestRunTestsRefusesNoTestRun(t *testing.T) {
	p, f, s := testerSetup(t, nil)
	if _, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir(), TestLevel: "NoTestRun"}); err == nil {
		t.Fatal("NoTestRun ran")
	}
	if len(f.commands()) != 0 {
		t.Fatalf("sf was called: %v", f.commands())
	}
}

func TestRunTestsToolErrors(t *testing.T) {
	p, _, s := testerSetup(t, map[string]fakeReply{runTestPrefix: {
		Stdout: []byte(`{"status":1,"name":"NamedOrgNotFound","message":"no org"}`), ExitCode: 1}})
	if _, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir()}); err == nil {
		t.Fatal("an sf error came back as a result")
	}
}

func TestApexBodyNeitherSummaryNorRunID(t *testing.T) {
	if _, err := (apexBody{}).toResult(""); err == nil {
		t.Fatal("empty body accepted")
	}
}

// The body is synthetic, in the shape plugin-apex 4.4.7 prints when a class has a @TestSetup
// method: the method is in setup, not in tests, and summary.testsRan counts it.
func TestApexBodyCountsSetupMethods(t *testing.T) {
	body := `{"summary":{"outcome":"Passed","testsRan":3,"failing":0,"testRunId":"707000000000001AAA"},
		"tests":[{"MethodName":"greetsByName","Outcome":"Pass","ApexClass":{"Name":"GreeterTest"}},{"MethodName":"greetsNobody","Outcome":"Pass","ApexClass":{"Name":"GreeterTest"}}],
		"setup":[{"MethodName":"makeData","ApexClass":{"Name":"GreeterTest"},"TestSetupTime":12}]}`
	var b apexBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		t.Fatal(err)
	}
	res, err := b.toResult("")
	if err != nil {
		t.Fatal(err)
	}
	if res.Ran != 3 || res.SetupRan != 1 || res.Failed != 0 || !res.Passed {
		t.Fatalf("res %+v", res)
	}
	var s junit.Suites
	if err := xml.Unmarshal(res.JUnit, &s); err != nil || s.Tests != 2 {
		t.Fatalf("junit lists the setup method as a test: %v %+v", err, s)
	}

	b.Setup = nil
	if res, _ := b.toResult(""); res.SetupRan != 0 {
		t.Fatalf("no setup array, SetupRan = %d", res.SetupRan)
	}
}

func TestParsePercent(t *testing.T) {
	cases := map[string]struct {
		n  int
		ok bool
	}{"100%": {100, true}, " 87% ": {87, true}, "74.9%": {74, true}, "": {0, false}, "n/a": {0, false}, "120%": {0, false}}
	for in, want := range cases {
		n, ok := parsePercent(in)
		if n != want.n || ok != want.ok {
			t.Errorf("%q: %d %v", in, n, ok)
		}
	}
}

// The reply below is synthetic, built like the error sf returns for an org with no Apex.
func TestRunTestsNoTestsFound(t *testing.T) {
	p, _, s := testerSetup(t, map[string]fakeReply{runTestPrefix: {
		Stdout: []byte(`{"status":1,"name":"Error","message":"INVALID_INPUT: No tests found for category: Apex"}`), ExitCode: 1}})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir(), TestLevel: "RunLocalTests"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Finished || res.Ran != 0 || res.OrgCoverage != -1 || res.Facts["test.none_found"] != true {
		t.Fatalf("result: %+v", res)
	}
}

// The real uncovered-class capture (scratch org, 2026-10-31): sf lists only the class a test
// touched, and the org-wide figure drops. The CLI counts the missing changed classes at 0%.
func TestRunTestsUncoveredClassIsNotListed(t *testing.T) {
	p, _, s := testerSetup(t, map[string]fakeReply{runTestPrefix: {Stdout: fixture(t, "apex-test-uncovered-class.json"), ExitCode: 100}})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir(), TestLevel: "RunLocalTests"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OrgCoverage != 66 || len(res.Classes) != 1 || res.Classes[0].Name != "Greeter" {
		t.Fatalf("org %d, classes %+v", res.OrgCoverage, res.Classes)
	}
}

const aggregateQueryPrefix = "sf data query --use-tooling-api"

// A class no test touches is absent from the sf apex run test list and present in
// ApexCodeCoverageAggregate with no covered lines. [confirmed: apex-test-with-orphan.json and
// tooling-coverage-aggregate.json, sf 2.156.8]
func TestRunTestsFindsUntouchedClassInAggregate(t *testing.T) {
	p, f, s := testerSetup(t, map[string]fakeReply{
		runTestPrefix:        {Stdout: fixture(t, "apex-test-with-orphan.json")},
		aggregateQueryPrefix: {Stdout: fixture(t, "tooling-coverage-aggregate.json")},
	})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir(), TestLevel: "RunLocalTests"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Classes {
		if c.Name == "Orphan" {
			t.Fatalf("the test output was expected to leave Orphan out: %+v", res.Classes)
		}
	}
	got, _ := res.Facts["test.coverage_untouched"].([]string)
	if len(got) != 1 || got[0] != "Orphan" {
		t.Fatalf("test.coverage_untouched = %v", res.Facts["test.coverage_untouched"])
	}
	if _, bad := res.Facts["test.coverage_unavailable"]; bad {
		t.Fatalf("facts: %v", res.Facts)
	}
	// 2 of 4 lines, the same org sf reports as "50%".
	if res.OrgCoverage != 50 || res.Facts["test.org_coverage_precise"] != 50.0 {
		t.Fatalf("org %d, precise %v", res.OrgCoverage, res.Facts["test.org_coverage_precise"])
	}
	if cmds := f.commands(); !strings.Contains(cmds[1], "FROM ApexCodeCoverageAggregate") {
		t.Fatalf("commands: %v", cmds)
	}
}

// The rows are synthetic. The figure is rounded down, and an org with no lines has none.
func TestOrgCoveragePreciseIsRoundedDown(t *testing.T) {
	row := func(c, u int) string {
		return fmt.Sprintf(`{"ApexClassOrTrigger":{"Name":"C%d"},"NumLinesCovered":%d,"NumLinesUncovered":%d}`, c, c, u)
	}
	cases := []struct {
		name, rows string
		want       any
	}{
		{"one decimal", row(991, 9), 99.1},
		{"never up to 100", row(9999, 1), 99.9},
		{"sums the rows", row(1, 0) + "," + row(0, 2), 33.3},
		{"no lines", row(0, 0), nil},
		{"no rows", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _, s := testerSetup(t, map[string]fakeReply{
				runTestPrefix:        {Stdout: fixture(t, "apex-test-with-orphan.json")},
				aggregateQueryPrefix: {Stdout: []byte(`{"status":0,"result":{"records":[` + tc.rows + `],"done":true}}`)},
			})
			res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Facts["test.org_coverage_precise"]; got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRunTestsAggregateFailureIsRecordedNotHidden(t *testing.T) {
	p, _, s := testerSetup(t, map[string]fakeReply{
		runTestPrefix:        {Stdout: fixture(t, "apex-test-with-orphan.json")},
		aggregateQueryPrefix: {Stdout: []byte(`{"status":1,"name":"Boom","message":"boom"}`), ExitCode: 1},
	})
	res, err := p.RunTests(context.Background(), s, providers.TestRequest{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Facts["test.coverage_unavailable"]; !ok {
		t.Fatalf("facts: %v", res.Facts)
	}
	if _, ok := res.Facts["test.coverage_untouched"]; ok {
		t.Fatalf("a failed query produced a list: %v", res.Facts)
	}
	if _, ok := res.Facts["test.org_coverage_precise"]; ok {
		t.Fatalf("a failed query produced a coverage figure: %v", res.Facts)
	}
}
