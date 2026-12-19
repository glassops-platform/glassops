package cli

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/gitref"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
	execprovider "github.com/glassops-platform/glassops/internal/providers/exec"
)

type planOptions struct {
	from   string
	to     string
	target string
	scope  string
}

func newPlanCommand(app *App, g *globals) *cobra.Command {
	o := &planOptions{}
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Work out what changed between two git refs",
		Long: "plan works out the change set between two git refs and writes the provider's\n" +
			"manifests to .glassops/plan/ and the change set to .glassops/plan.json.\n" +
			"With --from auto, a pull request uses the merge base with its base branch. With\n" +
			"--target, auto uses the git tag glassops/deployed/<target>. A target with no tag has\n" +
			"never been deployed to, so the whole source is planned and a notice says so.\n" +
			"The scope is --scope, else targets.<target>.plan.scope, else\n" +
			"salesforce.delta.enabled, else delta. A full plan reads no git history.\n" +
			"A shallow clone is an error, never an empty plan.\n" +
			"With --target, an empty plan whose changed files since the deployed tag include\n" +
			"policy files is marked policy_only, so a pipeline still runs gate and deploy.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.plan(cmd.Context(), g, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.from, "from", "auto", "base git ref, or auto")
	f.StringVar(&o.to, "to", "auto", "head git ref, or auto (HEAD)")
	f.StringVar(&o.target, "target", "", "target the plan is for, used by --from auto")
	f.StringVar(&o.scope, "scope", "", "full or delta, overrides the config for this run")
	return cmd
}

func (app *App) plan(ctx context.Context, g *globals, o *planOptions) error {
	proj, err := app.loadProject(g)
	if err != nil {
		return err
	}
	c, err := app.detectCI(g)
	if err != nil {
		return &exitcode.ExitError{Code: exitcode.Error, Err: err}
	}
	cfg := proj.cfg
	res := run.New("plan", app.Now)
	res.Provider = proj.provider.Name()

	var branch string
	if o.target != "" {
		// A name only under environments is a target too, as for every other command.
		t, ok := cfg.Targets[o.target]
		if _, isEnv := cfg.Environments[o.target]; !ok && !isEnv {
			return &exitcode.ExitError{Code: exitcode.Error, Err: fmt.Errorf("%w: %s", ErrTargetNotConfigured, o.target)}
		}
		branch = t.Branch
		res.Target = o.target
	}

	// A full scope plans the whole source. Nothing then depends on history, so no ref is
	// resolved and a shallow clone does not matter.
	scope, scopeSource := cfg.PlanScope(o.target)
	switch o.scope {
	case "":
	case config.ScopeFull, config.ScopeDelta:
		scope, scopeSource = o.scope, "--scope"
	default:
		return &exitcode.ExitError{Code: exitcode.Error, Err: fmt.Errorf("--scope is %q, want full or delta", o.scope)}
	}
	res.Facts["plan.scope"] = scope
	res.Facts["plan.scope_source"] = scopeSource
	full := scope == config.ScopeFull
	git := func(dir string, args ...string) (string, error) {
		out, err := app.Run(dir, "git", args...)
		return strings.TrimSpace(string(out)), err
	}

	// First deploy rule: a target with no deployed tag has never received a deploy from
	// glassops, so a delta against its branch would leave out everything already on it. The
	// whole source is planned instead.
	firstDeploy := false
	if !full && o.target != "" && (o.from == "" || o.from == gitref.Auto) {
		_, tagged, err := gitref.LastDeployed(git, g.dir, o.target)
		if err != nil {
			res.AddCheck("refs", run.StatusError, err.Error())
			res.Errors = append(res.Errors, err.Error())
			return app.finish(res, c, g)
		}
		firstDeploy, full = !tagged, !tagged
	}
	res.Facts["plan.first_deploy"] = firstDeploy

	req := providers.PlanRequest{
		Dir:    g.dir,
		Full:   full,
		OutDir: filepath.Join(g.dir, ".glassops", "plan"),
	}
	if firstDeploy {
		if sha, err := git(g.dir, "rev-parse", "HEAD"); err == nil {
			req.To = sha
		}
		tag, _ := gitref.DeployedTag(o.target)
		msg := fmt.Sprintf("target %s has no tag %s, so this is its first deploy and the whole source is planned", o.target, tag)
		res.AddCheck("refs", run.StatusSkipped, msg)
		res.Facts["plan.from_source"] = "first-deploy"
		c.Annotate(ci.Notice, "plan: "+msg)
	} else if full {
		// Best effort, only to record which commit the plan was made at.
		if sha, err := git(g.dir, "rev-parse", "HEAD"); err == nil {
			req.To = sha
		}
		res.AddCheck("refs", run.StatusSkipped, fmt.Sprintf("full plan (%s), history is not used", scopeSource))
	} else {
		refs, err := gitref.Resolve(git, gitref.Options{
			Dir:        g.dir,
			From:       o.from,
			To:         o.to,
			Target:     o.target,
			Branch:     branch,
			BaseBranch: c.Context().BaseRef,
		})
		if err != nil {
			res.AddCheck("refs", run.StatusError, err.Error())
			res.Errors = append(res.Errors, err.Error())
			return app.finish(res, c, g)
		}
		req.From, req.To = refs.From, refs.To
		res.AddCheck("refs", run.StatusPass, fmt.Sprintf("%s..%s (%s)", short(refs.From), short(refs.To), refs.FromSource))
		res.Facts["plan.from_source"] = refs.FromSource
	}

	planPath := filepath.Join(g.dir, ".glassops", "plan.json")
	app.bindWorkspace(proj.provider, g, "", "")
	cs, err := proj.provider.Plan(ctx, req)
	if err != nil {
		res.AddCheck("plan", run.StatusError, err.Error())
		res.Errors = append(res.Errors, err.Error())
		return app.finish(res, c, g)
	}

	if o.target != "" {
		if err := app.planAgents(ctx, proj, c, g, o.target, &cs, res); err != nil {
			res.AddCheck(checkAgentsPlan, run.StatusError, err.Error())
			res.Errors = append(res.Errors, err.Error())
			return app.finish(res, c, g)
		}
	}

	if cs.Empty && o.target != "" && !firstDeploy {
		cs.PolicyOnly = app.planPolicyOnly(g, cfg, o.target, cs, c, res)
		res.Facts["plan.policy_only"] = cs.PolicyOnly
	}

	if err := providers.WriteChangeSet(planPath, cs); err != nil {
		res.AddCheck("plan", run.StatusError, err.Error())
		res.Errors = append(res.Errors, err.Error())
		return app.finish(res, c, g)
	}
	res.Artifacts = append(res.Artifacts, planPath)
	for k, v := range cs.Facts {
		res.Facts[k] = v
	}
	res.Facts["plan.full"] = cs.Full
	res.Facts["plan.from"] = cs.From
	res.Facts["plan.to"] = cs.To
	res.Facts["plan.sha256"] = cs.SHA256
	res.Facts["plan.destructive"] = len(cs.Destructive)

	if cs.Empty {
		res.AddCheck("plan", run.StatusEmpty, "nothing to deploy")
		if res.Status == run.StatusPass {
			res.Status = run.StatusEmpty
		}
	} else {
		res.AddCheck("plan", run.StatusPass, fmt.Sprintf("manifest %s, %d destructive", cs.Manifest, len(cs.Destructive)))
	}
	return app.finish(res, c, g)
}

