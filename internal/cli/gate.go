package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/guard"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
	execprovider "github.com/glassops-platform/glassops/internal/providers/exec"
)

// sodRule is the rule whose result fills the PERMIT's separation_of_duties block.
const sodRule = "separation_of_duties"

// evidencePrefix names the checks gate adds when it could not gather a piece of evidence.
const evidencePrefix = "evidence."

// The policy and signing seams gate calls. They are variables so tests can supply stand-ins.
var (
	gateRules  = policy.Default
	gateSigner = permit.NewHMAC
	gateSign   = permit.Sign
	gateWrite  = permit.Write
)

// gateRekorProbe is the read of the Rekor log gate makes after cosign sign-blob failed. Tests
// replace it.
var gateRekorProbe = permit.ProbeRekor

// recordSignOutput puts cosign's masked error output into the result as gate.sign_output when a
// sign failed in cosign, so gate.json shows why. When cosign sign-blob itself failed it also
// reads the Rekor log once and records what it saw as gate.sign_probe, because cosign never
// prints the HTTP status of a failed upload.
func recordSignOutput(ctx context.Context, res *run.Result, err error) {
	if out, ok := permit.CosignOutput(err); ok {
		res.Facts["gate.sign_output"] = out
	}
	var ce *permit.CosignError
	if errors.As(err, &ce) && ce.Subcommand == "sign-blob" {
		res.Facts["gate.sign_probe"] = gateRekorProbe(ctx)
	}
}

type gateOptions struct {
	target     string
	planPath   string
	permitPath string
	noConnect  bool
	// deployCommand is the JSON array of strings given to --deploy-command, the exact argv
	// deploy -- will run for provider exec.
	deployCommand string
	// execCommands are the run texts of pipeline exec steps that may run with a session on the
	// target. The PERMIT binds their sha256, never the text.
	execCommands []string
	// opsPermits are the operations PERMIT files a deploy gate verifies and lists.
	opsPermits []string
	// ops names the operations of an operations PERMIT, from --ops. Empty means a deploy gate.
	ops []string
	// params are the --param values for the operations in ops or read, each
	// <op>.<param>=<value>, or <param>=<value> when one operation is named.
	params []string
	// read names the read operations of a read PERMIT, from --read. With prNumber and prHead
	// it makes a read PERMIT for one pull request, and with defaultBranch for this run on the
	// default branch. prGiven is true when --pr or --pr-head was given at all, even empty.
	read          []string
	prNumber      int
	prHead        string
	prGiven       bool
	defaultBranch bool
}

