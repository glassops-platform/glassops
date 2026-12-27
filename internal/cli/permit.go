package cli

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

type permitVerifyOptions struct {
	target     string
	permitPath string
	planPath   string
	// deployCommand is the JSON array given to --deploy-command, as gate takes it.
	deployCommand string
	// pr is the pull request number a read PERMIT must be for. Zero means any.
	pr int
	// defaultBranch requires a read PERMIT made for the default branch.
	defaultBranch bool
}

func newPermitCommand(app *App, g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "permit",
		Short: "Work with PERMITs",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newPermitVerifyCommand(app, g))
	return cmd
}

func newPermitVerifyCommand(app *App, g *globals) *cobra.Command {
	o := &permitVerifyOptions{}
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check that a PERMIT allows this deploy, operation or read",
		Long: "permit verify checks the PERMIT's signature and that it allows a deploy of this\n" +
			"plan, at this commit, with this config, to this target, before it expires. It\n" +
			"exits 0 when the PERMIT holds and 1 when it does not, so any deploy tool can honour\n" +
			"a PERMIT. It exits 2 when GLASSOPS_PERMIT_KEY is not set or usable, or when the\n" +
			"PERMIT, the plan or the config cannot be read. It needs the key and never logs in\n" +
			"to the target. With --deploy-command, which takes the same JSON array gate does, it\n" +
			"also checks that the PERMIT binds that command, and it fails when the PERMIT binds a\n" +
			"different command or none. Without the flag the command is not checked.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.permitVerify(g, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.target, "target", "", "target name from glassops.yaml (required)")
	f.StringVar(&o.permitPath, "permit", "", "PERMIT file (default <dir>/.glassops/permit.json)")
	f.StringVar(&o.planPath, "plan", "", "change set file (default <dir>/.glassops/plan.json)")
	f.StringVar(&o.deployCommand, "deploy-command", "", `provider exec only: the command deploy -- is about to run, as a JSON array of strings, as gate takes it. The PERMIT must bind exactly this command`)
	f.IntVar(&o.pr, "pr", 0, "a read PERMIT only: require the PERMIT to be for this pull request number")
	f.BoolVar(&o.defaultBranch, "default-branch", false, "a read PERMIT only: require the PERMIT to be for the default branch and made in this GitHub Actions run")
	_ = cmd.MarkFlagRequired("target")
	return cmd
}

