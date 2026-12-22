package cli

import (
	"fmt"
	"strings"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/agentevidence"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// doctorAgents checks the credential boundary for agent actors: a run that a login in
// policy.agents.identities started must hold neither a PERMIT signing credential nor the
// credentials of a target that is not ephemeral, whatever its event. It reads the environment
// for presence only and never puts a value in a check.
func (app *App) doctorAgents(res *run.Result, c ci.CI, cfg *config.Config) {
	a := cfg.Policy.Agents
	if !a.Evidence && (a.Ignore != nil || a.Trailers != nil) {
		res.AddCheck("agent.evidence", run.StatusPass, "warning: policy.agents.ignore and policy.agents.trailers do nothing until policy.agents.evidence is true")
	}
	actor := agentActor(c.Context(), a)
	if actor == "" {
		return
	}
	var held []string
	if v, ok := app.LookupEnv(permit.KeyEnv); ok && v != "" {
		held = append(held, permit.KeyEnv)
	}
	if app.signsWithSigstore(cfg) && app.Getenv(permit.OIDCRequestURLEnv) != "" && app.Getenv(permit.OIDCRequestTokenEnv) != "" {
		held = append(held, "an OIDC token request, which signs with Sigstore")
	}
	for _, g := range app.governedCredentials(cfg) {
		held = append(held, fmt.Sprintf("%s for target %s", strings.Join(g.set, ", "), g.target))
	}
	if len(held) == 0 {
		res.AddCheck("agent.actor", run.StatusPass, fmt.Sprintf("%s is an agent in policy.agents.identities, and its run holds no signing or governed credential", actor))
		return
	}
	msg := fmt.Sprintf("%s started this run and is an agent in policy.agents.identities, and the run holds %s. An agent must not reach a credential that can sign a PERMIT or change a governed target. Keep these in a protected environment whose runs a person starts or approves", actor, strings.Join(held, "; "))
	res.AddCheck("agent.actor", run.StatusFail, msg)
	c.Annotate(ci.Errors, "doctor agent.actor: "+msg)
}

// agentActor returns the login that started this run, or this attempt of it, when it is a
// configured agent identity, and "" otherwise.
func agentActor(c ci.Context, a config.AgentsPolicy) string {
	rules, err := agentevidence.NewRules(a.Identities, nil, []string{})
	if err != nil {
		return ""
	}
	for _, login := range []string{c.TriggeringActor, c.Actor} {
		if rules.IsIdentity(login) {
			return login
		}
	}
	return ""
}
