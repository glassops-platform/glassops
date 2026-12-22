package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// isPullRequestEvent reports whether event is a pull request run, where no deploy credential
// should exist.
func isPullRequestEvent(event string) bool {
	return event == "pull_request" || event == "pull_request_target"
}

// doctorPolicyChecks are the checks about where credentials and policy files stand. They read
// the environment for presence only and never put a value in a check or an annotation.
func (app *App) doctorPolicyChecks(res *run.Result, c ci.CI, cfg *config.Config, dir string) {
	event := c.Context().Event
	if cfg == nil {
		return
	}
	if isPullRequestEvent(event) {
		app.doctorCredentials(res, c, cfg)
		if event == "pull_request_target" && app.signsWithSigstore(cfg) &&
			app.Getenv(permit.OIDCRequestURLEnv) != "" && app.Getenv(permit.OIDCRequestTokenEnv) != "" {
			msg := "a pull_request_target job holds an OIDC token request. It runs the workflow from the base branch, so a certificate it gets can carry the base ref that policy.permit.identity pins. Give the job no id-token: write permission, or sign only in a push job"
			res.AddCheck("permit.oidc", run.StatusFail, msg)
			c.Annotate(ci.Errors, "doctor permit.oidc: "+msg)
		}
	}
	app.doctorAgents(res, c, cfg)
	app.doctorTestLevels(res, cfg)
	app.doctorPolicyPaths(res, cfg, dir)
	if event == "push" && (len(cfg.Policy.ProtectedPaths) > 0 || cfg.Policy.PriorPolicy) {
		out, err := app.Run(dir, "git", "rev-parse", "--is-shallow-repository")
		if err == nil && strings.TrimSpace(string(out)) == "true" {
			res.AddCheck("policy.history", run.StatusPass, "warning: this is a shallow clone and policy.protected_paths or policy.prior_policy is set, so a deploy gate here cannot read the history and denies with evidence.policy. Fetch full history, with actions/checkout fetch-depth: 0 and fetch-tags: true")
		}
	}
}

// signsWithSigstore reports whether any kind of PERMIT the config makes is signed with sigstore.
func (app *App) signsWithSigstore(cfg *config.Config) bool {
	if permit.Method(cfg) == config.SigningSigstore || cfg.HasReadOperations() {
		return true
	}
	return len(cfg.Operations) > 0 && cfg.Policy.OperationsSigningMethod() == config.SigningSigstore
}

// doctorCredentials reports, for each target that is not ephemeral, a secret its config names
// that is set in a pull request run. In a pull_request_target run it fails: that job runs with
// the base branch's secrets and may check out code nobody has reviewed. In a pull_request run it
// warns, because a fork gets no secrets and an author on the repository already has write
// access, and the default pr pipeline validates against production from that job. Only variable
// names are reported.
func (app *App) doctorCredentials(res *run.Result, c ci.CI, cfg *config.Config) {
	for _, g := range app.governedCredentials(cfg) {
		name, set := g.target, g.set
		event := c.Context().Event
		if event != "pull_request_target" {
			msg := fmt.Sprintf("%s is set in a %s run, and target %s is not ephemeral. Code in the pull request can read it. Keep it out of pull request jobs where you can", strings.Join(set, ", "), event, name)
			res.AddCheck("credentials."+name, run.StatusPass, "warning: "+msg)
			c.Annotate(ci.Warning, "doctor credentials."+name+": "+msg)
			continue
		}
		msg := fmt.Sprintf("%s is set in a %s run, and target %s is not ephemeral. That job runs with the base branch's secrets and can check out code nobody has reviewed, so it must not hold a credential for a governed org. Keep it in the protected deploy job only", strings.Join(set, ", "), event, name)
		res.AddCheck("credentials."+name, run.StatusFail, msg)
		c.Annotate(ci.Errors, "doctor credentials."+name+": "+msg)
	}
}

// heldCredentials are the secret variables of one target that are set in this run.
type heldCredentials struct {
	target string
	set    []string
}