func newGateCommand(app *App, g *globals) *cobra.Command {
	o := &gateOptions{}
	cmd := &cobra.Command{
		Use:   "gate",
		Short: "Evaluate policy for a deploy and write a signed PERMIT",
		Long: "gate reads the change set, earlier results and the CI context, builds the facts\n" +
			"for one target and runs the policy rules over them. It always writes a signed\n" +
			"PERMIT to .glassops/permit.json, which records allow or deny and every rule result.\n" +
			"It logs in to the target to run the org Id and tier guard unless --no-connect is\n" +
			"set. It exits 1 when policy denies the deploy, and 2 when GLASSOPS_PERMIT_KEY is not\n" +
			"set. When the target's tier has deploy windows, the PERMIT expires when the window\n" +
			"that holds the gate's clock closes. It also expires when the next blackout that\n" +
			"covers the tier begins. Either applies only when it is before the configured TTL.\n" +
			"With provider exec, --deploy-command binds the command deploy -- will run.\n" +
			"--exec-command binds the run text of a pipeline exec step that runs with a\n" +
			"session on the target. Repeat it for each such step.\n" +
			"With --ops it makes an operations PERMIT instead, for the named operations of\n" +
			"glassops.yaml, on one target and with no plan. It requires the run to be on the\n" +
			"default branch, the tree to be the commit, and each operation to be declared there.\n" +
			"It runs the blackout rule, and the window rule when policy.operations.window\n" +
			"is true. --param gives a value to an operation whose run is a list with params.\n" +
			"Each value is checked against its limits before any rule runs, and the PERMIT\n" +
			"records it, so the operation runs with exactly that value.\n" +
			"With --read, --pr and --pr-head it makes a read PERMIT for read operations and one pull\n" +
			"request. It needs Sigstore signing. It logs in with the read operation's read-only\n" +
			"login and its inspector, proves the login is read only, checks the pull request and\n" +
			"the API reserve, and binds the data params the pull request's job produced.\n" +
			"With --read and --default-branch the read PERMIT is for this run on the default branch\n" +
			"instead. Each operation needs schedule_ok: true, and a push, a schedule or\n" +
			"workflow_dispatch must have started the run. Only this run can use the PERMIT.\n" +
			"The deploy PERMIT records the test level for the target's tier, the tier's first\n" +
			"salesforce.test_level or the level --test-level picks from its list, and deploy and\n" +
			"verify use that level. A validation binds only at the same level.\n" +
			"When the plan is empty, the target has a deployed tag, policy files changed since it\n" +
			"and policy.prior_policy applies, gate makes a policy PERMIT instead. It authorizes\n" +
			"only moving the deployed tag, runs window, blackout and separation_of_duties under\n" +
			"both policies, and the deployed tag's commit must be an ancestor of this commit.\n" +
			"With policy.agents.evidence, gate also reads the change's commits and pull requests\n" +
			"for coding agents and records what it finds. That never changes the verdict.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			o.prGiven = cmd.Flags().Changed("pr") || cmd.Flags().Changed("pr-head")
			return app.gate(cmd.Context(), g, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.target, "target", "", "target name from glassops.yaml (required)")
	f.StringVar(&o.planPath, "plan", "", "change set file (default <dir>/.glassops/plan.json)")
	f.StringVar(&o.permitPath, "permit", "", "where the PERMIT is written (default <dir>/.glassops/permit.json)")
	f.BoolVar(&o.noConnect, "no-connect", false, "do not log in to the target, and use its configured Id")
	f.StringVar(&o.deployCommand, "deploy-command", "", `provider exec only: the command deploy -- will run, as a JSON array of strings such as '["./deploy.sh","--prod"]'. The PERMIT binds its sha256, never the text`)
	f.StringArrayVar(&o.execCommands, "exec-command", nil, "the run text of a pipeline exec step that may run with a session on the target, exactly as written. Repeat for each step. The PERMIT binds its sha256, never the text")
	f.StringSliceVar(&o.ops, "ops", nil, "operation names from glassops.yaml, comma separated, to make an operations PERMIT with no plan")
	f.StringSliceVar(&o.read, "read", nil, "read operation names from glassops.yaml, comma separated, to make a read PERMIT. Needs --pr and --pr-head for a pull request, or --default-branch")
	f.BoolVar(&o.defaultBranch, "default-branch", false, "with --read, make the PERMIT for this run on the default branch and not for a pull request. Each operation needs schedule_ok: true, and a push, a schedule or workflow_dispatch must have started the run")
	f.IntVar(&o.prNumber, "pr", 0, "with --read, the number of the pull request the reads are for")
	f.StringVar(&o.prHead, "pr-head", "", "with --read, the head commit of that pull request. The PERMIT is made only when the pull request is still at this commit")
	f.StringArrayVar(&o.opsPermits, "ops-permit", nil, "an operations PERMIT file that gate --ops wrote earlier in the run. Repeat for each. Each is verified and the deploy PERMIT lists its Id, and a missing or failing one denies")
	f.StringArrayVar(&o.params, "param", nil, "with --ops or --read, a value for an operation param, as <operation>.<param>=<value>, or <param>=<value> when --ops names one operation. Repeat for each param. The PERMIT records the value")
	return cmd
}

// gateRun is the state one gate run builds up.
type gateRun struct {
	app  *App
	cfg  *config.Config
	proj *project
	doc  *facts.Document
	// evidence holds a failing check for each piece of evidence gate could not gather because
	// of a tool or infrastructure error. Any one of them denies the PERMIT and makes the step
	// exit 2.
	evidence []policy.Result
	// validate is the validate result resultFacts read, or nil when there is none.
	validate *run.Result
	// notes are checks gate adds that never deny, such as policy.history.
	notes []policy.Result
	// priorView is the prior policy view when the policy at the deployed tag is evaluated.
	priorView *config.Config
	// policyMove is true when this gate issues a policy PERMIT, for a change that moves no
	// metadata, instead of a deploy PERMIT.
	policyMove bool
	// testLevel is the test level this PERMIT binds, and a validation binds only at that level.
	testLevel string
}

func (r *gateRun) evidenceFail(name, detail string) {
	r.evidence = append(r.evidence, policy.Result{Rule: evidencePrefix + name, Outcome: policy.Fail, Detail: detail})
}

// gate builds the facts for one target, evaluates the rules and writes a signed PERMIT. A
// missing key, plan or target stops it with exit 2 before any PERMIT is written. Every later
// problem still produces a signed PERMIT, one that denies.
func (app *App) gate(ctx context.Context, g *globals, o *gateOptions) error {
	c, err := app.detectCI(g)
	if err != nil {
		return &exitcode.ExitError{Code: exitcode.Error, Err: err}
	}
	proj, err := app.loadProject(g)
	if err != nil {
		return err
	}
	// loadProject keeps only the config, and the PERMIT needs the hash of the file itself.
	loaded, err := config.Load(g.dir, g.configPath, proj.provider.Name())
	if err != nil {
		return &exitcode.ExitError{Code: exitcode.Error, Err: err}
	}
	cfg := loaded.Config
	rememberProjectDir(cfg, g.dir)
	if len(o.opsPermits) > 0 && (len(o.ops) > 0 || len(o.read) > 0) {
		return &exitcode.ExitError{Code: exitcode.Error, Err: errors.New("--ops-permit belongs to the deploy gate, not to --ops or --read")}
	}
	if len(o.ops) > 0 && len(o.read) > 0 {
		return &exitcode.ExitError{Code: exitcode.Error, Err: errors.New("--ops and --read make different PERMITs, so give only one")}
	}
	if len(o.read) > 0 {
		return app.gateRead(ctx, g, o, c, proj, loaded)
	}
	if o.prNumber != 0 || o.prHead != "" {
		return &exitcode.ExitError{Code: exitcode.Error, Err: errors.New("--pr and --pr-head belong to --read")}
	}
	if o.defaultBranch {
		return &exitcode.ExitError{Code: exitcode.Error, Err: errors.New("--default-branch belongs to --read")}
	}
	if len(o.ops) > 0 {
		return app.gateOps(ctx, g, o, c, proj, loaded)
	}
	if len(o.params) > 0 {
		return &exitcode.ExitError{Code: exitcode.Error, Err: errors.New(gateParamDetail)}
	}
	if o.target == "" {
		return &exitcode.ExitError{Code: exitcode.Error, Err: errors.New("gate needs --target, or --ops or --read to make a PERMIT with no plan")}
	}

	res := run.New("gate", app.Now)
	res.Provider = proj.provider.Name()
	res.Target = o.target

	planPath := o.planPath
	if planPath == "" {
		planPath = filepath.Join(g.dir, ".glassops", "plan.json")
	}
	permitPath := o.permitPath
	if permitPath == "" {
		permitPath = filepath.Join(g.dir, ".glassops", "permit.json")
	}

	// A PERMIT left by an earlier run must never stand in for this one, whatever happens next.
	if err := os.Remove(permitPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		res.AddCheck("permit", run.StatusError, fmt.Sprintf("remove the earlier PERMIT: %v", err))
		return app.finish(res, c, g)
	}

	commandSHA, err := gateDeployCommand(proj.provider, o.deployCommand)
	if err != nil {
		res.AddCheck("deploy_command", run.StatusError, err.Error())
		return app.finish(res, c, g)
	}
	for _, ec := range o.execCommands {
		if strings.TrimSpace(ec) == "" {
			res.AddCheck("exec_command", run.StatusError, "--exec-command names no command")
			return app.finish(res, c, g)
		}
	}
	execSHAs := permit.ExecCommandDigests(o.execCommands)

	signer, err := permit.SignerFor(cfg, permit.Keys{
		HMACKey: func() ([]byte, error) { return gateHMACKey(app.Getenv(permit.KeyEnv)) },
		NewHMAC: gateSigner,
	})
	if err != nil {
		res.AddCheck("permit.key", run.StatusError, err.Error())
		return app.finish(res, c, g)
	}
	cs, err := providers.ReadChangeSet(planPath)
	if err != nil {
		res.AddCheck("plan", run.StatusError, err.Error())
		return app.finish(res, c, g)
	}
	t, err := app.target(cfg, o.target)
	if err != nil {
		res.AddCheck("target", run.StatusError, err.Error())
		return app.finish(res, c, g)
	}
	res.Facts["target.source"] = targetSource(t)
	// The chosen test level must be one the tier lists, and this is checked before any login.
	pick, err := pickLevel(settingSalesforceLevel, cfg.Salesforce.TestLevel, t.Tier, app.chosenTestLevel(g))
	if err != nil {
		res.AddCheck("test_level", run.StatusError, err.Error())
		return app.finish(res, c, g)
	}

	gr := &gateRun{app: app, cfg: cfg, proj: proj, doc: facts.New(), testLevel: pick.Level}
	// A Rego rule reads this to tell a deploy PERMIT from an operations PERMIT.
	gr.doc.Set(factPermitKind, permit.KindDeploy)
	if pick.Level != "" {
		gr.doc.Set(factPermitTestLevel, pick.Level)
		gr.doc.Set(factPermitTestLevelSource, pick.Source)
		res.Facts["gate.test_level"] = pick.Level
		res.Facts["gate.test_level_source"] = pick.Source
	}
	cictx := c.Context()
	if cictx.SHA == "" {
		gr.evidenceFail("commit", "the CI reported no commit, so the PERMIT cannot be bound to one")
	}
	if cs.SHA256 == "" {
		gr.evidenceFail("plan", "the change set has no plan_sha256, so the PERMIT cannot be bound to it")
	} else if err := providers.CheckDigest(g.dir, cs); err != nil {
		// The PERMIT names the plan by its hash, so plan files edited after plan must never be
		// signed for.
		gr.evidenceFail("plan.digest", err.Error())
	}

	// Earlier results go in first, then the plan. Neither may set a fact gate owns (target,
	// change, ci), and gate sets those after both.
	validated, bound := gr.resultFacts(g, t, cs)
	gr.doc.Merge("", facts.FromChangeSet(cs).Facts)
	tgt, guardCheck, guardSess := gr.targetFactsKeep(ctx, t, o.noConnect)
	connected := guardSess != nil
	agentChecks := gr.gateAgents(ctx, g, o.target, cs, guardSess)
	if guardSess != nil {
		_ = guardSess.Close()
	}
	// Design 7a: an ephemeral target gets an automatic PERMIT with only the org Id guard
	// applied. The tier decides (D29-2): a target of any other tier runs every rule of its
	// tier, even when it points at a scratch org. The org kind stays in target.kind. The guard
	// refuses a tier ephemeral target that is not a scratch org, and the kind is checked here
	// too, so the PERMIT is issued only when the guard really ran and passed.
	ephemeral := connected && tgt.Tier == guard.TierEphemeral && tgt.Kind == string(providers.KindScratch)
	// The policy facts and the prior policy come before the ci facts, because the label
	// evidence covers the labels of both policies. policyFacts reads no ci fact.
	var prior *priorState
	var policyMoveCheckResult *policy.Result
	var hist policyHistory
	if !ephemeral {
		hist = gr.policyFacts(policyInput{
			dir: g.dir, target: o.target, commit: cictx.SHA, ci: c,
			configRel: configRelPath(g.dir, loaded.Path),
		})
		prior = gr.preparePrior(policyInput{dir: g.dir, configRel: configRelPath(g.dir, loaded.Path)}, hist)
		defer prior.cleanup()
		prior.record(res)
		if policyMoveApplies(cs, ephemeral, hist, prior) {
			// An empty plan that changes policy files, judged by the policy at the tag as well,
			// gets a PERMIT that moves the tag and nothing else. Rego sees the kind.
			gr.policyMove = true
			gr.doc.Set(factPermitKind, permit.KindPolicy)
			res.Facts["gate.kind"] = permit.KindPolicy
			ch := gr.policyMoveResult(g.dir, hist.base, cictx.SHA)
			policyMoveCheckResult = &ch
			validated = nil
			bound = policy.Result{Rule: "validation.bound", Outcome: policy.Skipped, Detail: "a policy PERMIT binds no validation"}
		}
	}
	gr.ciFacts(ctx, cictx, !ephemeral)
	var provenance *permit.Provenance
	if !ephemeral {
		if provenance = gr.agentFacts(ctx, agentInput{dir: g.dir, ci: cictx, hist: hist}); provenance != nil {
			res.Facts["gate.agent_evidence"] = provenance.Evidence
		}
	}

	factsPath := filepath.Join(g.dir, ".glassops", "facts.json")
	if err := facts.Write(factsPath, gr.doc); err != nil {
		gr.evidenceFail("facts", err.Error())
	} else {
		res.Artifacts = append(res.Artifacts, factsPath)
	}

	now := app.Now().UTC()
	expires, capped := permitExpiry(cfg, tgt.Tier, now)
	blackoutCapped := false
	if !ephemeral {
		// The blackout rule does not run for an ephemeral target, so it does not shorten its PERMIT.
		if start, ok := policy.BlackoutStart(cfg, tgt.Tier, now); ok && start.Before(expires) {
			expires, capped, blackoutCapped = start.UTC(), false, true
		}
		if prior != nil && prior.mode == priorEvaluated {
			expires, capped, blackoutCapped = priorExpiry(prior.view, tgt.Tier, now, expires, capped, blackoutCapped)
		}
	}
	var policyErr error
	// validation.bound only says whether deploy may quick deploy. It never denies.
	checks := []policy.Result{guardCheck, bound}
	allow := guardCheck.Outcome != policy.Fail
	if ephemeral {
		checks = append(checks, policy.Result{
			Rule:    "ephemeral",
			Outcome: policy.Pass,
			Detail:  "ephemeral target, automatic PERMIT with only the org Id guard applied",
		})
	} else {
		rules := gr.rules()
		if len(rules) == 0 {
			// An empty rule set would allow everything, so it is a defect, never a pass.
			gr.evidenceFail("policy", "no policy rules are loaded")
		}
		// The Go rules always run first. Rego, when configured, can only add results, and an
		// evaluator that cannot decide denies and makes gate exit 2.
		in := policy.Input{Facts: gr.doc, Config: cfg, Now: now}
		ok, results, err := policy.EvaluateAll(ctx, policy.Evaluators(rules, cfg), in)
		allow = allow && ok
		checks = append(checks, results...)
		policyErr = err
		vp := gr.validatePassed(t, cs)
		checks = append(checks, vp)
		if vp.Outcome.Denies() {
			allow = false
		}
		if policyMoveCheckResult != nil {
			checks = append(checks, *policyMoveCheckResult)
			if policyMoveCheckResult.Outcome.Denies() {
				allow = false
			}
		}
		if prior != nil && prior.mode == priorEvaluated {
			pallow, pchecks, perr := gr.evalPrior(ctx, prior, g.dir, cictx.SHA, t, cs, now)
			allow = allow && pallow
			checks = append(checks, pchecks...)
			policyErr = errors.Join(policyErr, perr)
		}
	}
	// The agent checks bind the plan's agent releases to the target. They run on every tier,
	// ephemeral included, because they guard what deploy switches, not a policy.
	for _, ch := range agentChecks {
		checks = append(checks, ch)
		if ch.Outcome.Denies() {
			allow = false
		}
	}
	var opsRefs []permit.OpsPermitRef
	if len(o.opsPermits) > 0 {
		refs, check := gr.linkOpsPermits(c, o.opsPermits, cictx.SHA, loaded.SHA256(), expires)
		checks = append(checks, check)
		if check.Outcome.Denies() {
			allow = false
		} else {
			opsRefs = refs
		}
	}
	checks = append(checks, gr.notes...)
	if len(gr.evidence) > 0 {
		allow = false
		checks = append(checks, gr.evidence...)
	}

	p := permit.Permit{
		Schema:       permit.Schema,
		ID:           newPermitID(),
		Allow:        allow,
		IssuedAt:     now,
		ExpiresAt:    expires,
		Target:       tgt,
		Commit:       cictx.SHA,
		PlanSHA256:   cs.SHA256,
		ConfigSHA256: loaded.SHA256(),
		// The PERMIT binds how the plan files are used too, such as which are destructive.
		ChangeSetSHA256:     permit.ChangeSetDigest(cs),
		DeployCommandSHA256: commandSHA,
		ExecCommandsSHA256:  execSHAs,
		Kind:                gr.permitKind(),
		Validation:          validated,
		ValidateResult:      gr.validateResult(t, cs),
		TestLevel:           pick.Level,
		OpsPermits:          opsRefs,
		Agents:              cs.Agents,
		Provenance:          provenance,
		Checks:              checks,
	}
	if gr.policyMove {
		p.ValidateResult = nil
	}
	if p.ID == "" {
		res.AddCheck("permit", run.StatusError, "could not generate a PERMIT Id")
		return app.finish(res, c, g)
	}
	if ephemeral {
		p.SeparationOfDuties = &permit.SoD{Mode: "not_applicable"}
	} else {
		p.SeparationOfDuties = sodBlock(checks, gr.doc)
	}

	for _, ch := range checks {
		addPolicyCheck(res, ch)
	}
	if err := app.signPermit(ctx, res, &p, signer, cfg.Policy.Permit.SignWaitDuration()); err != nil {
		res.AddCheck("permit", run.StatusError, fmt.Sprintf("sign: %v", err))
		return app.finish(res, c, g)
	}
	if err := gateWrite(permitPath, p); err != nil {
		res.AddCheck("permit", run.StatusError, fmt.Sprintf("write: %v", err))
		return app.finish(res, c, g)
	}
	res.Artifacts = append(res.Artifacts, permitPath)
	res.Facts["gate.allow"] = allow
	res.Facts["gate.ephemeral"] = ephemeral
	res.Facts["gate.permit_id"] = p.ID
	res.Facts["gate.expires_at"] = p.ExpiresAt.Format(time.RFC3339)
	res.Facts["gate.expires_at_window_end"] = capped
	res.Facts["gate.expires_at_blackout_start"] = blackoutCapped
	if commandSHA != "" {
		res.Facts["gate.deploy_command_sha256"] = commandSHA
	}
	if len(execSHAs) > 0 {
		res.Facts["gate.exec_commands_sha256"] = execSHAs
	}
	if len(opsRefs) > 0 {
		ids := make([]string, 0, len(opsRefs))
		for _, r := range opsRefs {
			ids = append(ids, r.ID)
		}
		res.Facts["gate.ops_permits"] = ids
	}
	verdict := "deny"
	if allow {
		verdict = "allow"
	}
	expiry := p.ExpiresAt.Format(time.RFC3339)
	if capped {
		expiry += ", when the deploy window closes"
	} else if blackoutCapped {
		expiry += ", when a blackout starts"
	}
	res.AddCheck("permit", run.StatusPass, fmt.Sprintf("%s, signed, written to %s, expires %s", verdict, permitPath, expiry))
	if !allow {
		res.Degrade(run.StatusFail)
	}
	if policyErr != nil {
		// The PERMIT is written as a deny, and the step is an error because policy could not
		// be evaluated.
		res.AddCheck("policy.evaluate", run.StatusError, policyErr.Error())
	}
	return app.finish(res, c, g)
}

// gateHMACKey reads the key from GLASSOPS_PERMIT_KEY with permit.ParseKey, so gate accepts
// exactly the keys permit verify accepts. No error includes the value.
func gateHMACKey(value string) ([]byte, error) {
	if strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("%s is not set, so no PERMIT can be signed", permit.KeyEnv)
	}
	key, err := permit.ParseKey(value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", permit.KeyEnv, err)
	}
	return key, nil
}