// workspaceBinder is implemented by providers that run commands of their own, such as exec,
// and need to know the run's dirs and files.
type workspaceBinder interface {
	Bind(execprovider.Workspace)
}

// bindWorkspace tells a provider that runs commands where the project, the results, the plan
// and the PERMIT are, and where the commands' output goes. Empty planPath and permitPath mean
// the default paths. Other providers are left alone.
func (app *App) bindWorkspace(p providers.Provider, g *globals, planPath, permitPath string) {
	if b, ok := p.(workspaceBinder); ok {
		b.Bind(execprovider.Workspace{
			Dir:        g.dir,
			ResultsDir: g.results(),
			PlanPath:   planPath,
			PermitPath: permitPath,
			Stdout:     app.Stdout,
			Stderr:     app.Stderr,
		})
	}
}

// The exec provider finds the project dir of a config loadProject returned, so commands that
// never bind a workspace, such as gate, run exec.describe in the project dir.
func init() {
	execprovider.ProjectDir = func(cfg *config.Config) string {
		if v, ok := projectDirs.Load(cfg); ok {
			if dir, ok := v.(string); ok {
				return dir
			}
		}
		return ""
	}
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// planPolicyOnly reports whether an empty plan for target should still reach gate and deploy,
// and records why not when it cannot tell. It is a hint for the pipeline runner only: gate
// reads the history again and decides for itself. It is true when the target has a deployed tag,
// a file that changed since that tag matches the current config's protected entries, and
// policy.prior_policy is on in the current config or at the tag, because without it gate issues
// no policy PERMIT and the run would only fail on plan_not_empty. Any problem reading git gives
// false, which leaves the plan skipping every later step as it always has.
func (app *App) planPolicyOnly(g *globals, cfg *config.Config, target string, cs providers.ChangeSet, c ci.CI, res *run.Result) bool {
	if cs.Full || len(cs.Destructive) > 0 || len(cs.Agents) > 0 {
		return false
	}
	git := func(dir string, args ...string) (string, error) {
		out, err := app.Run(dir, "git", args...)
		return strings.TrimSpace(string(out)), err
	}
	base, tagged, err := gitref.LastDeployed(git, g.dir, target)
	if err != nil || !tagged {
		return false
	}
	head, err := git(g.dir, "rev-parse", "HEAD")
	if err != nil {
		return false
	}
	prefix, err := gitref.ShowPrefix(git, g.dir)
	if err != nil {
		return false
	}
	changed, err := gitref.ChangedFiles(git, g.dir, base, head)
	if err != nil {
		return false
	}
	configRel := configRelPath(g.dir, g.configFile())
	if len(matchProtected(protectedEntries(cfg, prefix, configRel, g.dir), changed)) == 0 {
		return false
	}
	on := cfg.Policy.PriorPolicy
	if !on && configRel != "" && slices.Contains(changed, path.Join(prefix, configRel)) {
		// The change may turn prior_policy off, and the policy at the tag still judges it.
		data, _, found, rerr := readTagConfig(git, g.dir, base, prefix, configRel)
		switch {
		case rerr != nil:
			// The tag's config cannot be read, so gate decides alone and the plan stays as it was.
		case found:
			if tag, perr := config.Parse([]byte(data)); perr != nil {
				on = tagTurnsPriorOn(data)
			} else {
				on = tag.Policy.PriorPolicy
			}
		}
	}
	if !on {
		return false
	}
	c.Annotate(ci.Notice, "plan: the plan for "+target+" is empty and policy files changed since its deployed tag, so gate and deploy still run")
	return true
}
