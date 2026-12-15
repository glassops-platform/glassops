package cli

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

const agentDeployConfig = `version: 1
targets:
  qa:
    id: 00D000000000002AAA
    tier: qa
    auth: { method: sfdx-url, url: $SF_QA_AUTH_URL }
    agents:
      Shop_Agent: { user: $SHOP_AGENT_USER }
salesforce:
  test_level: { qa: RunLocalTests }
`

const agentUserName = "shop.agent@example.com"

func agentRelease() providers.AgentRelease {
	return providers.AgentRelease{
		Bot: "Shop_Agent", Target: "qa", FromVersion: 2, ToVersion: 3, Release: "switch",
		UserSHA256: providers.AgentUserDigest(agentUserName),
		Dir:        ".glassops/plan/agents/Shop_Agent", Tests: []string{"Shop_Test"},
	}
}

// agentDeployHarness is a deploy harness whose plan and PERMIT release Shop_Agent.
func agentDeployHarness(t *testing.T, release func(providers.AgentRelease) (providers.AgentReleaseResult, error)) *deployHarness {
	t.Helper()
	h := newDeployHarness(t, agentDeployConfig, nil)
	h.env["SHOP_AGENT_USER"] = agentUserName
	planPath := filepath.Join(h.dir, ".glassops", "plan.json")
	cs, err := providers.ReadChangeSet(planPath)
	if err != nil {
		t.Fatal(err)
	}
	cs.Agents = []providers.AgentRelease{agentRelease()}
	if err := providers.WriteChangeSet(planPath, cs); err != nil {
		t.Fatal(err)
	}
	h.rewritePermit(t, func(p *permit.Permit) {
		p.Agents = cs.Agents
		p.ChangeSetSHA256 = permit.ChangeSetDigest(cs)
	})
	h.fp.releaseAgent = release
	h.fp.agentStates = func([]string) (map[string]providers.AgentState, error) {
		return map[string]providers.AgentState{"Shop_Agent": {Bot: "Shop_Agent", Exists: true, Active: 2, Highest: 2}}, nil
	}
	return h
}

func TestDeploySwitchesTheAgentBeforeTheTag(t *testing.T) {
	var got providers.AgentRelease
	h := agentDeployHarness(t, func(rel providers.AgentRelease) (providers.AgentReleaseResult, error) {
		got = rel
		return providers.AgentReleaseResult{Switched: true, TestsRun: 2, SwitchMS: 4000}, nil
	})
	if code := h.run(); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got.Bot != "Shop_Agent" || got.ToVersion != 3 {
		t.Fatalf("release = %+v", got)
	}
	if h.opts.AgentUsers["Shop_Agent"] != agentUserName {
		t.Fatalf("deploy options = %+v", h.opts)
	}
	r := h.result(t, "deploy")
	if checkStatus(r, "agent.Shop_Agent") != run.StatusPass || checkStatus(r, "tag") != run.StatusPass {
		t.Fatalf("checks = %+v", r.Checks)
	}
	if r.Facts["deploy.agent.Shop_Agent.switched"] != true {
		t.Errorf("facts = %v", r.Facts)
	}
}