// permitExpiry is when a PERMIT issued at now expires: after the configured TTL, or when the
// deploy window for tier that holds now closes, whichever is first. capped says the window
// end was used. A tier with no windows, or a clock outside them, keeps the TTL, because the
// window rule then decides, and an unusable window fails that rule.
func permitExpiry(cfg *config.Config, tier string, now time.Time) (time.Time, bool) {
	expires := now.Add(cfg.Policy.TTL())
	end, inside, err := policy.WindowEnd(cfg, tier, now)
	if err == nil && inside && end.Before(expires) {
		return end.UTC(), true
	}
	return expires, false
}

// gateDeployCommand parses --deploy-command and returns the sha256 the PERMIT binds it by, or
// "" when the flag is not set. The value must be a JSON array of at least one string, and the
// provider must take a deploy command, which is provider exec.
func gateDeployCommand(p providers.Provider, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if _, ok := p.(deployOverrider); !ok {
		return "", fmt.Errorf("--deploy-command needs provider exec, and this project uses %s", p.Name())
	}
	argv, err := parseDeployCommand(value)
	if err != nil {
		return "", err
	}
	return permit.DeployCommandDigest(argv), nil
}

// parseDeployCommand reads a JSON array of strings with at least one element and nothing
// after it. The error never repeats the value.
func parseDeployCommand(value string) ([]string, error) {
	dec := json.NewDecoder(strings.NewReader(value))
	var argv []string
	if err := dec.Decode(&argv); err != nil || dec.More() {
		return nil, errors.New(`--deploy-command must be a JSON array of strings, such as '["./deploy.sh","--prod"]'`)
	}
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("--deploy-command names no command")
	}
	return argv, nil
}

