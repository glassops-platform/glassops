package salesforce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/providers"
)

var _ providers.AgentReleaser = (*Provider)(nil)

// agentPolicy paces the agent test runs and the switch readback. Tests replace it.
type agentPolicy struct {
	// Poll is the wait between two reads of a test run.
	Poll time.Duration
	// TestTimeout is the longest one test run may take.
	TestTimeout time.Duration
	// Readbacks is how many times the active version is read after a switch, Poll apart,
	// before the switch counts as failed.
	Readbacks int
	Sleep     func(ctx context.Context, d time.Duration) error
	Now       func() time.Time
}

var agentPace = agentPolicy{Poll: 3 * time.Second, TestTimeout: 10 * time.Minute, Readbacks: 5, Sleep: sleepCtx, Now: time.Now}

// botNamePattern is the API name shape plan and config allow. Names are put in SOQL, so
// anything else is refused before a query is built.
var botNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,79}$`)

// botVersionRow is one BotVersion of a BotDefinition.
type botVersionRow struct {
	ID            string `json:"Id"`
	VersionNumber int    `json:"VersionNumber"`
	Status        string `json:"Status"`
}

// botRow is a BotDefinition with its versions.
type botRow struct {
	ID            string `json:"Id"`
	DeveloperName string `json:"DeveloperName"`
	BotVersions   *struct {
		Done    *bool           `json:"done"`
		Records []botVersionRow `json:"records"`
	} `json:"BotVersions"`
}

// readBots reads bots' definitions and versions as sess.
func (p *Provider) readBots(ctx context.Context, sess *session, bots []string) (map[string]botRow, error) {
	quoted := make([]string, 0, len(bots))
	for _, b := range bots {
		if !botNamePattern.MatchString(b) {
			return nil, fmt.Errorf("salesforce: %q is not an agent API name", b)
		}
		quoted = append(quoted, "'"+b+"'")
	}
	soql := "SELECT Id, DeveloperName, (SELECT Id, VersionNumber, Status FROM BotVersions ORDER BY VersionNumber) FROM BotDefinition WHERE DeveloperName IN (" + strings.Join(quoted, ",") + ")"
	env, err := p.sf(ctx, sess, "", "data", "query", "--query", soql, "--target-org", sess.alias)
	if err != nil {
		return nil, describeErr("read the agents' versions", err)
	}
	var res struct {
		Done    *bool    `json:"done"`
		Records []botRow `json:"records"`
	}
	if err := json.Unmarshal(env.Result, &res); err != nil {
		return nil, fmt.Errorf("salesforce: could not read the agents' versions: %w", err)
	}
	if res.Done == nil || !*res.Done {
		return nil, errors.New("salesforce: the agents' versions came back incomplete, so they are not used")
	}
	out := map[string]botRow{}
	for _, r := range res.Records {
		if r.BotVersions != nil && (r.BotVersions.Done == nil || !*r.BotVersions.Done) {
			return nil, fmt.Errorf("salesforce: agent %s has more versions than one answer holds, so they are not used", r.DeveloperName)
		}
		if _, dup := out[r.DeveloperName]; dup {
			return nil, fmt.Errorf("salesforce: the target has more than one agent named %s", r.DeveloperName)
		}
		out[r.DeveloperName] = r
	}
	return out, nil
}

func (r botRow) versions() []botVersionRow {
	if r.BotVersions == nil {
		return nil
	}
	return r.BotVersions.Records
}

// state sums a bot's versions up.
func (r botRow) state(bot string) (providers.AgentState, error) {
	st := providers.AgentState{Bot: bot, Exists: true}
	for _, v := range r.versions() {
		if v.VersionNumber > st.Highest {
			st.Highest = v.VersionNumber
		}
		if v.Status == "Active" {
			if st.Active != 0 {
				return st, fmt.Errorf("salesforce: agent %s reads more than one active version", bot)
			}
			st.Active = v.VersionNumber
		}
	}
	return st, nil
}

// AgentStates reads each bot's versions on the target. A bot the target lacks has Exists false.
func (p *Provider) AgentStates(ctx context.Context, s providers.Session, bots []string) (map[string]providers.AgentState, error) {
	sess, ok := asSession(s)
	if !ok {
		return nil, errors.New("salesforce: session was not made by this provider")
	}
	if len(bots) == 0 {
		return map[string]providers.AgentState{}, nil
	}
	rows, err := p.readBots(ctx, sess, bots)
	if err != nil {
		return nil, err
	}
	out := map[string]providers.AgentState{}
	for _, b := range bots {
		row, ok := rows[b]
		if !ok {
			out[b] = providers.AgentState{Bot: b}
			continue
		}
		st, err := row.state(b)
		if err != nil {
			return nil, err
		}
		out[b] = st
	}
	return out, nil
}

// restCall is one call through "sf api request rest". The path is relative to
// services/data/v<api>.
func (p *Provider) restCall(ctx context.Context, sess *session, api, method, path string, body any) (int, json.RawMessage, error) {
	args := []string{"api", "request", "rest", "services/data/v" + api + path, "--method", method, "--target-org", sess.alias}
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		args = append(args, "--body", string(b))
	}
	env, err := p.sf(ctx, sess, "", args...)
	var res struct {
		StatusCode int             `json:"statusCode"`
		Body       json.RawMessage `json:"body"`
	}
	if len(env.Result) > 0 {
		_ = json.Unmarshal(env.Result, &res)
	}
	if res.StatusCode == 0 {
		if err != nil {
			return 0, nil, describeErr(method+" "+path, err)
		}
		return 0, nil, fmt.Errorf("salesforce: %s %s gave no HTTP status", method, path)
	}
	if res.StatusCode >= 400 {
		return res.StatusCode, res.Body, fmt.Errorf("salesforce: %s %s answered HTTP %d: %s", method, path, res.StatusCode, restErrorText(res.Body))
	}
	if err != nil {
		// sf failed for a reason other than the HTTP status, so the answer is not trusted.
		return res.StatusCode, res.Body, describeErr(method+" "+path, err)
	}
	return res.StatusCode, res.Body, nil
}

// restErrorText is the message of a REST error body, or the body cut short.
func restErrorText(body json.RawMessage) string {
	var list []struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
	}
	if json.Unmarshal(body, &list) == nil && len(list) > 0 {
		return strings.TrimSpace(list[0].ErrorCode + ": " + list[0].Message)
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// apiVersion is the API version sf uses for the session's org, such as 66.0.
func (p *Provider) apiVersion(ctx context.Context, sess *session) (string, error) {
	env, err := p.sf(ctx, sess, "", "org", "display", "--target-org", sess.alias)
	if err != nil {
		return "", describeErr("display the org", err)
	}
	var disp struct {
		APIVersion string `json:"apiVersion"`
	}
	if err := json.Unmarshal(env.Result, &disp); err != nil {
		return "", fmt.Errorf("salesforce: could not read org display: %w", err)
	}
	if _, err := strconv.ParseFloat(disp.APIVersion, 64); err != nil || !strings.Contains(disp.APIVersion, ".") {
		return "", fmt.Errorf("salesforce: org display gave API version %q", disp.APIVersion)
	}
	return disp.APIVersion, nil
}

// agentTestOutcome is one test run's result.
type agentTestOutcome struct {
	cases, failed int
	problems      []string
}

// runAgentTest runs one AiEvaluationDefinition and reads its results.
func (p *Provider) runAgentTest(ctx context.Context, sess *session, api, name string) agentTestOutcome {
	var out agentTestOutcome
	fail := func(format string, a ...any) agentTestOutcome {
		out.problems = append(out.problems, fmt.Sprintf("agent test %s: ", name)+fmt.Sprintf(format, a...))
		return out
	}
	_, body, err := p.restCall(ctx, sess, api, "POST", "/einstein/ai-evaluations/runs", map[string]string{"aiEvaluationDefinitionName": name})
	if err != nil {
		return fail("could not start: %v", err)
	}
	var start struct {
		RunID string `json:"runId"`
	}
	if json.Unmarshal(body, &start) != nil || !recordIDPattern.MatchString(start.RunID) {
		return fail("the start answer has no run Id")
	}
	deadline := agentPace.Now().Add(agentPace.TestTimeout)
	for {
		if err := agentPace.Sleep(ctx, agentPace.Poll); err != nil {
			return fail("stopped waiting: %v", err)
		}
		_, body, err := p.restCall(ctx, sess, api, "GET", "/einstein/ai-evaluations/runs/"+start.RunID, nil)
		if err != nil {
			return fail("could not read run %s: %v", start.RunID, err)
		}
		var st struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(body, &st) != nil {
			return fail("could not read run %s status", start.RunID)
		}
		if !strings.EqualFold(st.Status, "new") {
			_, body, err = p.restCall(ctx, sess, api, "GET", "/einstein/ai-evaluations/runs/"+start.RunID+"/results", nil)
			if err != nil {
				return fail("could not read run %s results: %v", start.RunID, err)
			}
			done, res := readAgentResults(name, body)
			if done {
				return res
			}
		}
		if agentPace.Now().After(deadline) {
			return fail("run %s did not finish within %s", start.RunID, agentPace.TestTimeout)
		}
	}
}

// agentResults is the results answer of an agent test run.
type agentResults struct {
	Status    string `json:"status"`
	TestCases []struct {
		Status      string `json:"status"`
		TestNumber  int    `json:"testNumber"`
		TestResults []struct {
			Name          string `json:"name"`
			Result        string `json:"result"`
			ExpectedValue string `json:"expectedValue"`
			ActualValue   string `json:"actualValue"`
			ErrorMessage  string `json:"errorMessage"`
		} `json:"testResults"`
	} `json:"testCases"`
}

// agentRunEnded are run states that will not reach completed.
var agentRunEnded = map[string]bool{"error": true, "terminated": true, "cancelled": true, "canceled": true, "failed": true}

// readAgentResults reads a results answer. done is false while the run is still going. A test
// case passes when it completed and every one of its results is PASS. Values come HTML-entity
// encoded and are decoded for the report.
func readAgentResults(name string, body json.RawMessage) (bool, agentTestOutcome) {
	var out agentTestOutcome
	var r agentResults
	if err := json.Unmarshal(body, &r); err != nil {
		out.problems = append(out.problems, fmt.Sprintf("agent test %s: could not read its results", name))
		return true, out
	}
	status := strings.ToLower(r.Status)
	if agentRunEnded[status] {
		out.problems = append(out.problems, fmt.Sprintf("agent test %s: the run ended %s", name, r.Status))
		return true, out
	}
	if status != "completed" {
		return false, out
	}
	if len(r.TestCases) == 0 {
		out.problems = append(out.problems, fmt.Sprintf("agent test %s: the run has no test cases", name))
		return true, out
	}
	for _, tc := range r.TestCases {
		out.cases++
		ok := strings.EqualFold(tc.Status, "completed") && len(tc.TestResults) > 0
		var why []string
		if !strings.EqualFold(tc.Status, "completed") {
			why = append(why, "case status "+tc.Status)
		}
		for _, tr := range tc.TestResults {
			if tr.Result != "PASS" {
				ok = false
				line := fmt.Sprintf("%s expected %q got %q", tr.Name, html.UnescapeString(tr.ExpectedValue), html.UnescapeString(tr.ActualValue))
				if tr.ErrorMessage != "" {
					line += " (" + html.UnescapeString(tr.ErrorMessage) + ")"
				}
				why = append(why, line)
			}
		}
		if !ok {
			out.failed++
			if len(why) == 0 {
				why = append(why, "no results")
			}
			out.problems = append(out.problems, fmt.Sprintf("agent test %s case %d failed: %s", name, tc.TestNumber, strings.Join(why, ", ")))
		}
	}
	return true, out
}

// activate asks Salesforce to make version Id the bot's active version.
func (p *Provider) activate(ctx context.Context, sess *session, api, versionID string) error {
	if !recordIDPattern.MatchString(versionID) {
		return fmt.Errorf("salesforce: %q is not a record Id", versionID)
	}
	_, _, err := p.restCall(ctx, sess, api, "POST", "/connect/bot-versions/"+versionID+"/activation", map[string]string{"status": "Active"})
	return err
}

// activeAfter reads the bot's active version until it is want, up to agentPace.Readbacks
// times, and returns the last reading.
func (p *Provider) activeAfter(ctx context.Context, sess *session, bot string, want int) (int, error) {
	active := -1
	var lastErr error
	for i := 0; i < agentPace.Readbacks; i++ {
		if i > 0 {
			if err := agentPace.Sleep(ctx, agentPace.Poll); err != nil {
				return active, err
			}
		}
		rows, err := p.readBots(ctx, sess, []string{bot})
		if err != nil {
			lastErr = err
			continue
		}
		row, ok := rows[bot]
		if !ok {
			lastErr = fmt.Errorf("salesforce: agent %s is not on the target", bot)
			continue
		}
		st, err := row.state(bot)
		if err != nil {
			lastErr = err
			continue
		}
		active, lastErr = st.Active, nil
		if active == want {
			return active, nil
		}
	}
	return active, lastErr
}

// ReleaseAgent checks that rel.ToVersion is deployed and inactive and that rel.FromVersion
// still serves, deploys the agent's tests from the copy under dir, runs them against
// rel.ToVersion, and switches to it. A failed
// test stops before the switch. A failed switch makes rel.FromVersion active again when no
// version is active, and reports LeftInactive when that fails too.
func (p *Provider) ReleaseAgent(ctx context.Context, s providers.Session, dir string, rel providers.AgentRelease) (providers.AgentReleaseResult, error) {
	res := providers.AgentReleaseResult{Facts: map[string]any{}}
	sess, ok := asSession(s)
	if !ok {
		return res, errors.New("salesforce: session was not made by this provider")
	}
	problem := func(format string, a ...any) (providers.AgentReleaseResult, error) {
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: ", rel.Bot)+fmt.Sprintf(format, a...))
		return res, nil
	}
	api, err := p.apiVersion(ctx, sess)
	if err != nil {
		return res, err
	}
	rows, err := p.readBots(ctx, sess, []string{rel.Bot})
	if err != nil {
		return res, err
	}
	row, ok := rows[rel.Bot]
	if !ok {
		return problem("the target has no agent of that name after the deploy")
	}
	st, err := row.state(rel.Bot)
	if err != nil {
		return res, err
	}
	var to, from botVersionRow
	for _, v := range row.versions() {
		switch v.VersionNumber {
		case rel.ToVersion:
			to = v
		case rel.FromVersion:
			from = v
		}
	}
	if to.ID == "" {
		return problem("version %d is not on the target after the deploy", rel.ToVersion)
	}
	if st.Active == rel.ToVersion {
		return problem("version %d is already active, which only a person or another run could have done", rel.ToVersion)
	}
	if st.Active != rel.FromVersion {
		return problem("version %d is active, but the PERMIT was issued while version %d was. Plan again", st.Active, rel.FromVersion)
	}

	testsID, err := p.deployAgentTests(ctx, sess, dir, rel)
	res.TestsDeployID = testsID
	if err != nil {
		return problem("%v. Version %d was not switched to, and version %d still serves", err, rel.ToVersion, rel.FromVersion)
	}
	for _, t := range rel.Tests {
		o := p.runAgentTest(ctx, sess, api, t)
		res.TestsRun += o.cases
		res.TestsFailed += o.failed
		res.Problems = append(res.Problems, o.problems...)
	}
	res.Facts["salesforce.agent_tests_run"] = res.TestsRun
	res.Facts["salesforce.agent_tests_failed"] = res.TestsFailed
	if len(res.Problems) > 0 {
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: version %d was not switched to, and version %d still serves", rel.Bot, rel.ToVersion, rel.FromVersion))
		return res, nil
	}

	started := agentPace.Now()
	actErr := p.activate(ctx, sess, api, to.ID)
	res.SwitchMS = agentPace.Now().Sub(started).Milliseconds()
	active, readErr := p.activeAfter(ctx, sess, rel.Bot, rel.ToVersion)
	if active == rel.ToVersion {
		res.Switched = true
		res.Facts["salesforce.agent_active_version"] = active
		return res, nil
	}
	if actErr != nil {
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: the switch to version %d failed: %v", rel.Bot, rel.ToVersion, actErr))
	} else {
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: version %d does not read active after the switch", rel.Bot, rel.ToVersion))
	}
	if readErr != nil {
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: %v", rel.Bot, readErr))
	}
	switch {
	case active < 0:
		// Nothing could be read, so which version serves is unknown. Activating the old
		// version blind could undo a switch that landed late, so a person decides.
		res.LeftInactive = true
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: its active version could not be read after the switch, so which version serves is unknown. Check the agent and activate the version you want by hand", rel.Bot))
		return res, nil
	case active > 0 && active == rel.FromVersion:
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: version %d still serves", rel.Bot, rel.FromVersion))
		return res, nil
	case active > 0:
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: version %d is active, which neither plan nor deploy chose", rel.Bot, active))
		return res, nil
	case rel.FromVersion == 0 || from.ID == "":
		res.LeftInactive = rel.FromVersion > 0
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: no version is active", rel.Bot))
		return res, nil
	}
	// No version reads active: put the old version back.
	reErr := p.activate(ctx, sess, api, from.ID)
	again, _ := p.activeAfter(ctx, sess, rel.Bot, rel.FromVersion)
	switch again {
	case rel.FromVersion:
		res.Problems = append(res.Problems, fmt.Sprintf("agent %s: version %d was made active again and serves", rel.Bot, rel.FromVersion))
		return res, nil
	case rel.ToVersion:
		// The switch landed after the readbacks gave up. The new version passed its tests and
		// serves, so the release counts as done.
		res.Switched, res.Problems = true, nil
		res.Facts["salesforce.agent_active_version"] = again
		res.Facts["salesforce.agent_switch_late"] = true
		return res, nil
	}
	res.LeftInactive = true
	line := fmt.Sprintf("agent %s: version %d could not be made active again, so no version of the agent may be serving. Activate version %d by hand", rel.Bot, rel.FromVersion, rel.FromVersion)
	if reErr != nil {
		line += fmt.Sprintf(" (%v)", reErr)
	}
	res.Problems = append(res.Problems, line)
	return res, nil
}

// sortedBots is the bots of releases in order.
func sortedBots(rels []providers.AgentRelease) []string {
	out := make([]string, 0, len(rels))
	for _, r := range rels {
		out = append(out, r.Bot)
	}
	sort.Strings(out)
	return out
}

// agentsCheck is verify.agents: each released agent's active version is the one the plan
// switched to.
func (p *Provider) agentsCheck(ctx context.Context, sess *session, dir string, v *verifyRun, rels []providers.AgentRelease, testDeploys map[string]string) error {
	if len(rels) == 0 {
		// A plan that releases no agent gets no agent check, so verify reads as before.
		return nil
	}
	states, err := p.AgentStates(ctx, sess, sortedBots(rels))
	if err != nil {
		return err
	}
	var bad, good []string
	for _, rel := range rels {
		st := states[rel.Bot]
		switch {
		case !st.Exists:
			bad = append(bad, fmt.Sprintf("%s is not on the target", rel.Bot))
		case st.Active != rel.ToVersion:
			bad = append(bad, fmt.Sprintf("%s has version %d active, not %d", rel.Bot, st.Active, rel.ToVersion))
		default:
			good = append(good, fmt.Sprintf("%s v%d", rel.Bot, rel.ToVersion))
		}
		problems, err := p.agentTestsDeployed(ctx, sess, dir, rel, testDeploys[rel.Bot])
		if err != nil {
			return err
		}
		bad = append(bad, problems...)
	}
	v.res.Facts["verify.agent_test_deploys"] = agentTestDeployIDs(rels, testDeploys)
	if len(bad) > 0 {
		v.add(CheckVerifyAgents, providers.VerifyFail, strings.Join(bad, "; "))
		return nil
	}
	v.add(CheckVerifyAgents, providers.VerifyPass, "active: "+strings.Join(good, ", "))
	return nil
}

// agentTestsDeployed checks that the deploy deploy recorded for rel's agent tests succeeded, was
// not check-only, and lists every test among its component successes. It returns one line per
// problem.
func (p *Provider) agentTestsDeployed(ctx context.Context, sess *session, dir string, rel providers.AgentRelease, id string) ([]string, error) {
	if len(rel.Tests) == 0 {
		return nil, nil
	}
	if !fullDeployIDPattern.MatchString(id) {
		return []string{fmt.Sprintf("%s: the deploy result records no deploy of its agent tests", rel.Bot)}, nil
	}
	dr, err := p.readDeployRequest(ctx, sess, id)
	if err != nil {
		return nil, err
	}
	var bad []string
	if dr.Status != "Succeeded" {
		bad = append(bad, fmt.Sprintf("%s: the deploy of its agent tests %s is %s", rel.Bot, id, orUnknown(dr.Status)))
	}
	if dr.CheckOnly != nil && *dr.CheckOnly {
		bad = append(bad, fmt.Sprintf("%s: the deploy of its agent tests %s is check-only", rel.Bot, id))
	}
	rep, err := p.readDeployReport(ctx, sess, dir, id)
	if err != nil {
		return nil, err
	}
	deployed := map[string]bool{}
	for _, c := range rep.Details.ComponentSuccesses {
		if c.ComponentType != "" && (c.Deleted == nil || !*c.Deleted) {
			deployed[memberKey(c.ComponentType, c.FullName)] = true
		}
	}
	for _, t := range rel.Tests {
		if !memberFound(deployed, typeAgentTest, t) {
			bad = append(bad, fmt.Sprintf("%s: agent test %s is not in the component successes of %s", rel.Bot, t, id))
		}
	}
	return bad, nil
}

// agentTestDeployIDs lists the recorded test deploy of each agent rels release, in order.
func agentTestDeployIDs(rels []providers.AgentRelease, testDeploys map[string]string) []string {
	ids := []string{}
	for _, rel := range rels {
		if id := testDeploys[rel.Bot]; id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}