// permitVerify checks the PERMIT against what this run would deploy. A PERMIT that is not
// valid is a fail (exit 1). Anything that stops the check from running, such as a missing
// key or file, is an error (exit 2). Missing evidence never passes.
func (app *App) permitVerify(g *globals, o *permitVerifyOptions) error {
	c, err := app.detectCI(g)
	if err != nil {
		return err
	}
	res := run.New("permit-verify", app.Now)
	res.Target = o.target
	stop := func(check string, err error) error {
		res.AddCheck(check, run.StatusError, err.Error())
		return app.finish(res, c, g)
	}

	// The verifier comes first, so a missing key is reported before anything else is read.
	// policy.permit.signing picks it. A config that does not load means hmac here, and its
	// error is reported below.
	signer, err := permit.VerifierFor(app.peekConfig(g), permit.Keys{HMACKey: func() ([]byte, error) {
		keyText, ok := app.LookupEnv(permit.KeyEnv)
		if !ok || keyText == "" {
			return nil, fmt.Errorf("%s is not set", permit.KeyEnv)
		}
		return permit.ParseKey(keyText)
	}})
	if err != nil {
		return stop("key", err)
	}
	if ki, ok := signer.(permit.KeyIdentifier); ok {
		res.Facts["permit.key_id"] = ki.KeyID()
	}

	proj, err := app.loadProject(g)
	if err != nil {
		return stop("config", err)
	}
	res.Provider = proj.provider.Name()
	loaded, err := config.Load(g.dir, g.configPath, proj.cfg.Provider)
	if err != nil {
		return stop("config", err)
	}
	t, err := app.target(proj.cfg, o.target)
	if err != nil {
		return stop("target", err)
	}

	if o.defaultBranch {
		if o.pr != 0 {
			return stop("default_branch", errors.New("--default-branch and --pr ask for different read PERMITs, so give only one"))
		}
		if peek, perr := permit.Read(permitPathOf(g, o.permitPath)); perr == nil && peek.KindOf() != permit.KindRead {
			return stop("default_branch", errors.New("--default-branch applies to a read PERMIT, and this PERMIT is not one"))
		}
	}

	// An operations PERMIT binds no plan, so it has its own check, which reads none.
	if peek, perr := permit.Read(permitPathOf(g, o.permitPath)); perr == nil && peek.KindOf() == permit.KindOperations {
		return app.permitVerifyOps(g, o, res, c, proj, loaded, t, peek, stop)
	}

	// A read PERMIT binds no plan either.
	if peek, perr := permit.Read(permitPathOf(g, o.permitPath)); perr == nil && peek.KindOf() == permit.KindRead {
		return app.permitVerifyRead(g, o, res, c, proj, loaded, t, peek, stop)
	}
	if o.pr != 0 {
		return stop("pr", errors.New("--pr applies to a read PERMIT, and this PERMIT is not one"))
	}

	planPath := o.planPath
	if planPath == "" {
		planPath = filepath.Join(g.dir, ".glassops", "plan.json")
	}
	cs, err := providers.ReadChangeSet(planPath)
	if err != nil {
		return stop("plan", err)
	}
	commit := c.Context().SHA
	if commit == "" {
		return stop("commit", errors.New("the CI gave no commit to check the PERMIT against"))
	}

	permitPath := o.permitPath
	if permitPath == "" {
		permitPath = filepath.Join(g.dir, ".glassops", "permit.json")
	}
	p, err := permit.Read(permitPath)
	switch {
	case errors.Is(err, permit.ErrUnreadable):
		res.AddCheck("permit", run.StatusFail, err.Error())
		return app.finish(res, c, g)
	case err != nil:
		return stop("permit", err)
	}
	res.Facts["permit.id"] = p.ID
	res.Facts["permit.kind"] = p.KindOf()
	res.AddCheck("permit.kind", run.StatusPass, p.KindOf())
	res.Facts["permit.expires_at"] = p.ExpiresAt.UTC()
	if vr := p.ValidateResult; vr != nil {
		// Identifiers only. The signature check below decides whether the record is trusted.
		res.Facts["permit.validate_result.status"] = vr.Status
		res.Facts["permit.validate_result.matches"] = vr.Matches
	}

	if err := providers.CheckDigest(g.dir, cs); err != nil {
		res.AddCheck("plan", run.StatusFail, err.Error())
		return app.finish(res, c, g)
	}

	commandSHA, err := gateDeployCommand(proj.provider, o.deployCommand)
	if err != nil {
		return stop("deploy_command", err)
	}
	canon := proj.provider.CanonicalID
	verify := permit.Verify
	if p.KindOf() == permit.KindPolicy {
		// A policy PERMIT binds the same things, for an empty change set.
		verify = permit.VerifyPolicy
		if !cs.Empty {
			res.AddCheck("permit", run.StatusFail, "this is a policy PERMIT, which authorizes no metadata, and the plan has changes")
			return app.finish(res, c, g)
		}
	}
	err = verify(p, signer, permit.Expect{
		TargetName:   o.target,
		TargetID:     canon(t.ID),
		Commit:       commit,
		PlanSHA256:   cs.SHA256,
		ConfigSHA256: loaded.SHA256(),
		// The change set hash covers which plan files are destructive.
		ChangeSetSHA256:     permit.ChangeSetDigest(cs),
		DeployCommandSHA256: commandSHA,
		Now:                 app.Now(),
		MaxTTL:              proj.cfg.Policy.TTL(),
		CanonicalID:         canon,
	})
	switch {
	case err == nil:
		res.AddCheck("permit", run.StatusPass, fmt.Sprintf("permit %s allows this deploy to %s until %s", p.ID, o.target, p.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")))
	case isPermitRefusal(err):
		res.AddCheck("permit", run.StatusFail, err.Error())
	default:
		return stop("permit", err)
	}
	return app.finish(res, c, g)
}

func isPermitRefusal(err error) bool {
	return errors.Is(err, permit.ErrSignature) || errors.Is(err, permit.ErrDenied) ||
		errors.Is(err, permit.ErrExpired) || errors.Is(err, permit.ErrMismatch) ||
		errors.Is(err, permit.ErrLifetime) || errors.Is(err, permit.ErrKind)
}

// permitKeyWarning reports whether the permit key is present where it should not be: in a
// pull request run. It checks presence only and never reads the value into any output.
func (app *App) permitKeyWarning(event string) (string, bool) {
	if event != "pull_request" && event != "pull_request_target" {
		return "", false
	}
	if v, ok := app.LookupEnv(permit.KeyEnv); !ok || v == "" {
		return "", false
	}
	return permit.KeyEnv + " is set in a " + event + " run. The key should exist only in the protected deploy job, because a pull request run can sign a PERMIT with it", true
}

// peekConfig loads the config only to choose the PERMIT verifier, or returns nil when it does
// not load. The command reports a config error itself where it loads the config for real.
func (app *App) peekConfig(g *globals) *config.Config {
	loaded, err := config.Load(g.dir, g.configPath, "")
	if err != nil {
		return nil
	}
	return loaded.Config
}