// newPermitID returns 16 random bytes in hex, or "" when the system has no randomness.
func newPermitID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// stepResults are the step results gate reads facts from, in order. plan and validate may
// carry the provider's facts too. analyze, test and check carry only their own prefix, so a
// later file cannot change a provider fact validate recorded.
var stepResults = []string{"plan", "validate", "analyze", "test", "check"}

// resultFacts merges the facts from the results of plan, validate, analyze, test and check
// when they exist. It returns the validation the PERMIT binds to, or nil, and the
// validation.bound check that says which and why. A result that exists but cannot be read is
// an evidence failure. A test result for another target is not read, and gate records it in
// gate.ignored_results.
func (r *gateRun) resultFacts(g *globals, t providers.Target, cs providers.ChangeSet) (*permit.Validation, policy.Result) {
	bound := policy.Result{Rule: "validation.bound", Outcome: policy.Skipped, Detail: "no validate result, so deploy runs a full deploy"}
	var validated *permit.Validation
	var ignored []string
	defer func() {
		if len(ignored) > 0 {
			r.doc.Set("gate.ignored_results", ignored)
		}
	}()
	for _, step := range stepResults {
		rr, ok, err := readResult(filepath.Join(g.results(), step+".json"))
		if err != nil {
			r.evidenceFail("results."+step, err.Error())
			if step == "validate" {
				bound.Detail = "the validate result cannot be read, so deploy runs a full deploy"
			}
			continue
		}
		if !ok {
			continue
		}
		// Only the allowlisted step and provider facts are copied. The result files are not
		// signed, so a ci., target. or change. fact in one would speak for gate.
		prefixes := facts.ResultPrefixes(r.proj.provider.Name())
		if step != "plan" && step != "validate" {
			// Coverage measured in another org says nothing about this target.
			if step == "test" && rr.Target != "" && rr.Target != t.Name {
				ignored = append(ignored, fmt.Sprintf("test: the result is for target %s, not %s", rr.Target, t.Name))
				continue
			}
			prefixes = []string{step + "."}
		}
		r.doc.MergeOnly(prefixes, rr.Facts)
		if step == "validate" {
			r.validate = &rr
			validated, bound = r.validation(rr, t, cs)
		}
	}
	return validated, bound
}

