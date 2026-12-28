package salesforce

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/providers"
)

const (
	agentBot = `<?xml version="1.0" encoding="UTF-8"?>
<Bot xmlns="http://soap.sforce.com/2006/04/metadata">
    <agentDSLEnabled>false</agentDSLEnabled>
    <botMlDomain>
        <label>Shop Agent</label>
        <name>Shop_Agent</name>
    </botMlDomain>
    <botSource>None</botSource>
    <contextVariables>
        <developerName>VoiceCallId</developerName>
    </contextVariables>
    <label>Shop Agent</label>
</Bot>
`
	agentVersion = `<?xml version="1.0" encoding="UTF-8"?>
<BotVersion xmlns="http://soap.sforce.com/2006/04/metadata">
    <fullName>v1</fullName>
    <botDialogs>
        <developerName>Welcome</developerName>
    </botDialogs>
    <conversationDefinitionPlanners>
        <genAiPlannerName>Shop_Agent_v1</genAiPlannerName>
    </conversationDefinitionPlanners>
</BotVersion>
`
	agentPlanner = `<?xml version="1.0" encoding="UTF-8"?>
<GenAiPlannerBundle xmlns="http://soap.sforce.com/2006/04/metadata">
    <genAiPlugins>
        <genAiPluginName>Shop_Hours</genAiPluginName>
    </genAiPlugins>
    <genAiPlugins>
        <genAiPluginName>SvcCopilotTmpl__GeneralFAQ</genAiPluginName>
    </genAiPlugins>
    <masterLabel>Shop Agent</masterLabel>
</GenAiPlannerBundle>
`
	agentTopic = `<?xml version="1.0" encoding="UTF-8"?>
<GenAiPlugin xmlns="http://soap.sforce.com/2006/04/metadata">
    <developerName>Shop_Hours</developerName>
    <genAiFunctions>
        <functionName>Get_Shop_Hours</functionName>
    </genAiFunctions>
    <genAiPluginInstructions>
        <developerName>instruction_0</developerName>
    </genAiPluginInstructions>
    <localDeveloperName>Shop_Hours</localDeveloperName>
    <masterLabel>Shop Hours</masterLabel>
</GenAiPlugin>
`
	agentFunction = `<?xml version="1.0" encoding="UTF-8"?>
<GenAiFunction xmlns="http://soap.sforce.com/2006/04/metadata">
    <invocationTarget>HoursAction</invocationTarget>
    <invocationTargetType>apex</invocationTargetType>
    <masterLabel>Get Shop Hours</masterLabel>
</GenAiFunction>
`
	agentTestDef = `<?xml version="1.0" encoding="UTF-8"?>
<AiEvaluationDefinition xmlns="http://soap.sforce.com/2006/04/metadata">
    <name>Shop Hours Test</name>
    <subjectName>Shop_Agent</subjectName>
    <subjectType>AGENT</subjectType>
    <testCase>
        <expectation>
            <expectedValue>Shop_Hours</expectedValue>
            <name>topic_sequence_match</name>
        </expectation>
        <expectation>
            <expectedValue>[&apos;Get_Shop_Hours&apos;]</expectedValue>
            <name>action_sequence_match</name>
        </expectation>
        <expectation>
            <expectedValue>Shop_Hours gives the hours.</expectedValue>
            <name>bot_response_rating</name>
        </expectation>
        <number>1</number>
    </testCase>
</AiEvaluationDefinition>
`
	agentPlanPackage = `<?xml version="1.0" encoding="UTF-8"?>
<Package xmlns="http://soap.sforce.com/2006/04/metadata">
    <types><members>Get_Shop_Hours</members><name>GenAiFunction</name></types>
    <types><members>Other_Topic</members><name>GenAiPlugin</name></types>
    <types><members>HoursAction</members><name>ApexClass</name></types>
    <version>65.0</version>
</Package>
`
	agentPlanDestructive = `<?xml version="1.0" encoding="UTF-8"?>
<Package xmlns="http://soap.sforce.com/2006/04/metadata">
    <types><members>Old_Topic</members><name>GenAiPlugin</name></types>
    <types><members>OldClass</members><name>ApexClass</name></types>
    <version>65.0</version>
</Package>
`
)

func writeTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := writeFile(path, []byte(data)); err != nil {
		t.Fatal(err)
	}
}

