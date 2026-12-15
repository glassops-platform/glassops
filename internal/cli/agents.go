package cli

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// Check names of an agent release.
const (
	checkAgentsPlan    = "agents.plan"
	checkAgentsUser    = "agents.user"
	checkAgentsVersion = "agents.version"
	checkAgentsTarget  = "agents.target"
)

// configuredAgents is the sorted agent names of target name, or nil.
func configuredAgents(cfg *config.Config, name string) []string {
	t, ok := cfg.Targets[name]
	if !ok || len(t.Agents) == 0 {
		return nil
	}
	out := make([]string, 0, len(t.Agents))
	for b := range t.Agents {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// agentUser resolves the agent user of bot on target name.
func (app *App) agentUser(cfg *config.Config, name, bot string) (string, error) {
	a, ok := cfg.Targets[name].Agents[bot]
	if !ok {
		return "", fmt.Errorf("targets.%s.agents has no %s", name, bot)
	}
	u, ok := config.ResolveRef(a.User, app.LookupEnv)
	if !ok {
		return "", fmt.Errorf("targets.%s.agents.%s.user is %s, which is not set", name, bot, a.User)
	}
	return u, nil
}

// agentUsers resolves the agent user of every agent cs releases. They must all be for target
// name, the target whose versions plan read.
func (app *App) agentUsers(cfg *config.Config, name string, cs providers.ChangeSet) (map[string]string, error) {
	if len(cs.Agents) == 0 {
		return nil, nil
	}
	users := map[string]string{}
	for _, rel := range cs.Agents {
		if rel.Target != name {
			return nil, fmt.Errorf("the plan releases agent %s on target %s, not %s. Plan again with --target %s", rel.Bot, rel.Target, name, name)
		}
		u, err := app.agentUser(cfg, name, rel.Bot)
		if err != nil {
			return nil, err
		}
		users[rel.Bot] = u
	}
	return users, nil
}

// planAgents is plan's agents step for target name. For each configured agent the change set
// touches, it logs in to the target, reads the agent's versions and has the provider write the
// next version into the plan. It changes cs and adds facts and checks to res.
func (app *App) planAgents(ctx context.Context, proj *project, c ci.CI, g *globals, name string, cs *providers.ChangeSet, res *run.Result) error {
	bots := configuredAgents(proj.cfg, name)
	if len(bots) == 0 {
		return nil
	}
	ar, ok := proj.provider.(providers.AgentReleaser)
	if !ok {
		return fmt.Errorf("targets.%s.agents is set, and provider %s cannot release agents", name, proj.provider.Name())
	}
	report, err := ar.AgentChanges(g.dir, *cs, bots)
	if err != nil {
		return err
	}
	changed := report.Changed
	if len(report.Unclaimed) > 0 {
		msg := fmt.Sprintf("the change set changes agent components no configured agent uses, and they deploy in place: %s", strings.Join(report.Unclaimed, ", "))
		res.AddCheck("agents.unclaimed", run.StatusSkipped, msg)
		c.Annotate(ci.Warning, "plan: "+msg)
	}
	res.Facts["plan.agents_unclaimed"] = nonNil(report.Unclaimed)
	res.Facts["plan.agents"] = nonNil(changed)
	if len(changed) == 0 {
		if len(report.Deleted) == 0 {
			return nil
		}
		// No agent changed, but the plan deletes agent components a serving version may use.
		// They are taken out of the plan, as a release would.
		if err := ar.PlanAgents(g.dir, cs, nil); err != nil {
			return err
		}
		warnNotDeleted(c, res, name, cs)
		return nil
	}

	users := map[string]string{}
	for _, b := range changed {
		u, err := app.agentUser(proj.cfg, name, b)
		if err != nil {
			return err
		}
		users[b] = u
	}
	t, err := app.target(proj.cfg, name)
	if err != nil {
		return err
	}
	sess, _, err := app.connect(ctx, proj.provider, t)
	if err != nil {
		return fmt.Errorf("agents %s changed, so plan reads their versions on %s: %w", strings.Join(changed, ", "), name, err)
	}
	defer sess.Close()
	states, err := ar.AgentStates(ctx, sess, changed)
	if err != nil {
		return fmt.Errorf("agents %s changed, so plan reads their versions on %s: %w", strings.Join(changed, ", "), name, err)
	}
	rels := make([]providers.AgentRelease, 0, len(changed))
	for _, b := range changed {
		st := states[b]
		rels = append(rels, providers.AgentRelease{
			Bot:         b,
			Target:      name,
			FromVersion: st.Active,
			ToVersion:   st.Highest + 1,
			Release:     proj.cfg.Targets[name].Agents[b].ReleaseMode(),
			UserSHA256:  providers.AgentUserDigest(users[b]),
		})
	}
	if err := ar.PlanAgents(g.dir, cs, rels); err != nil {
		return err
	}
	var lines []string
	for _, r := range cs.Agents {
		lines = append(lines, fmt.Sprintf("%s v%d to v%d", r.Bot, r.FromVersion, r.ToVersion))
	}
	res.AddCheck(checkAgentsPlan, run.StatusPass, "new versions: "+strings.Join(lines, ", "))
	var untested []string
	for _, r := range cs.Agents {
		if len(r.Tests) == 0 {
			untested = append(untested, r.Bot)
		}
	}
	if len(untested) > 0 {
		msg := fmt.Sprintf("agents %s have no agent test (AiEvaluationDefinition) in the source, so deploy will switch to the new version without testing it", strings.Join(untested, ", "))
		res.AddCheck("agents.untested", run.StatusSkipped, msg)
		c.Annotate(ci.Warning, "plan: "+msg)
	}
	warnNotDeleted(c, res, name, cs)
	return nil
}

// warnNotDeleted reports the agent components the plan left out of its destructive manifests.
func warnNotDeleted(c ci.CI, res *run.Result, name string, cs *providers.ChangeSet) {
	kept, _ := cs.Facts[providers.FactAgentsNotDeleted].([]string)
	if len(kept) == 0 {
		return
	}
	msg := fmt.Sprintf("these agent components were deleted from the source and are not deleted from %s, because an older version of the agent may use them: %s", name, strings.Join(kept, ", "))
	res.AddCheck("agents.not_deleted", run.StatusSkipped, msg)
	c.Annotate(ci.Warning, "plan: "+msg)
}

func nonNil(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

// gateAgents is gate's agent checks for target name. sess is the guard's session, nil when
// the guard did not run. It returns no check when the target has no agents and the plan
// releases none.
func (r *gateRun) gateAgents(ctx context.Context, g *globals, name string, cs providers.ChangeSet, sess providers.Session) []policy.Result {
	bots := configuredAgents(r.cfg, name)
	if len(bots) == 0 && len(cs.Agents) == 0 {
		return nil
	}
	ar, _ := r.proj.provider.(providers.AgentReleaser)
	fail := func(rule, format string, a ...any) policy.Result {
		return policy.Result{Rule: rule, Outcome: policy.Fail, Detail: fmt.Sprintf(format, a...)}
	}
	var out []policy.Result

	// agents.plan: the plan must have been made for this target with today's config, so every
	// agent change is a new version, none edits a serving version in place, and none deletes a
	// component an older version may use. A released agent's members are no longer in the
	// manifest, so whatever AgentChanges still finds was not released.
	if ar == nil {
		return []policy.Result{fail(checkAgentsPlan, "targets.%s.agents is set or the plan releases agents, and provider %s cannot release agents", name, r.proj.provider.Name())}
	}
	report, err := ar.AgentChanges(g.dir, cs, bots)
	switch {
	case err != nil:
		return append(out, fail(checkAgentsPlan, "could not read which agents the plan changes: %v", err))
	case len(report.Changed) > 0:
		return append(out, fail(checkAgentsPlan, "the plan changes agents %s in place, so it was not made with --target %s and the current config. Plan again with --target %s", strings.Join(report.Changed, ", "), name, name))
	case len(report.Deleted) > 0 && len(bots) > 0:
		return append(out, fail(checkAgentsPlan, "the plan deletes agent components %s, which an older version of an agent may use. Plan again with --target %s", strings.Join(report.Deleted, ", "), name))
	}
	if len(cs.Agents) == 0 {
		return append(out, policy.Result{Rule: checkAgentsPlan, Outcome: policy.Pass, Detail: "the plan changes no configured agent"})
	}
	out = append(out, policy.Result{Rule: checkAgentsPlan, Outcome: policy.Pass, Detail: "every configured agent the plan changes is released as a new version"})
	wrongTarget := false
	for _, rel := range cs.Agents {
		if rel.Target != name {
			out = append(out, fail(checkAgentsTarget, "the plan releases agent %s on target %s, not %s", rel.Bot, rel.Target, name))
			wrongTarget = true
		}
	}
	if wrongTarget {
		return out
	}

	// agents.user: the configured user resolves and is the one the plan was made with.
	var users []string
	for _, rel := range cs.Agents {
		u, err := r.app.agentUser(r.cfg, name, rel.Bot)
		switch {
		case err != nil:
			out = append(out, fail(checkAgentsUser, "agent %s: %v", rel.Bot, err))
		case providers.AgentUserDigest(u) != rel.UserSHA256:
			out = append(out, fail(checkAgentsUser, "agent %s: the configured user is not the one the plan was made with. Plan again", rel.Bot))
		default:
			users = append(users, rel.Bot)
		}
	}
	if len(users) == len(cs.Agents) {
		out = append(out, policy.Result{Rule: checkAgentsUser, Outcome: policy.Pass, Detail: "agent users match the plan: " + strings.Join(users, ", ")})
	}

	// agents.version: the version serving now is the one plan read, so nobody switched since.
	if sess == nil || ar == nil {
		out = append(out, policy.Result{Rule: checkAgentsVersion, Outcome: policy.Skipped, Detail: "the guard did not log in, so the active versions were not read. deploy reads them again before it switches"})
		return out
	}
	bs := make([]string, 0, len(cs.Agents))
	for _, rel := range cs.Agents {
		bs = append(bs, rel.Bot)
	}
	states, err := ar.AgentStates(ctx, sess, bs)
	if err != nil {
		return append(out, fail(checkAgentsVersion, "could not read the agents' versions: %v", err))
	}
	var bad, good []string
	for _, rel := range cs.Agents {
		st := states[rel.Bot]
		switch {
		case st.Active != rel.FromVersion:
			bad = append(bad, fmt.Sprintf("%s has version %d active, and the plan was made while version %d was", rel.Bot, st.Active, rel.FromVersion))
		case st.Highest >= rel.ToVersion:
			bad = append(bad, fmt.Sprintf("%s already has a version %d", rel.Bot, st.Highest))
		default:
			good = append(good, fmt.Sprintf("%s v%d", rel.Bot, rel.FromVersion))
		}
	}
	if len(bad) > 0 {
		return append(out, fail(checkAgentsVersion, "%s. Plan again", strings.Join(bad, ". ")))
	}
	return append(out, policy.Result{Rule: checkAgentsVersion, Outcome: policy.Pass, Detail: "active as planned: " + strings.Join(good, ", ")})
}

// errAgentInactive marks a deploy that left an agent with no active version.
var errAgentInactive = errors.New("an agent has no active version")

// releaseAgents switches each agent cs releases, in order, after the deploy passed. It stops at
// the first agent that does not switch, so a broken release never moves on to the next agent,
// and records the ones it did not try. It returns errAgentInactive when an agent was left with
// no active version, and adds a failed check for any other problem. ok is true when every
// agent switched.
func (app *App) releaseAgents(ctx context.Context, proj *project, sess providers.Session, dir string, cs providers.ChangeSet, res *run.Result) (bool, error) {
	if len(cs.Agents) == 0 {
		return true, nil
	}
	ar, ok := proj.provider.(providers.AgentReleaser)
	if !ok {
		res.AddCheck(checkAgentsVersion, run.StatusError, fmt.Sprintf("provider %s cannot release agents", proj.provider.Name()))
		return false, nil
	}
	for i, rel := range cs.Agents {
		out, err := ar.ReleaseAgent(ctx, sess, dir, rel)
		for k, v := range out.Facts {
			res.Facts["deploy.agent."+rel.Bot+"."+strings.TrimPrefix(k, "salesforce.")] = v
		}
		res.Facts["deploy.agent."+rel.Bot+".tests_run"] = out.TestsRun
		res.Facts["deploy.agent."+rel.Bot+".tests_failed"] = out.TestsFailed
		if out.TestsDeployID != "" {
			res.Facts["deploy.agent."+rel.Bot+agentTestsDeployFact] = out.TestsDeployID
		}
		res.Facts["deploy.agent."+rel.Bot+".switched"] = out.Switched
		if err == nil && out.Switched {
			detail := fmt.Sprintf("%d test cases passed on version %d, switched from version %d in %d ms", out.TestsRun, rel.ToVersion, rel.FromVersion, out.SwitchMS)
			if len(rel.Tests) == 0 {
				detail = fmt.Sprintf("no agent test to run, switched from version %d to %d in %d ms", rel.FromVersion, rel.ToVersion, out.SwitchMS)
			}
			res.AddCheck("agent."+rel.Bot, run.StatusPass, detail)
			continue
		}
		switch {
		case err != nil:
			res.AddCheck("agent."+rel.Bot, run.StatusError, err.Error())
		case len(out.Problems) == 0:
			res.AddCheck("agent."+rel.Bot, run.StatusFail, fmt.Sprintf("version %d was not switched to", rel.ToVersion))
		default:
			for j, p := range out.Problems {
				res.AddCheck(fmt.Sprintf("agent.%s.%d", rel.Bot, j+1), run.StatusFail, p)
			}
		}
		for _, rest := range cs.Agents[i+1:] {
			res.Facts["deploy.agent."+rest.Bot+".switched"] = false
			res.AddCheck("agent."+rest.Bot, run.StatusSkipped, fmt.Sprintf("not tried, because agent %s did not switch. Version %d is deployed and inactive", rel.Bot, rest.ToVersion))
		}
		if out.LeftInactive {
			return false, errAgentInactive
		}
		return false, nil
	}
	return true, nil
}

// checkAgentVersions refuses, before anything is deployed, when an agent's active version is
// not the one plan read or its new version number is already taken. A deploy that went ahead
// would overwrite a version someone else made. It returns nil when cs releases no agent.
func (app *App) checkAgentVersions(ctx context.Context, proj *project, sess providers.Session, cs providers.ChangeSet) error {
	if len(cs.Agents) == 0 {
		return nil
	}
	ar, ok := proj.provider.(providers.AgentReleaser)
	if !ok {
		return fmt.Errorf("provider %s cannot release agents", proj.provider.Name())
	}
	bots := make([]string, 0, len(cs.Agents))
	for _, rel := range cs.Agents {
		bots = append(bots, rel.Bot)
	}
	states, err := ar.AgentStates(ctx, sess, bots)
	if err != nil {
		return fmt.Errorf("read the agents' versions before the deploy: %w", err)
	}
	for _, rel := range cs.Agents {
		st := states[rel.Bot]
		switch {
		case st.Active != rel.FromVersion:
			return fmt.Errorf("agent %s has version %d active, and the plan was made while version %d was. Nothing was deployed. Plan again", rel.Bot, st.Active, rel.FromVersion)
		case st.Highest >= rel.ToVersion:
			return fmt.Errorf("agent %s already has a version %d, so the plan's version %d is taken. Nothing was deployed. Plan again", rel.Bot, st.Highest, rel.ToVersion)
		}
	}
	return nil
}

// samePermitAgents reports whether the PERMIT names exactly the agent releases of the plan.
func samePermitAgents(pm, cs []providers.AgentRelease) bool {
	if len(pm) == 0 && len(cs) == 0 {
		return true
	}
	return reflect.DeepEqual(pm, cs)
}