// validatePassed is the validate_passed rule: on a tier it covers, a validate of this plan for
// this target that did not pass denies. A missing validate result, or one for another target or
// plan, says nothing about this deploy, so the rule is skipped. It reads the unsigned result
// file only to deny, never to allow.
func (r *gateRun) validatePassed(t providers.Target, cs providers.ChangeSet) policy.Result {
	return r.validatePassedFor(r.cfg, t, cs)
}

// validatePassedFor is validatePassed with the tiers of cfg, which is the prior view when the
// policy at the deployed tag is evaluated.
func (r *gateRun) validatePassedFor(cfg *config.Config, t providers.Target, cs providers.ChangeSet) policy.Result {
	results := []policy.Result{r.judgeValidate(cfg, t, cs)}
	policy.Annotate(cfg, results)
	return results[0]
}

// skippedValidate is validate_passed for a PERMIT that has no plan to validate.
func skippedValidate(cfg *config.Config, why string) policy.Result {
	return policy.Result{Rule: validateRule, Outcome: policy.Skipped, Detail: why, Decision: policy.Reference(cfg, validateRule)}
}

const validateRule = "validate_passed"

// judgeValidate decides validate_passed.
func (r *gateRun) judgeValidate(cfg *config.Config, t providers.Target, cs providers.ChangeSet) policy.Result {
	const rule = validateRule
	skip := func(why string) policy.Result { return policy.Result{Rule: rule, Outcome: policy.Skipped, Detail: why} }
	if r.policyMove {
		return skip(policyNoMetadata)
	}
	if !slices.Contains(cfg.Policy.Rules.ValidatePassedTiers(), t.Tier) {
		return skip(fmt.Sprintf("policy.rules.validate_passed does not cover tier %s", t.Tier))
	}
	rr := r.validate
	switch {
	case rr == nil:
		return skip("no validate result for this run")
	case rr.Target != t.Name:
		return skip(fmt.Sprintf("the validate result is for target %q, not %q", rr.Target, t.Name))
	}
	planHash, _ := rr.Facts["validate.plan_sha256"].(string)
	if planHash != "" && planHash != cs.SHA256 {
		return skip("the validate result is for a different plan")
	}
	if rr.Status == run.StatusPass {
		return policy.Result{Rule: rule, Outcome: policy.Pass, Detail: fmt.Sprintf("the validate of this plan for %s passed", t.Name)}
	}
	return policy.Result{Rule: rule, Outcome: policy.Fail, Detail: fmt.Sprintf("the validate of this plan for %s is %s, not pass. Fix it and validate again before a deploy", t.Name, rr.Status)}
}