// governedCredentials lists, by target name, each target that is not ephemeral and has a secret
// its config names set in this run. Only variable names are returned.
func (app *App) governedCredentials(cfg *config.Config) []heldCredentials {
	names := make([]string, 0, len(cfg.Targets))
	for name := range cfg.Targets {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []heldCredentials
	for _, name := range names {
		t := cfg.Targets[name]
		if t.Tier == "ephemeral" {
			continue
		}
		var set []string
		for _, ref := range secretRefs(t) {
			if v, ok := app.LookupEnv(ref); ok && v != "" {
				set = append(set, ref)
			}
		}
		if len(set) > 0 {
			out = append(out, heldCredentials{target: name, set: set})
		}
	}
	return out
}

// secretRefs lists the $VAR names a target's login secrets refer to: key, url and token of the
// default login and of every named login. Names, Ids and instance URLs are not secrets.
func secretRefs(t config.Target) []string {
	only := func(a config.Auth) config.Auth { return config.Auth{Key: a.Key, URL: a.URL, Token: a.Token} }
	probe := config.Target{Auth: only(t.Auth)}
	if len(t.Logins) > 0 {
		probe.Logins = map[string]config.Auth{}
		for n, a := range t.Logins {
			probe.Logins[n] = only(a)
		}
	}
	return config.EnvRefs(&config.Config{Targets: map[string]config.Target{"t": probe}})
}

// doctorPolicyPaths warns about a policy.rego file that is absolute, leaves the project dir or
// is missing, and about a policy.protected_paths entry that matches no tracked file, which
// protects nothing and is probably a typo.
func (app *App) doctorPolicyPaths(res *run.Result, cfg *config.Config, dir string) {
	if !cfg.Policy.Rego.Enabled() && len(cfg.Policy.ProtectedPaths) == 0 {
		return
	}
	var problems []string
	for _, f := range cfg.Policy.Rego.Files {
		if filepath.IsAbs(f) {
			problems = append(problems, fmt.Sprintf("policy.rego.files %q is absolute, so gate cannot read it from git at a commit", f))
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(f))
		if clean == ".." || strings.HasPrefix(clean, "../") {
			problems = append(problems, fmt.Sprintf("policy.rego.files %q leaves the project dir", f))
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			problems = append(problems, fmt.Sprintf("policy.rego.files %q does not exist in the checkout", f))
		}
	}
	if len(cfg.Policy.ProtectedPaths) > 0 {
		out, err := app.Run(dir, "git", "ls-files", "-z")
		if err == nil {
			files := strings.Split(string(out), "\x00")
			for _, e := range cfg.Policy.ProtectedPaths {
				matched := false
				for _, f := range files {
					if f != "" && policy.MatchProtected(e, f) {
						matched = true
						break
					}
				}
				if !matched {
					problems = append(problems, fmt.Sprintf("policy.protected_paths %q matches no tracked file", e))
				}
			}
		}
	}
	if len(problems) > 0 {
		res.AddCheck("policy.paths", run.StatusPass, "warning: "+strings.Join(problems, ". "))
	}
}

// doctorTestLevels reports each tier's allowed test levels and its default, from
// salesforce.test_level and test.level. It is information only and never fails. Nothing is
// reported when neither setting is in the config.
func (app *App) doctorTestLevels(res *run.Result, cfg *config.Config) {
	for _, s := range []struct {
		name   string
		levels map[string]config.LevelList
	}{
		{settingSalesforceLevel, cfg.Salesforce.TestLevel},
		{settingTestLevel, cfg.Test.Level},
	} {
		if len(s.levels) == 0 {
			continue
		}
		tiers := make([]string, 0, len(s.levels))
		for t := range s.levels {
			tiers = append(tiers, t)
		}
		sort.Strings(tiers)
		parts := make([]string, 0, len(tiers))
		for _, t := range tiers {
			parts = append(parts, fmt.Sprintf("%s: %s", t, levelsText(s.levels[t])))
		}
		res.AddCheck("config."+s.name, run.StatusPass, strings.Join(parts, ". ")+". --test-level may choose any listed level for a tier")
	}
}