// agentProject is a project with one classic agent and a plan that changes its action.
func agentProject(t *testing.T) (string, providers.ChangeSet) {
	t.Helper()
	dir := planProject(t)
	m := filepath.Join(dir, "force-app", "main", "default")
	writeTestFile(t, filepath.Join(m, "bots", "Shop_Agent", "Shop_Agent.bot-meta.xml"), agentBot)
	writeTestFile(t, filepath.Join(m, "bots", "Shop_Agent", "v1.botVersion-meta.xml"), agentVersion)
	writeTestFile(t, filepath.Join(m, "genAiPlannerBundles", "Shop_Agent_v1", "Shop_Agent_v1.genAiPlannerBundle"), agentPlanner)
	writeTestFile(t, filepath.Join(m, "genAiPlugins", "Shop_Hours.genAiPlugin-meta.xml"), agentTopic)
	writeTestFile(t, filepath.Join(m, "genAiFunctions", "Get_Shop_Hours", "Get_Shop_Hours.genAiFunction-meta.xml"), agentFunction)
	writeTestFile(t, filepath.Join(m, "genAiFunctions", "Get_Shop_Hours", "input", "schema.json"), `{"type":"object"}`)
	writeTestFile(t, filepath.Join(m, "aiEvaluationDefinitions", "Shop_Hours_Test.aiEvaluationDefinition-meta.xml"), agentTestDef)
	plan := filepath.Join(dir, ".glassops", "plan")
	writeTestFile(t, filepath.Join(plan, "package", "package.xml"), agentPlanPackage)
	writeTestFile(t, filepath.Join(plan, "destructiveChanges", "destructiveChanges.xml"), agentPlanDestructive)
	sum, err := planDigest(dir, plan)
	if err != nil {
		t.Fatal(err)
	}
	return dir, providers.ChangeSet{
		Schema: providers.PlanSchema, Provider: "salesforce",
		Dir: ".glassops/plan", Manifest: ".glassops/plan/package/package.xml",
		Destructive: []string{".glassops/plan/destructiveChanges/destructiveChanges.xml"},
		SHA256:      sum, Facts: map[string]any{},
	}
}