// validateResult describes the validate result gate read in this run for the PERMIT, or nil
// when it read none. It copies identifiers and hashes only. Matches is true when the result is
// for this target and this plan, whatever its status.
func (r *gateRun) validateResult(t providers.Target, cs providers.ChangeSet) *permit.ValidateResult {
	rr := r.validate
	if rr == nil {
		return nil
	}
	prefix := r.proj.provider.Name() + "."
	id, _ := rr.Facts[prefix+"deploy_id"].(string)
	level, _ := rr.Facts["validate.test_level"].(string)
	planHash, _ := rr.Facts["validate.plan_sha256"].(string)
	return &permit.ValidateResult{
		DeployID:   id,
		Status:     string(rr.Status),
		TestLevel:  level,
		Target:     rr.Target,
		PlanSHA256: planHash,
		Matches:    rr.Target == t.Name && planHash != "" && planHash == cs.SHA256,
	}
}

// validation returns the validation a validate result proves for target t and plan cs, or nil
// with the reason. It binds only a passed check-only validate of the same target and the same
// plan and change set, at the test level validate recorded.
func (r *gateRun) validation(rr run.Result, t providers.Target, cs providers.ChangeSet) (*permit.Validation, policy.Result) {
	skip := func(why string) (*permit.Validation, policy.Result) {
		return nil, policy.Result{Rule: "validation.bound", Outcome: policy.Skipped, Detail: why + ", so deploy runs a full deploy"}
	}
	prefix := r.proj.provider.Name() + "."
	id, _ := rr.Facts[prefix+"deploy_id"].(string)
	checkOnly, _ := rr.Facts[prefix+"check_only"].(bool)
	planHash, _ := rr.Facts["validate.plan_sha256"].(string)
	level, _ := rr.Facts["validate.test_level"].(string)
	changeSet, _ := rr.Facts["validate.change_set_sha256"].(string)
	switch {
	case rr.Status != run.StatusPass:
		return skip(fmt.Sprintf("the validate result is %s, not pass", rr.Status))
	case rr.Target != t.Name:
		return skip(fmt.Sprintf("the validate result is for target %q, not %q", rr.Target, t.Name))
	case !checkOnly:
		return skip("the validate result is not a check-only run")
	case id == "":
		return skip("the validate result has no deploy Id")
	case planHash == "":
		return skip("the validate result does not record which plan it validated")
	case planHash != cs.SHA256:
		return skip("the validate result is for a different plan")
	case changeSet == "":
		return skip("the validate result does not record which change set it validated")
	case changeSet != permit.ChangeSetDigest(cs):
		return skip("the validate result is for a different change set")
	case level != r.testLevel:
		return skip(fmt.Sprintf("the validation ran at test level %q and this PERMIT's test level is %q", level, r.testLevel))
	case ranNoTests(rr.Facts[prefix+"tests_total"]):
		// [confirmed] A production org refused to quick deploy a RunRelevantTests validation
		// that ran no tests, with no other deploy in between, and quick deployed one that ran
		// tests. Binding it would only add a refused quick deploy before the full deploy.
		return skip("the validation ran no tests, and the target refuses to quick deploy a validation that ran none")
	}
	return &permit.Validation{DeployID: id, TestLevel: level, Passed: true},
		policy.Result{Rule: "validation.bound", Outcome: policy.Pass, Detail: "check-only validation " + id + " of this plan is bound for a quick deploy"}
}