func TestDeployFailedAgentTestKeepsTheTag(t *testing.T) {
	h := agentDeployHarness(t, func(providers.AgentRelease) (providers.AgentReleaseResult, error) {
		return providers.AgentReleaseResult{TestsRun: 1, TestsFailed: 1, Problems: []string{"agent test Shop_Test case 1 failed"}}, nil
	})
	if code := h.run(); code != exitcode.Fail {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	r := h.result(t, "deploy")
	if checkStatus(r, "tag") != "" || checkStatus(r, "agent.Shop_Agent.1") != run.StatusFail {
		t.Fatalf("checks = %+v", r.Checks)
	}
}

func TestDeployAgentLeftInactiveIsExit6(t *testing.T) {
	h := agentDeployHarness(t, func(providers.AgentRelease) (providers.AgentReleaseResult, error) {
		return providers.AgentReleaseResult{LeftInactive: true, Problems: []string{"no version is active"}}, nil
	})
	if code := h.run(); code != exitcode.AgentInactive {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if checkStatus(h.result(t, "deploy"), "tag") != "" {
		t.Fatal("the tag moved")
	}
}

func TestDeployRefusesAPermitWithoutTheAgents(t *testing.T) {
	h := agentDeployHarness(t, nil)
	h.rewritePermit(t, func(p *permit.Permit) { p.Agents = nil })
	if code := h.run(); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if h.fp.deployCalls != 0 {
		t.Fatal("deploy ran")
	}
}

func TestDeployRefusesAnUnsetAgentUser(t *testing.T) {
	h := agentDeployHarness(t, nil)
	delete(h.env, "SHOP_AGENT_USER")
	if code := h.run(); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if h.fp.deployCalls != 0 || !strings.Contains(h.out.String(), "SHOP_AGENT_USER") {
		t.Fatalf("deploy calls %d, output:\n%s", h.fp.deployCalls, h.out)
	}
}

func TestPlanReleasesAChangedAgent(t *testing.T) {
	h, _, _ := planHarness(t, deltaSet(), nil, gitAnswers(map[string]string{
		"rev-parse --verify --quiet HEAD~1^{commit}": planBase,
	}))
	h.write(t, "glassops.yaml", agentDeployConfig)
	h.env["SHOP_AGENT_USER"] = agentUserName
	fp := h.app.Providers[0].(*fakeProvider)
	fp.auth = func(providers.Target) error { return nil }
	fp.describe = reportsAs(providers.KindSandbox)
	fp.agentChanges = func(_ providers.ChangeSet, bots []string) (providers.AgentChangeReport, error) {
		return providers.AgentChangeReport{Changed: bots, Unclaimed: []string{"GenAiPlugin:Loose"}}, nil
	}
	fp.agentStates = func([]string) (map[string]providers.AgentState, error) {
		return map[string]providers.AgentState{"Shop_Agent": {Bot: "Shop_Agent", Exists: true, Active: 2, Highest: 5}}, nil
	}
	var rels []providers.AgentRelease
	fp.planAgents = func(cs *providers.ChangeSet, r []providers.AgentRelease) error {
		rels = r
		cs.Agents = r
		return nil
	}
	if code := h.exec("plan", "--from", "HEAD~1", "--to", "HEAD", "--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(rels) != 1 || rels[0].FromVersion != 2 || rels[0].ToVersion != 6 || rels[0].UserSHA256 != providers.AgentUserDigest(agentUserName) || rels[0].Target != "qa" {
		t.Fatalf("releases = %+v", rels)
	}
	cs, err := providers.ReadChangeSet(filepath.Join(h.dir, ".glassops", "plan.json"))
	if err != nil || len(cs.Agents) != 1 {
		t.Fatalf("plan.json agents = %+v, %v", cs.Agents, err)
	}
	if !strings.Contains(h.out.String(), "GenAiPlugin:Loose") {
		t.Errorf("no warning for the unclaimed member:\n%s", h.out)
	}
	if strings.Contains(h.out.String(), agentUserName) {
		t.Error("the agent username reached the output")
	}
}

func TestPlanStopsWhenTheAgentVersionsCannotBeRead(t *testing.T) {
	h, _, _ := planHarness(t, deltaSet(), nil, gitAnswers(map[string]string{
		"rev-parse --verify --quiet HEAD~1^{commit}": planBase,
	}))
	h.write(t, "glassops.yaml", agentDeployConfig)
	h.env["SHOP_AGENT_USER"] = agentUserName
	fp := h.app.Providers[0].(*fakeProvider)
	fp.auth = func(providers.Target) error { return errors.New("no login") }
	fp.agentChanges = func(_ providers.ChangeSet, bots []string) (providers.AgentChangeReport, error) {
		return providers.AgentChangeReport{Changed: bots}, nil
	}
	if code := h.exec("plan", "--from", "HEAD~1", "--to", "HEAD", "--target", "qa"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if !strings.Contains(h.out.String(), "Shop_Agent") {
		t.Errorf("the error does not name the agent:\n%s", h.out)
	}
}

func TestGateAgentChecks(t *testing.T) {
	rel := agentRelease()
	cases := []struct {
		name    string
		cs      providers.ChangeSet
		changed []string
		deleted []string
		state   providers.AgentState
		env     map[string]string
		want    map[string]string
	}{
		{name: "planned without target", changed: []string{"Shop_Agent"}, want: map[string]string{checkAgentsPlan: "fail"}},
		{name: "no agent changed", want: map[string]string{checkAgentsPlan: "pass"}},
		{name: "deletes an agent component", deleted: []string{"GenAiPlugin:Old"}, want: map[string]string{checkAgentsPlan: "fail"}},
		{name: "another agent changed in place", changed: []string{"Help_Agent"}, cs: providers.ChangeSet{Agents: []providers.AgentRelease{rel}}, env: map[string]string{"SHOP_AGENT_USER": agentUserName}, state: providers.AgentState{Exists: true, Active: 2, Highest: 2}, want: map[string]string{checkAgentsPlan: "fail"}},
		{name: "as planned", cs: providers.ChangeSet{Agents: []providers.AgentRelease{rel}}, env: map[string]string{"SHOP_AGENT_USER": agentUserName}, state: providers.AgentState{Exists: true, Active: 2, Highest: 2}, want: map[string]string{checkAgentsUser: "pass", checkAgentsVersion: "pass"}},
		{name: "switched since plan", cs: providers.ChangeSet{Agents: []providers.AgentRelease{rel}}, env: map[string]string{"SHOP_AGENT_USER": agentUserName}, state: providers.AgentState{Exists: true, Active: 1, Highest: 2}, want: map[string]string{checkAgentsVersion: "fail"}},
		{name: "other user", cs: providers.ChangeSet{Agents: []providers.AgentRelease{rel}}, env: map[string]string{"SHOP_AGENT_USER": "else@example.com"}, state: providers.AgentState{Exists: true, Active: 2, Highest: 2}, want: map[string]string{checkAgentsUser: "fail"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.write(t, "glassops.yaml", agentDeployConfig)
			for k, v := range tc.env {
				h.env[k] = v
			}
			fp := &fakeProvider{detect: true,
				agentChanges: func(providers.ChangeSet, []string) (providers.AgentChangeReport, error) {
					return providers.AgentChangeReport{Changed: tc.changed, Deleted: tc.deleted}, nil
				},
				agentStates: func([]string) (map[string]providers.AgentState, error) {
					return map[string]providers.AgentState{"Shop_Agent": tc.state}, nil
				},
			}
			h.app.Providers = providers.Registry{fp}
			g := &globals{dir: h.dir}
			proj, err := h.app.loadProject(g)
			if err != nil {
				t.Fatal(err)
			}
			gr := &gateRun{app: h.app, cfg: proj.cfg, proj: proj}
			got := map[string]string{}
			for _, r := range gr.gateAgents(t.Context(), g, "qa", tc.cs, &fakeSession{}) {
				if got[r.Rule] != "fail" {
					got[r.Rule] = string(r.Outcome)
				}
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q (all %v)", k, got[k], v, got)
				}
			}
		})
	}
}

func TestDeployRefusesBeforeDeployingWhenTheAgentMoved(t *testing.T) {
	h := agentDeployHarness(t, nil)
	h.fp.agentStates = func([]string) (map[string]providers.AgentState, error) {
		return map[string]providers.AgentState{"Shop_Agent": {Bot: "Shop_Agent", Exists: true, Active: 3, Highest: 3}}, nil
	}
	if code := h.run(); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if h.fp.deployCalls != 0 || !strings.Contains(h.out.String(), "Nothing was deployed") {
		t.Fatalf("deploy calls %d, output:\n%s", h.fp.deployCalls, h.out)
	}
}

func TestDeployStopsAtTheFirstAgentThatDoesNotSwitch(t *testing.T) {
	var tried []string
	h := agentDeployHarness(t, func(rel providers.AgentRelease) (providers.AgentReleaseResult, error) {
		tried = append(tried, rel.Bot)
		return providers.AgentReleaseResult{Problems: []string{"switch failed"}}, nil
	})
	planPath := filepath.Join(h.dir, ".glassops", "plan.json")
	cs, err := providers.ReadChangeSet(planPath)
	if err != nil {
		t.Fatal(err)
	}
	second := agentRelease()
	second.Bot, second.Dir = "Zed_Agent", ".glassops/plan/agents/Zed_Agent"
	cs.Agents = append(cs.Agents, second)
	if err := providers.WriteChangeSet(planPath, cs); err != nil {
		t.Fatal(err)
	}
	h.rewritePermit(t, func(p *permit.Permit) {
		p.Agents = cs.Agents
		p.ChangeSetSHA256 = permit.ChangeSetDigest(cs)
	})
	h.write(t, "glassops.yaml", strings.Replace(agentDeployConfig, "      Shop_Agent: { user: $SHOP_AGENT_USER }\n", "      Shop_Agent: { user: $SHOP_AGENT_USER }\n      Zed_Agent: { user: $SHOP_AGENT_USER }\n", 1))
	loaded, err := config.Load(h.dir, "", "salesforce")
	if err != nil {
		t.Fatal(err)
	}
	h.rewritePermit(t, func(p *permit.Permit) { p.ConfigSHA256 = loaded.SHA256() })
	h.fp.agentStates = func([]string) (map[string]providers.AgentState, error) {
		return map[string]providers.AgentState{
			"Shop_Agent": {Bot: "Shop_Agent", Exists: true, Active: 2, Highest: 2},
			"Zed_Agent":  {Bot: "Zed_Agent", Exists: true, Active: 2, Highest: 2},
		}, nil
	}
	h.run()
	if len(tried) != 1 || tried[0] != "Shop_Agent" {
		t.Fatalf("tried = %v, output:\n%s", tried, h.out)
	}
	if checkStatus(h.result(t, "deploy"), "agent.Zed_Agent") != run.StatusSkipped {
		t.Fatalf("checks = %+v", h.result(t, "deploy").Checks)
	}
}

func TestPlanTakesAgentDeletionsOutWhenNoAgentChanged(t *testing.T) {
	h, _, _ := planHarness(t, deltaSet(), nil, gitAnswers(map[string]string{
		"rev-parse --verify --quiet HEAD~1^{commit}": planBase,
	}))
	h.write(t, "glassops.yaml", agentDeployConfig)
	fp := h.app.Providers[0].(*fakeProvider)
	fp.agentChanges = func(providers.ChangeSet, []string) (providers.AgentChangeReport, error) {
		return providers.AgentChangeReport{Deleted: []string{"GenAiPlugin:Old"}}, nil
	}
	called := false
	fp.planAgents = func(cs *providers.ChangeSet, rels []providers.AgentRelease) error {
		called = len(rels) == 0
		cs.Facts[providers.FactAgentsNotDeleted] = []string{"GenAiPlugin:Old"}
		return nil
	}
	if code := h.exec("plan", "--from", "HEAD~1", "--to", "HEAD", "--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if !called || !strings.Contains(h.out.String(), "GenAiPlugin:Old") {
		t.Fatalf("called %v, output:\n%s", called, h.out)
	}
}

func TestAgentTestDeploysReadsTheFacts(t *testing.T) {
	got := agentTestDeploys(map[string]any{
		"deploy.agent.Shop_Agent.tests_deploy_id": "0Af000000000001AAA",
		"deploy.agent.Help_Agent.tests_deploy_id": "",
		"deploy.agent.Shop_Agent.tests_run":       1,
		"deploy.agent.A.B.tests_deploy_id":        "0Af000000000002AAA",
		"deploy.id":                               "0Af000000000003AAA",
	})
	if len(got) != 1 || got["Shop_Agent"] != "0Af000000000001AAA" {
		t.Fatalf("got %v", got)
	}
}