func TestAgentChangesFindsTheAgentAndUnclaimedMembers(t *testing.T) {
	dir, cs := agentProject(t)
	rep, err := New().AgentChanges(dir, cs, []string{"Shop_Agent"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Changed, []string{"Shop_Agent"}) {
		t.Errorf("changed = %v", rep.Changed)
	}
	if !reflect.DeepEqual(rep.Unclaimed, []string{"GenAiPlugin:Other_Topic"}) {
		t.Errorf("unclaimed = %v", rep.Unclaimed)
	}
	if !reflect.DeepEqual(rep.Deleted, []string{"GenAiPlugin:Old_Topic"}) {
		t.Errorf("deleted = %v", rep.Deleted)
	}
}

func TestAgentChangesRefusesTwoVersionFiles(t *testing.T) {
	dir, cs := agentProject(t)
	writeTestFile(t, filepath.Join(dir, "force-app", "main", "default", "bots", "Shop_Agent", "v2.botVersion-meta.xml"), agentVersion)
	_, err := New().AgentChanges(dir, cs, []string{"Shop_Agent"})
	if err == nil || !strings.Contains(err.Error(), "2 BotVersion files") {
		t.Fatalf("err = %v", err)
	}
}

func TestAgentChangesRefusesAgentScript(t *testing.T) {
	dir, cs := agentProject(t)
	writeTestFile(t, filepath.Join(dir, "force-app", "main", "default", "aiAuthoringBundles", "Shop_Agent", "Shop_Agent.bundle-meta.xml"), "<x/>")
	_, err := New().AgentChanges(dir, cs, []string{"Shop_Agent"})
	if err == nil || !strings.Contains(err.Error(), "Agent Script") {
		t.Fatalf("err = %v", err)
	}
}

func TestPlanAgentsWritesTheNextVersion(t *testing.T) {
	dir, cs := agentProject(t)
	rel := providers.AgentRelease{Bot: "Shop_Agent", Target: "prod", FromVersion: 3, ToVersion: 4, Release: "switch", UserSHA256: providers.AgentUserDigest("agent@example.com")}
	if err := New().PlanAgents(dir, &cs, []providers.AgentRelease{rel}); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, ".glassops", "plan", "agents", "Shop_Agent")
	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	bot := read("bots/Shop_Agent/Shop_Agent.bot-meta.xml")
	if !strings.Contains(bot, "<botUser>"+agentUserPlaceholder+"</botUser>\n    <contextVariables>") {
		t.Errorf("bot file has no placeholder before contextVariables:\n%s", bot)
	}
	ver := read("bots/Shop_Agent/v4.botVersion-meta.xml")
	for _, want := range []string{"<fullName>v4</fullName>", "<genAiPlannerName>Shop_Agent_v4</genAiPlannerName>", "<developerName>Welcome</developerName>"} {
		if !strings.Contains(ver, want) {
			t.Errorf("version file lacks %s", want)
		}
	}
	planner := read("genAiPlannerBundles/Shop_Agent_v4/Shop_Agent_v4.genAiPlannerBundle")
	if !strings.Contains(planner, "<genAiPluginName>Shop_Hours_v4</genAiPluginName>") || !strings.Contains(planner, "<genAiPluginName>SvcCopilotTmpl__GeneralFAQ</genAiPluginName>") {
		t.Errorf("planner:\n%s", planner)
	}
	topic := read("genAiPlugins/Shop_Hours_v4.genAiPlugin-meta.xml")
	for _, want := range []string{"<developerName>Shop_Hours_v4</developerName>", "<localDeveloperName>Shop_Hours_v4</localDeveloperName>", "<functionName>Get_Shop_Hours_v4</functionName>", "<developerName>instruction_0</developerName>"} {
		if !strings.Contains(topic, want) {
			t.Errorf("topic lacks %s", want)
		}
	}
	read("genAiFunctions/Get_Shop_Hours_v4/Get_Shop_Hours_v4.genAiFunction-meta.xml")
	read("genAiFunctions/Get_Shop_Hours_v4/input/schema.json")
	test := read("aiEvaluationDefinitions/Shop_Hours_Test.aiEvaluationDefinition-meta.xml")
	for _, want := range []string{"<expectedValue>Shop_Hours_v4</expectedValue>", "[&apos;Get_Shop_Hours_v4&apos;]", "<expectedValue>Shop_Hours gives the hours.</expectedValue>", "</subjectType>\n    <subjectVersion>v4</subjectVersion>"} {
		if !strings.Contains(test, want) {
			t.Errorf("test lacks %s:\n%s", want, test)
		}
	}

	pkg, err := readManifest(filepath.Join(dir, ".glassops", "plan", "package", "package.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := pkg.members("GenAiFunction"); len(got) != 0 {
		t.Errorf("main manifest still holds the agent's function: %v", got)
	}
	if got := pkg.members("GenAiPlugin"); !reflect.DeepEqual(got, []string{"Other_Topic"}) {
		t.Errorf("main manifest GenAiPlugin = %v", got)
	}
	if pkg.Version != "65.0" {
		t.Errorf("main manifest version = %q", pkg.Version)
	}
	dest, err := readManifest(filepath.Join(dir, ".glassops", "plan", "destructiveChanges", "destructiveChanges.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dest.members("GenAiPlugin")) != 0 || !reflect.DeepEqual(dest.members("ApexClass"), []string{"OldClass"}) {
		t.Errorf("destructive = %+v", dest)
	}
	copies, err := readManifest(filepath.Join(dir, ".glassops", "plan", "agents", "package.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(copies.members("GenAiFunction"), []string{"Get_Shop_Hours_v4"}) || !reflect.DeepEqual(copies.members("Bot"), []string{"Shop_Agent"}) {
		t.Errorf("agents manifest = %+v", copies)
	}

	if len(cs.Agents) != 1 || cs.Agents[0].Dir != ".glassops/plan/agents/Shop_Agent" || !reflect.DeepEqual(cs.Agents[0].Tests, []string{"Shop_Hours_Test"}) {
		t.Errorf("cs.Agents = %+v", cs.Agents)
	}
	if sum, _ := planDigest(dir, filepath.Join(dir, ".glassops", "plan")); sum != cs.SHA256 {
		t.Errorf("plan digest not recomputed")
	}
	var list []providers.AgentRelease
	data, _ := os.ReadFile(filepath.Join(dir, ".glassops", "plan", "agents", "agents.json"))
	if err := json.Unmarshal(data, &list); err != nil || !reflect.DeepEqual(list, cs.Agents) {
		t.Errorf("agents.json = %s, err %v", data, err)
	}
	if cs.Facts["salesforce.agents.next_version"].(map[string]int)["Shop_Agent"] != 4 {
		t.Errorf("facts = %v", cs.Facts)
	}
}

func TestPlanAgentsRemovesAnEmptyDestructiveManifest(t *testing.T) {
	dir, cs := agentProject(t)
	path := filepath.Join(dir, ".glassops", "plan", "destructiveChanges", "destructiveChanges.xml")
	writeTestFile(t, path, `<Package><types><members>Old_Topic</members><name>GenAiPlugin</name></types></Package>`)
	rel := providers.AgentRelease{Bot: "Shop_Agent", Target: "prod", ToVersion: 1, Release: "switch", UserSHA256: "x"}
	if err := New().PlanAgents(dir, &cs, []providers.AgentRelease{rel}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("empty destructive manifest kept: %v", err)
	}
	if len(cs.Destructive) != 0 {
		t.Errorf("cs.Destructive = %v", cs.Destructive)
	}
}

func TestVersionedName(t *testing.T) {
	for in, want := range map[string]string{"Shop_Hours": "Shop_Hours_v7", "Shop_Hours_v1": "Shop_Hours_v7", "Shop_Hours_V12": "Shop_Hours_v7", "v1_Thing": "v1_Thing_v7"} {
		if got, err := versionedName(in, 7); err != nil || got != want {
			t.Errorf("versionedName(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	if _, err := versionedName(strings.Repeat("a", 78), 10); err == nil {
		t.Error("an 82 character name was allowed")
	}
}

func TestSetBotUserReplacesAnExistingUser(t *testing.T) {
	got, err := setBotUser([]byte("<Bot><botUser>old@example.com</botUser><label>x</label></Bot>"), "a&b@example.com")
	if err != nil || string(got) != "<Bot><botUser>a&amp;b@example.com</botUser><label>x</label></Bot>" {
		t.Errorf("got %s, %v", got, err)
	}
	filled, err := fillBotUser([]byte("<botUser>"+agentUserPlaceholder+"</botUser>"), "real@example.com")
	if err != nil || string(filled) != "<botUser>real@example.com</botUser>" {
		t.Errorf("fill: %s, %v", filled, err)
	}
	if _, err := fillBotUser([]byte("<botUser>x</botUser>"), "real@example.com"); err == nil {
		t.Error("fill without a placeholder passed")
	}
}

func TestReadAgentResults(t *testing.T) {
	done, o := readAgentResults("T", json.RawMessage(`{"status":"IN_PROGRESS","testCases":[]}`))
	if done {
		t.Error("an unfinished run read as done")
	}
	done, o = readAgentResults("T", json.RawMessage(`{"status":"COMPLETED","testCases":[
		{"status":"COMPLETED","testNumber":1,"testResults":[{"name":"topic_assertion","result":"PASS"}]},
		{"status":"COMPLETED","testNumber":2,"testResults":[{"name":"actions_assertion","result":"FAILURE","expectedValue":"[&#39;A_v2&#39;]","actualValue":"[]"}]}]}`))
	if !done || o.cases != 2 || o.failed != 1 || len(o.problems) != 1 || !strings.Contains(o.problems[0], `expected "['A_v2']"`) {
		t.Errorf("done %v, outcome %+v", done, o)
	}
	done, o = readAgentResults("T", json.RawMessage(`{"status":"ERROR","testCases":[]}`))
	if !done || len(o.problems) != 1 {
		t.Errorf("an ended run: %v %+v", done, o)
	}
}

// orgScript answers the sf calls of ReleaseAgent from state that the activation calls change.
type orgScript struct {
	active       int
	versions     []int
	testResult   string
	activateFail map[int]bool
	calls        []string
	lateSwitch   bool
	switched     bool
	reads        int

	failReadsAfterSwitch bool
	testDeployFail       bool
	testsDeployed        bool
	convertEmpty         bool
	ownIgnore            bool
}

func (o *orgScript) exec(_ context.Context, c Cmd) (Output, error) {
	key := strings.Join(c.Args, " ")
	o.calls = append(o.calls, key)
	ok := func(result string) (Output, error) {
		return Output{Stdout: []byte(`{"status":0,"result":` + result + `}`)}, nil
	}
	rest := func(code int, body string) (Output, error) {
		status := 0
		if code >= 400 {
			status = 1
		}
		return Output{Stdout: []byte(`{"status":` + itoa(status) + `,"result":{"statusCode":` + itoa(code) + `,"body":` + body + `}}`)}, nil
	}
	switch {
	case strings.HasPrefix(key, "org display"):
		return ok(`{"apiVersion":"66.0","id":"00D000000000001AAA"}`)
	case strings.HasPrefix(key, "project convert source"):
		members := `<types><members>Shop_Hours_Test</members><name>AiEvaluationDefinition</name></types>`
		if o.convertEmpty {
			members = ""
		}
		_, err := os.Stat(filepath.Join(filepath.Dir(argValue(c.Args, "--source-dir")), ".forceignore"))
		o.ownIgnore = err == nil
		md := argValue(c.Args, "--output-dir")
		if err := writeFile(filepath.Join(md, "package.xml"), []byte(`<Package>`+members+`<version>66.0</version></Package>`)); err != nil {
			return Output{}, err
		}
		return ok(`{}`)
	case strings.HasPrefix(key, "project deploy start"):
		if !strings.Contains(key, "--test-level NoTestRun") {
			return Output{Stdout: []byte(`{"status":1,"message":"tests deployed with Apex tests"}`), ExitCode: 1}, nil
		}
		if o.testDeployFail {
			return Output{Stdout: []byte(`{"status":1,"result":{"id":"0Af000000000007AAA","status":"Failed","done":true,"checkOnly":false,"details":{"componentFailures":[{"componentType":"AiEvaluationDefinition","fullName":"Shop_Hours_Test","problem":"BotVersion not found"}]}}}`), ExitCode: 1}, nil
		}
		o.testsDeployed = true
		return ok(`{"id":"0Af000000000007AAA","status":"Succeeded","done":true,"checkOnly":false,"numberComponentsDeployed":1}`)
	case strings.HasPrefix(key, "data query"):
		if o.switched && o.failReadsAfterSwitch {
			return Output{Stdout: []byte(`{"status":1,"name":"ReadFailed","message":"no read"}`), ExitCode: 1}, nil
		}
		if o.switched && o.lateSwitch {
			o.reads++
			if o.reads > 2 {
				o.active = 2
			}
		}
		var recs []string
		for _, v := range o.versions {
			st := "Inactive"
			if v == o.active {
				st = "Active"
			}
			recs = append(recs, `{"Id":"0X9000000000000AA`+itoa(v)+`","VersionNumber":`+itoa(v)+`,"Status":"`+st+`"}`)
		}
		return ok(`{"done":true,"totalSize":1,"records":[{"Id":"0Xx000000000001AAA","DeveloperName":"Shop_Agent","BotVersions":{"done":true,"records":[` + strings.Join(recs, ",") + `]}}]}`)
	case strings.Contains(key, "/einstein/ai-evaluations/runs --method POST"):
		if !o.testsDeployed {
			return rest(404, `[{"errorCode":"NOT_FOUND","message":"no such test"}]`)
		}
		return rest(200, `{"runId":"4KB000000000001AAA","status":"NEW"}`)
	case strings.Contains(key, "/results --method GET"):
		return rest(200, o.testResult)
	case strings.Contains(key, "/einstein/ai-evaluations/runs/"):
		return rest(200, `{"status":"COMPLETED"}`)
	case strings.Contains(key, "/activation --method POST"):
		for _, v := range o.versions {
			if strings.Contains(key, "0X9000000000000AA"+itoa(v)+"/") {
				if v == 2 {
					o.switched = true
				}
				if o.lateSwitch {
					o.active = 0
					return rest(200, `{}`)
				}
				if o.activateFail[v] {
					o.active = 0
					return rest(500, `[{"errorCode":"UNKNOWN","message":"boom"}]`)
				}
				o.active = v
			}
		}
		return rest(200, `{}`)
	}
	return Output{Stdout: []byte(`{"status":1,"message":"unexpected ` + key + `"}`), ExitCode: 1}, nil
}

func itoa(n int) string { return strconv.Itoa(n) }

const passingResults = `{"status":"COMPLETED","testCases":[{"status":"COMPLETED","testNumber":1,"testResults":[{"name":"topic_assertion","result":"PASS"}]}]}`

func releaseWith(t *testing.T, o *orgScript) (providers.AgentReleaseResult, error) {
	t.Helper()
	old := agentPace
	agentPace = agentPolicy{Poll: time.Millisecond, TestTimeout: time.Second, Readbacks: 2, Sleep: func(context.Context, time.Duration) error { return nil }, Now: time.Now}
	t.Cleanup(func() { agentPace = old })
	p := NewWithOptions(Options{Exec: o.exec, TempDir: t.TempDir()})
	sess := newTestSession(t, providers.Target{Name: "prod"})
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".glassops", "plan", "agents", "Shop_Agent", "aiEvaluationDefinitions", "Shop_Hours_Test.aiEvaluationDefinition-meta.xml"), agentTestDef)
	rel := providers.AgentRelease{Bot: "Shop_Agent", Target: "prod", FromVersion: 1, ToVersion: 2, Release: "switch", Dir: ".glassops/plan/agents/Shop_Agent", Tests: []string{"Shop_Hours_Test"}}
	return p.ReleaseAgent(context.Background(), sess, dir, rel)
}

func TestReleaseAgentSwitchesAfterTheTestsPass(t *testing.T) {
	o := &orgScript{active: 1, versions: []int{1, 2}, testResult: passingResults}
	res, err := releaseWith(t, o)
	if err != nil || !res.Switched || res.TestsRun != 1 || res.TestsFailed != 0 || len(res.Problems) != 0 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if !o.ownIgnore {
		t.Error("the agent tests folder had no .forceignore of its own")
	}
	if o.active != 2 {
		t.Errorf("active = %d", o.active)
	}
}

func TestReleaseAgentDoesNotSwitchWhenATestFails(t *testing.T) {
	o := &orgScript{active: 1, versions: []int{1, 2}, testResult: `{"status":"COMPLETED","testCases":[{"status":"COMPLETED","testNumber":1,"testResults":[{"name":"topic_assertion","result":"FAILURE"}]}]}`}
	res, err := releaseWith(t, o)
	if err != nil || res.Switched || res.LeftInactive || res.TestsFailed != 1 {
		t.Fatalf("res %+v, err %v", res, err)
	}
	if o.active != 1 {
		t.Errorf("active = %d", o.active)
	}
	for _, c := range o.calls {
		if strings.Contains(c, "activation") {
			t.Errorf("activation called after a failed test: %s", c)
		}
	}
}

func TestReleaseAgentDoesNotSwitchWhenItsTestsDoNotDeploy(t *testing.T) {
	o := &orgScript{active: 1, versions: []int{1, 2}, testResult: passingResults, testDeployFail: true}
	res, err := releaseWith(t, o)
	if err != nil || res.Switched || res.LeftInactive || len(res.Problems) != 1 || !strings.Contains(res.Problems[0], "BotVersion not found") || !strings.Contains(res.Problems[0], "version 1 still serves") {
		t.Fatalf("res %+v, err %v", res, err)
	}
	for _, c := range o.calls {
		if strings.Contains(c, "activation") || strings.Contains(c, "ai-evaluations") {
			t.Errorf("called after the tests did not deploy: %s", c)
		}
	}
}

// sf can exit 0 and convert nothing. The tests then never reach the target, so the new version
// must not start serving.
func TestReleaseAgentDoesNotSwitchWhenItsTestsConvertToNothing(t *testing.T) {
	o := &orgScript{active: 1, versions: []int{1, 2}, testResult: passingResults, convertEmpty: true}
	res, err := releaseWith(t, o)
	if err == nil && (len(res.Problems) != 1 || !strings.Contains(res.Problems[0], "returned no components")) {
		t.Fatalf("res %+v", res)
	}
	if err != nil && !strings.Contains(err.Error(), "returned no components") {
		t.Fatalf("err %v", err)
	}
	if res.Switched || o.testsDeployed || o.active != 1 {
		t.Fatalf("res %+v, tests deployed %v, active %d", res, o.testsDeployed, o.active)
	}
}

func TestReleaseAgentRefusesWhenAnotherVersionServes(t *testing.T) {
	o := &orgScript{active: 0, versions: []int{1, 2}, testResult: passingResults}
	res, err := releaseWith(t, o)
	if err != nil || res.Switched || len(res.Problems) != 1 || !strings.Contains(res.Problems[0], "Plan again") {
		t.Fatalf("res %+v, err %v", res, err)
	}
}

func TestReleaseAgentPutsTheOldVersionBack(t *testing.T) {
	o := &orgScript{active: 1, versions: []int{1, 2}, testResult: passingResults, activateFail: map[int]bool{2: true}}
	res, err := releaseWith(t, o)
	if err != nil || res.Switched || res.LeftInactive || o.active != 1 {
		t.Fatalf("res %+v, err %v, active %d", res, err, o.active)
	}
}

func TestReleaseAgentCountsALateSwitch(t *testing.T) {
	o := &orgScript{active: 1, versions: []int{1, 2}, testResult: passingResults, lateSwitch: true}
	res, err := releaseWith(t, o)
	if err != nil || !res.Switched || res.LeftInactive || len(res.Problems) != 0 || o.active != 2 {
		t.Fatalf("res %+v, err %v, active %d", res, err, o.active)
	}
}

func TestReleaseAgentDoesNotRollBackBlind(t *testing.T) {
	o := &orgScript{active: 1, versions: []int{1, 2}, testResult: passingResults, failReadsAfterSwitch: true}
	res, err := releaseWith(t, o)
	if err != nil || res.Switched || !res.LeftInactive {
		t.Fatalf("res %+v, err %v", res, err)
	}
	activations := 0
	for _, c := range o.calls {
		if strings.Contains(c, "activation") {
			activations++
		}
	}
	if activations != 1 {
		t.Errorf("%d activation calls, want only the switch", activations)
	}
}

func TestReleaseAgentReportsNoActiveVersion(t *testing.T) {
	o := &orgScript{active: 1, versions: []int{1, 2}, testResult: passingResults, activateFail: map[int]bool{1: true, 2: true}}
	res, err := releaseWith(t, o)
	if err != nil || res.Switched || !res.LeftInactive {
		t.Fatalf("res %+v, err %v", res, err)
	}
}

func TestAgentMetadataDirMergesTheCopies(t *testing.T) {
	dir, cs := agentProject(t)
	rel := providers.AgentRelease{Bot: "Shop_Agent", Target: "prod", FromVersion: 1, ToVersion: 2, Release: "switch", UserSHA256: providers.AgentUserDigest("agent@example.com")}
	if err := New().PlanAgents(dir, &cs, []providers.AgentRelease{rel}); err != nil {
		t.Fatal(err)
	}
	var botSeen string
	testsInAgentCopy := false
	agentMembers := `<types><members>Shop_Agent</members><name>Bot</name></types>`
	exec := func(_ context.Context, c Cmd) (Output, error) {
		out := argValue(c.Args, "--output-dir")
		if src := argValue(c.Args, "--source-dir"); src != "" {
			if _, err := os.Stat(filepath.Join(src, "aiEvaluationDefinitions")); err == nil {
				testsInAgentCopy = true
			}
			data, _ := os.ReadFile(filepath.Join(src, "bots", "Shop_Agent", "Shop_Agent.bot-meta.xml"))
			botSeen = string(data)
			if _, err := os.Stat(filepath.Join(src, "..", "..", ".forceignore")); err != nil {
				t.Errorf("the agent copy has no .forceignore of its own above it: %v", err)
			}
			if agentMembers != "" {
				writeTestFile(t, filepath.Join(out, "bots", "Shop_Agent.bot"), "bot")
			}
			writeTestFile(t, filepath.Join(out, "package.xml"), `<Package>`+agentMembers+`<version>66.0</version></Package>`)
		} else {
			writeTestFile(t, filepath.Join(out, "classes", "HoursAction.cls"), "class")
			writeTestFile(t, filepath.Join(out, "package.xml"), `<Package><types><members>HoursAction</members><name>ApexClass</name></types><version>65.0</version></Package>`)
		}
		return Output{Stdout: []byte(`{"status":0,"result":{}}`)}, nil
	}
	p := NewWithOptions(Options{Exec: exec, TempDir: t.TempDir()})
	sess := newTestSession(t, providers.Target{Name: "prod"})
	md, root, err := p.agentMetadataDir(context.Background(), sess, dir, cs, map[string]string{"Shop_Agent": "agent@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	if !strings.Contains(botSeen, "<botUser>agent@example.com</botUser>") {
		t.Errorf("converted bot:\n%s", botSeen)
	}
	if testsInAgentCopy {
		t.Error("the agent tests went into the merged folder, which names a version the target does not have yet")
	}
	pkg, err := readManifest(filepath.Join(md, "package.xml"))
	if err != nil || pkg.Version != "65.0" || len(pkg.members("Bot")) != 1 || len(pkg.members("ApexClass")) != 1 {
		t.Errorf("merged = %+v, %v", pkg, err)
	}
	for _, f := range []string{"classes/HoursAction.cls", "bots/Shop_Agent.bot", "destructiveChangesPost.xml"} {
		if _, err := os.Stat(filepath.Join(md, filepath.FromSlash(f))); err != nil {
			t.Errorf("missing %s", f)
		}
	}

	// sf exits 0 with an empty package.xml when it ignores the copy. The main change set still
	// has members here, so without its own check the agent would drop out in silence.
	agentMembers = ""
	if _, _, err := p.agentMetadataDir(context.Background(), sess, dir, cs, map[string]string{"Shop_Agent": "agent@example.com"}); err == nil || !strings.Contains(err.Error(), "agent Shop_Agent: the convert to metadata format returned no components") {
		t.Errorf("an agent that converted to nothing passed: %v", err)
	}

	if _, _, err := p.agentMetadataDir(context.Background(), sess, dir, cs, map[string]string{"Shop_Agent": "other@example.com"}); err == nil || !strings.Contains(err.Error(), "Plan again") {
		t.Errorf("a different user passed: %v", err)
	}
}

func TestPlanAgentsWithNoReleaseOnlyKeepsAgentDeletions(t *testing.T) {
	dir, cs := agentProject(t)
	if err := New().PlanAgents(dir, &cs, nil); err != nil {
		t.Fatal(err)
	}
	if len(cs.Agents) != 0 {
		t.Fatalf("agents = %+v", cs.Agents)
	}
	if _, err := os.Stat(filepath.Join(dir, ".glassops", "plan", "agents")); !os.IsNotExist(err) {
		t.Errorf("an agents folder was written: %v", err)
	}
	dest, err := readManifest(filepath.Join(dir, ".glassops", "plan", "destructiveChanges", "destructiveChanges.xml"))
	if err != nil || len(dest.members("GenAiPlugin")) != 0 || len(dest.members("ApexClass")) != 1 {
		t.Fatalf("destructive = %+v, %v", dest, err)
	}
	pkg, _ := readManifest(filepath.Join(dir, ".glassops", "plan", "package", "package.xml"))
	if len(pkg.members("GenAiFunction")) != 1 {
		t.Errorf("the main manifest lost a member: %+v", pkg)
	}
	if got := cs.Facts[providers.FactAgentsNotDeleted]; !reflect.DeepEqual(got, []string{"GenAiPlugin:Old_Topic"}) {
		t.Errorf("not deleted = %v", got)
	}
	if sum, _ := planDigest(dir, filepath.Join(dir, ".glassops", "plan")); sum != cs.SHA256 || cs.Empty {
		t.Errorf("digest or empty wrong: empty %v", cs.Empty)
	}
}

func TestPlanAgentsRefusesTwoSourcesForOneName(t *testing.T) {
	dir, cs := agentProject(t)
	m := filepath.Join(dir, "force-app", "main", "default")
	writeTestFile(t, filepath.Join(m, "genAiPlugins", "Shop_Hours_v1.genAiPlugin-meta.xml"), strings.ReplaceAll(agentTopic, "Shop_Hours", "Shop_Hours_v1"))
	writeTestFile(t, filepath.Join(m, "genAiPlannerBundles", "Shop_Agent_v1", "Shop_Agent_v1.genAiPlannerBundle"), strings.Replace(agentPlanner, "<genAiPlugins>", "<genAiPlugins>\n        <genAiPluginName>Shop_Hours_v1</genAiPluginName>\n    </genAiPlugins>\n    <genAiPlugins>", 1))
	rel := providers.AgentRelease{Bot: "Shop_Agent", Target: "prod", ToVersion: 2, Release: "switch", UserSHA256: "x"}
	err := New().PlanAgents(dir, &cs, []providers.AgentRelease{rel})
	if err == nil || !strings.Contains(err.Error(), "would both be named Shop_Hours_v2") {
		t.Fatalf("err = %v", err)
	}
}

func TestSetTopLevelTextLeavesNestedElements(t *testing.T) {
	in := "<BotVersion>\n    <botDialogs>\n        <status>Active</status>\n    </botDialogs>\n    <status>Active</status>\n</BotVersion>\n"
	got, err := setTopLevelText([]byte(in), "status", "Inactive")
	want := "<BotVersion>\n    <botDialogs>\n        <status>Active</status>\n    </botDialogs>\n    <status>Inactive</status>\n</BotVersion>\n"
	if err != nil || string(got) != want {
		t.Fatalf("got %q, %v", got, err)
	}
	same, err := setTopLevelText([]byte("<BotVersion><fullName>v1</fullName></BotVersion>"), "status", "Inactive")
	if err != nil || string(same) != "<BotVersion><fullName>v1</fullName></BotVersion>" {
		t.Fatalf("changed a file with no status: %q, %v", same, err)
	}
}