// ranNoTests reports whether a tests_total fact says that no tests ran. A missing or
// non-numeric fact says nothing, so it is false.
func ranNoTests(v any) bool {
	switch n := v.(type) {
	case float64:
		return n == 0
	case int:
		return n == 0
	}
	return false
}

// readResult reads a result envelope. A missing file is not an error.
func readResult(path string) (run.Result, bool, error) {
	var rr run.Result
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rr, false, nil
	}
	if err != nil {
		return rr, false, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &rr); err != nil {
		return rr, false, fmt.Errorf("parse %s: %w", path, err)
	}
	if rr.Schema != run.Schema {
		return rr, false, fmt.Errorf("%s: schema is %q, want %q", path, rr.Schema, run.Schema)
	}
	return rr, true, nil
}

// targetFacts sets the target.* facts. Unless noConnect is set it logs in and runs the guard,
// and the Id and kind come from what the target reports. It returns the PERMIT target, the
// guard's check, and whether the guard ran and passed.
func (r *gateRun) targetFacts(ctx context.Context, t providers.Target, noConnect bool) (permit.Target, policy.Result, bool) {
	pt, check, sess := r.targetFactsKeep(ctx, t, noConnect)
	if sess != nil {
		_ = sess.Close()
	}
	return pt, check, sess != nil
}

// targetFactsKeep is targetFacts, but it returns the session the guard logged in with, which the
// caller must close, or nil when the guard did not run or did not pass.
func (r *gateRun) targetFactsKeep(ctx context.Context, t providers.Target, noConnect bool) (permit.Target, policy.Result, providers.Session) {
	pt, check, sess, _ := r.targetFactsVia(ctx, t, noConnect, func() (providers.Session, providers.TargetInfo, error) {
		return r.app.connect(ctx, r.proj.provider, t)
	}, "")
	return pt, check, sess
}

// targetFactsVia is targetFactsKeep with the login and guard done by conn, and note added to
// the guard's detail when it passes. It also returns what the target reported, which is empty
// unless the guard passed.
func (r *gateRun) targetFactsVia(ctx context.Context, t providers.Target, noConnect bool, conn func() (providers.Session, providers.TargetInfo, error), note string) (permit.Target, policy.Result, providers.Session, providers.TargetInfo) {
	var got providers.TargetInfo
	pt := permit.Target{Name: t.Name, Tier: t.Tier, ID: t.ID, Kind: configuredKind(t)}
	if pt.Kind != string(providers.KindUnknown) {
		pt.KindSource = permit.KindDeclared
	}
	check := policy.Result{Rule: "guard", Outcome: policy.Skipped, Detail: fmt.Sprintf("--no-connect, so the guard did not run and the configured Id and %s are recorded", declaredKindText(pt.Kind))}
	var kept providers.Session
	if !noConnect {
		s, info, err := conn()
		var mm *guard.MismatchError
		switch {
		case errors.As(err, &mm):
			check = policy.Result{Rule: "guard", Outcome: policy.Fail, Detail: err.Error()}
			r.evidenceFail("target", "the guard refused the target")
		case errors.Is(err, execprovider.ErrNoDescribe):
			// A provider exec target below prod with no exec.describe cannot report its Id,
			// so the configured Id and kind are recorded, as --no-connect does.
			check = policy.Result{Rule: "guard", Outcome: policy.Skipped, Detail: fmt.Sprintf("tier %s: %s, so the configured Id and %s are recorded", t.Tier, execprovider.ErrNoDescribe, declaredKindText(pt.Kind))}
		case err != nil:
			check = policy.Result{Rule: "guard", Outcome: policy.Fail, Detail: "the guard could not run"}
			r.evidenceFail("target", err.Error())
		default:
			kept, got = s, info
			r.doc.Merge(r.proj.provider.Name()+".", info.Facts)
			pt.ID = info.ID
			pt.Kind = string(info.Kind)
			pt.KindSource = ""
			check = policy.Result{Rule: "guard", Outcome: policy.Pass, Detail: fmt.Sprintf("%s %s%s", info.Kind, info.ID, note)}
		}
	}
	r.doc.Set(facts.TargetName, pt.Name)
	r.doc.Set(facts.TargetTier, pt.Tier)
	r.doc.Set(facts.TargetID, pt.ID)
	r.doc.Set(facts.TargetKind, pt.Kind)
	if pt.KindSource != "" {
		r.doc.Set(facts.TargetKindSource, pt.KindSource)
	}
	return pt, check, kept, got
}

// configuredKind is the kind the guard requires for a target: its tier's rule, or else the
// kind its config declares, or unknown when neither says. It is the kind --no-connect records.
func configuredKind(t providers.Target) string {
	if k, ok := guard.RequiredKind(t); ok {
		return string(k)
	}
	return string(providers.KindUnknown)
}

// declaredKindText names the kind gate records without logging in, for the guard's detail.
func declaredKindText(kind string) string {
	if kind == string(providers.KindUnknown) {
		return "kind unknown (no tier rule and no targets.<name>.kind)"
	}
	return "declared kind " + kind
}

// ciFacts sets the ci.* facts from the CI context and, when useAPI is set and the CI gave a
// token, from the GitHub API. A fact nobody reported stays absent, so a rule that needs it
// fails.
func (r *gateRun) ciFacts(ctx context.Context, c ci.Context, useAPI bool) {
	set := func(key, v string) {
		if v != "" {
			r.doc.Set(key, v)
		}
	}
	set(facts.CIRepo, c.Repo)
	set(facts.CICommit, c.SHA)
	set(facts.CIRef, c.Ref)
	set(facts.CIEvent, c.Event)
	// On a push this is GITHUB_ACTOR, the pusher or merger.
	set(facts.CIActor, c.Actor)

	prNumber, author, labels := c.PRNumber, c.PRAuthor, c.Labels
	labelsKnown := len(c.Labels) > 0
	approvals := append([]facts.Approval(nil), c.Approvals...)
	approvalsKnown := len(c.Approvals) > 0

	var api *ci.GitHubAPI
	if useAPI && c.Token != "" && c.Repo != "" {
		api = ci.NewGitHubAPI(r.app.Getenv("GITHUB_API_URL"), c.Token, nil)
	}
	if api != nil {
		switch {
		case prNumber != "":
			// A pull request event: GITHUB_SHA is the test merge commit, so read the pull
			// request itself.
			n, err := strconv.Atoi(prNumber)
			if err != nil {
				r.evidenceFail("ci.pull_request", fmt.Sprintf("pull request number %q is not a number", prNumber))
				break
			}
			a, l, err := api.Pull(ctx, c.Repo, n)
			if err != nil {
				r.evidenceFail("ci.pull_request", err.Error())
				break
			}
			if author == "" {
				author = a
			}
			if !labelsKnown {
				labels, labelsKnown = l, true
			}
		case c.SHA != "":
			// A push: find the pull request the commit was merged from.
			n, a, l, err := api.PullForCommit(ctx, c.Repo, c.SHA)
			switch {
			case err != nil:
				r.evidenceFail("ci.pull_request", err.Error())
			case n != 0:
				prNumber = strconv.Itoa(n)
				if author == "" {
					author = a
				}
				if !labelsKnown {
					labels, labelsKnown = l, true
				}
			}
		}
		if c.RunID != "" {
			got, err := api.RunApprovals(ctx, c.Repo, c.RunID)
			if err != nil {
				r.evidenceFail("ci.approvals", err.Error())
			} else {
				approvals = append(approvals, got...)
				approvalsKnown = true
			}
		}
	}

	set(facts.CIPRNumber, prNumber)
	set(facts.CIPRAuthor, author)
	if labelsKnown {
		r.doc.Set(facts.CILabels, labels)
		if got := r.labelEvidence(ctx, api, c.Repo, prNumber, labels); len(got) > 0 {
			approvals = append(approvals, got...)
			approvalsKnown = true
		}
	}
	if approvalsKnown {
		r.doc.Set(facts.CIApprovals, approvals)
	}
}

// sodBlock builds the PERMIT's separation_of_duties record from the rule's result.
func sodBlock(checks []policy.Result, doc *facts.Document) *permit.SoD {
	author, _ := doc.String(facts.CIPRAuthor)
	deployer, _ := doc.String(facts.CIActor)
	s := &permit.SoD{Mode: "not_applicable", Author: author, Deployer: deployer}
	for _, ch := range checks {
		if ch.Rule != sodRule {
			continue
		}
		switch ch.Outcome {
		case policy.WaivedByConfig:
			s.Mode = "waived_by_config"
		case policy.SatisfiedByApproval:
			s.Mode = "satisfied_by_approval"
			s.Mechanism = ch.Mechanism
			s.Approver = ch.Approver
		case policy.Pass, policy.Fail:
			s.Mode = "enforced"
		}
		return s
	}
	return s
}

// addPolicyCheck records a PERMIT check in the gate result, with its decision reference.
func addPolicyCheck(res *run.Result, ch policy.Result) {
	res.AddCheck(ch.Rule, ruleStatus(ch), ch.Detail)
	res.Checks[len(res.Checks)-1].Decision = ch.Decision
}

// ruleStatus maps a rule outcome to a result check status. An evidence failure is an error,
// because a tool or infrastructure problem stopped gate from seeing the evidence. Any outcome
// that denies, including one gate does not know, is a fail, as it is in the PERMIT.
func ruleStatus(r policy.Result) run.Status {
	switch {
	case r.Outcome.Denies():
		if strings.HasPrefix(r.Rule, evidencePrefix) {
			return run.StatusError
		}
		return run.StatusFail
	case r.Outcome == policy.Skipped:
		return run.StatusSkipped
	default:
		return run.StatusPass
	}
}
