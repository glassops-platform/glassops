package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/guard"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// Fact keys gate --ops adds to the facts document. permit.kind is what a Rego rule reads to
// tell an operations PERMIT from a deploy.
const (
	factPermitKind    = "permit.kind"
	factOpsNames      = "ops.names"
	factOpsBranch     = "ops.default_branch"
	factOpsConfigSHA  = "ops.config_commit"
	factOpsLogin      = "ops.login"
	opsNoPlanDetail   = "operations PERMIT, no plan"
	configCommitMech  = "config_commit"
	gateOpsFlagDetail = "--ops makes an operations PERMIT and reads no plan, so it cannot be combined with --plan, --deploy-command or --exec-command"
	gateParamDetail   = "--param gives a value to an operation, so it needs --ops or --read"
)

// opsSkip is a rule that is not part of an operations PERMIT. It records a skipped result so the
// PERMIT shows each rule that did not apply, and why.
type opsSkip struct{ name, detail string }

func (s opsSkip) Name() string { return s.name }
func (s opsSkip) Evaluate(policy.Input) []policy.Result {
	return []policy.Result{{Rule: s.name, Outcome: policy.Skipped, Detail: s.detail}}
}

// opsReviewed is the separation of duties result for operations that are all schedule_ok. The
// reviewed config on the default branch is the approval, so it passes with the commit named.
// Off the default branch the config is not reviewed yet. The default_branch check denies that
// run, and the detail says so rather than claiming the commit is on the default branch.
type opsReviewed struct {
	names    []string
	commit   string
	branch   string
	onBranch bool
	// approval is a person's approval of this run, when one was found. It is evidence only.
	approval *facts.Approval
	// approvalNote says why no approval could be read, when the read failed.
	approvalNote string
}

func (opsReviewed) Name() string { return sodRule }
func (r opsReviewed) Evaluate(policy.Input) []policy.Result {
	ops := strings.Join(r.names, ", ")
	detail := fmt.Sprintf("schedule_ok operations %s: the reviewed config at commit %s on %s is the approval",
		ops, short(r.commit), r.branch)
	if !r.onBranch {
		detail = fmt.Sprintf("schedule_ok operations %s: the config at commit %s is the approval only once it is reviewed on %s, and the default_branch check requires that",
			ops, short(r.commit), r.branch)
	}
	switch {
	case r.approval != nil:
		detail += fmt.Sprintf(". %s also approved this run in environment %s, which is recorded as evidence and was not required",
			r.approval.Approver, r.approval.Environment)
	case r.approvalNote != "":
		detail += ". " + r.approvalNote
	}
	return []policy.Result{{
		Rule:      sodRule,
		Outcome:   policy.Pass,
		Detail:    detail,
		Mechanism: configCommitMech,
	}}
}

// opsRunApproval reads who approved this run in a protected environment, for a run whose
// operations are all schedule_ok. It reads nothing on a scheduled run, which no person
// approves, or without the API. Only an approved environment approval counts, in the
// environment policy.rules.separation_of_duties.approval names when it names one. It returns
// nil when there is none. The approvals it read go into the facts as ci.approvals.
func (r *gateRun) opsRunApproval(ctx context.Context, c ci.Context) (*facts.Approval, error) {
	if c.Event == "schedule" || c.Token == "" || c.Repo == "" || c.RunID == "" {
		return nil, nil
	}
	api := ci.NewGitHubAPI(r.app.Getenv("GITHUB_API_URL"), c.Token, nil)
	got, err := api.RunApprovals(ctx, c.Repo, c.RunID)
	if err != nil {
		return nil, err
	}
	r.doc.Set(facts.CIApprovals, got)
	want := ""
	if sod := r.cfg.Policy.Rules.SeparationOfDuties; sod != nil && sod.Approval != nil {
		want = sod.Approval.Environment
	}
	for _, a := range got {
		if a.Mechanism == "environment" && a.State == "approved" && a.Approver != "" && (want == "" || a.Environment == want) {
			return &a, nil
		}
	}
	return nil, nil
}

// opsRules builds the rules an operations PERMIT runs from the rules gate has: window and
// blackout when their switch is on, and separation of duties unless every operation is
// schedule_ok. The rules that need a plan are recorded as skipped.
func opsRules(cfg *config.Config, all []policy.Rule, reviewed *opsReviewed) []policy.Rule {
	named := func(n string) policy.Rule {
		for _, r := range all {
			if r.Name() == n {
				return r
			}
		}
		return nil
	}
	var rules []policy.Rule
	for _, n := range []string{"plan_not_empty", "coverage_min", "destructive_needs_label", "analyzer_max_severity"} {
		rules = append(rules, opsSkip{n, opsNoPlanDetail})
	}
	p := cfg.Policy.Operations
	for _, sw := range []struct {
		rule string
		on   bool
		key  string
	}{
		{"window", p.ApplyWindow(), "window"},
		{"blackout", p.ApplyBlackout(), "blackout"},
	} {
		if !sw.on {
			rules = append(rules, opsSkip{sw.rule, fmt.Sprintf("policy.operations.%s is off, so the %s rule does not apply to operations", sw.key, sw.rule)})
		} else if r := named(sw.rule); r != nil {
			rules = append(rules, r)
		}
	}
	if reviewed != nil {
		rules = append(rules, reviewed)
	} else if r := named(sodRule); r != nil {
		rules = append(rules, r)
	}
	return rules
}

// gateOps is gate --ops. It issues a PERMIT of kind operations for named operations, with no
// plan. A name that is not declared, operations on different targets or with different logins, a
// tier ephemeral target and a flag that belongs to a plan based gate stop it with exit 2 before any
// PERMIT is written. The guard logs in as the operations' login, and guards a read-only one
// through its inspector. Every later problem, such as a ref that is not the default branch, a
// modified tree, a blackout or a failed guard, still produces a signed PERMIT that denies.
func (app *App) gateOps(ctx context.Context, g *globals, o *gateOptions, c ci.CI, proj *project, loaded *config.Loaded) error {
	cfg := loaded.Config
	rememberProjectDir(cfg, g.dir)

	res := run.New("gate", app.Now)
	res.Provider = proj.provider.Name()
	res.Facts["gate.kind"] = permit.KindOperations
	stop := func(check string, err error) error {
		res.AddCheck(check, run.StatusError, err.Error())
		return app.finish(res, c, g)
	}

	permitPath := o.permitPath
	if permitPath == "" {
		permitPath = filepath.Join(g.dir, ".glassops", "permit.json")
	}
	// A PERMIT left by an earlier run must never stand in for this one, whatever happens next.
	if err := os.Remove(permitPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return stop("permit", fmt.Errorf("remove the earlier PERMIT: %v", err))
	}

	if o.planPath != "" || o.deployCommand != "" || len(o.execCommands) > 0 {
		return stop("ops", errors.New(gateOpsFlagDetail))
	}
	names, err := opsNames(o.ops)
	if err != nil {
		return stop("ops", err)
	}
	res.Facts["gate.operations"] = names

	var missing, readOps []string
	targetName := ""
	var targets, logins []string
	for _, n := range names {
		op, ok := cfg.Operations[n]
		if !ok {
			missing = append(missing, n)
			continue
		}
		if op.Read {
			readOps = append(readOps, n)
		}
		if !slices.Contains(targets, op.Target) {
			targets = append(targets, op.Target)
		}
		if !slices.Contains(logins, op.Login) {
			logins = append(logins, op.Login)
		}
	}
	if len(missing) > 0 {
		return stop("ops", fmt.Errorf("operation %s is not declared in glassops.yaml at this commit%s", strings.Join(missing, ", "), knownOperations(cfg)))
	}
	if len(readOps) > 0 {
		return stop("ops", fmt.Errorf("operation %s is a read operation (read: true), which no operations PERMIT can authorize. Run gate --read %s --pr <number> --pr-head <sha> for it", strings.Join(readOps, ", "), strings.Join(readOps, ",")))
	}
	if len(targets) > 1 {
		slices.Sort(targets)
		return stop("ops", fmt.Errorf("operations %s are on different targets (%s), and one PERMIT is for one target. Run gate --ops once for each target", strings.Join(names, ", "), strings.Join(targets, ", ")))
	}
	if len(logins) > 1 {
		return stop("ops", fmt.Errorf("operations %s run as different logins (%s), and one PERMIT is for one login. Run gate --ops once for each login", strings.Join(names, ", "), loginsText(logins)))
	}
	targetName = targets[0]
	login := logins[0]
	if o.target != "" && o.target != targetName {
		return stop("ops", fmt.Errorf("--target %s, but %s is on target %s", o.target, strings.Join(names, ", "), targetName))
	}
	res.Target = targetName
	if login != "" {
		// The name only. A login's username, key and token never reach a result.
		res.Facts[factOpsLogin] = login
	}

	// The guard logs in as the operations' own login, the one op runs them as, so a PERMIT is
	// never refused because the default login cannot log in, and never allowed because only
	// the default login can.
	t, err := app.targetWithLogin(cfg, targetName, login)
	if err != nil {
		return stop("target", err)
	}
	res.Facts["target.source"] = targetSource(t)
	if t.Tier == guard.TierEphemeral {
		return stop("ops", fmt.Errorf("target %s is tier %s. Operations are for long lived targets, and an ephemeral target needs no PERMIT", targetName, guard.TierEphemeral))
	}

	// A read-only login is guarded through its inspector, as op guards it. With --no-connect
	// neither logs in.
	var inspector providers.Target
	inspectorName := ""
	if isReadOnlyLogin(cfg, t) && !o.noConnect {
		if inspector, inspectorName, err = app.readInspector(cfg, targetName, login); err != nil {
			return stop("target", err)
		}
	}

	// Each value is checked against its limits before any rule runs, and a bad or missing one
	// stops gate here, with no PERMIT written.
	given, err := parseParamFlags(o.params, names)
	if err != nil {
		return stop("params", err)
	}
	bindings, err := app.bindOperations(g, cfg, names, given, strings.TrimSpace(c.Context().SHA))
	if err != nil {
		return stop("params", err)
	}

	signer, err := permit.SignerFor(permit.ForKind(cfg, permit.KindOperations), permit.Keys{
		HMACKey: func() ([]byte, error) { return gateHMACKey(app.Getenv(permit.KeyEnv)) },
		NewHMAC: gateSigner,
	})
	if err != nil {
		return stop("permit.key", err)
	}

	gr := &gateRun{app: app, cfg: cfg, proj: proj, doc: facts.New()}
	cictx := c.Context()
	if cictx.SHA == "" {
		gr.evidenceFail("commit", "the CI reported no commit, so the PERMIT cannot be bound to one")
	}
	reviewedOnly := true
	for _, n := range names {
		if !cfg.Operations[n].ScheduleOK {
			reviewedOnly = false
		}
	}
	execSHAs := execDigests(bindings)
	opParams := operationParams(bindings)

	gr.doc.Set(factPermitKind, permit.KindOperations)
	gr.doc.Set(factOpsNames, names)
	if login != "" {
		gr.doc.Set(factOpsLogin, login)
	}
	for op, ps := range opParams {
		for name, v := range ps {
			gr.doc.Set(factPermitParams+op+"."+name, v.Value)
		}
	}
	var tgt permit.Target
	var guardCheck policy.Result
	var checks []policy.Result
	if inspectorName != "" {
		var inspCheck policy.Result
		var readSess, inspSess providers.Session
		tgt, guardCheck, inspCheck, readSess, inspSess = gr.readLoginFacts(ctx, t, inspector, inspectorName)
		for _, s := range []providers.Session{readSess, inspSess} {
			if s != nil {
				_ = s.Close()
			}
		}
		checks = append(checks, inspCheck)
	} else {
		tgt, guardCheck, _ = gr.targetFacts(ctx, t, o.noConnect)
	}
	if login != "" {
		guardCheck.Detail = fmt.Sprintf("login %s: %s", login, guardCheck.Detail)
	}
	// The API is read only for approval evidence, which an operation that every reviewed
	// config approves does not need.
	gr.ciFacts(ctx, cictx, !reviewedOnly)
	// The reviewed config approves them, so a person's approval of this run is only evidence.
	// It is read when there could be one, and a failed read warns and never denies.
	var runApproval *facts.Approval
	approvalNote := ""
	if reviewedOnly {
		a, err := gr.opsRunApproval(ctx, cictx)
		if err != nil {
			approvalNote = "This run's approvals could not be read, so none is recorded: " + err.Error()
			c.Annotate(ci.Warning, "gate: "+approvalNote)
		}
		runApproval = a
	}

	checks = append([]policy.Result{guardCheck}, checks...)
	allow := true
	for _, ch := range checks {
		if ch.Outcome.Denies() {
			allow = false
		}
	}
	// The exact argument list of each list run goes into the signed checks, so whoever reads
	// the PERMIT or the report sees what will run.
	for _, b := range bindings {
		if b.cmd.Argv == nil {
			continue
		}
		detail := "runs " + argvText(b.cmd.Argv) + " as an argument list, with no shell"
		if len(b.params) > 0 {
			detail += ", with " + paramsText(b.params)
		}
		checks = append(checks, policy.Result{Rule: "command." + b.name, Outcome: policy.Pass, Detail: detail})
	}

	branchCheck, branch := app.opsBranchCheck(cfg, cictx)
	gr.doc.Set(factOpsBranch, branch)
	checks = append(checks, branchCheck)
	if branchCheck.Outcome.Denies() {
		allow = false
	}

	treeCheck := policy.Result{Rule: "tree", Outcome: policy.Pass, Detail: fmt.Sprintf("HEAD is %s and no tracked file is modified", short(cictx.SHA))}
	if cictx.SHA != "" {
		// The command runs from the working tree, so a script file it names is bound only when
		// the tree is the commit the PERMIT names. This is the check deploy runs.
		if err := app.checkTree(g, cictx.SHA); err != nil {
			treeCheck = policy.Result{Rule: "tree", Outcome: policy.Fail, Detail: err.Error()}
		}
	} else {
		treeCheck = policy.Result{Rule: "tree", Outcome: policy.Fail, Detail: "the CI reported no commit, so the tree cannot be checked"}
	}
	checks = append(checks, treeCheck)
	if treeCheck.Outcome.Denies() {
		allow = false
	}

	cfgCommit, cfgCheck := app.configCommit(g, loaded)
	gr.doc.Set(factOpsConfigSHA, cfgCommit)
	checks = append(checks, cfgCheck)
	if cfgCheck.Outcome.Denies() {
		allow = false
	}

	now := app.Now().UTC()
	var reviewed *opsReviewed
	if reviewedOnly {
		reviewed = &opsReviewed{names: names, commit: cfgCommit, branch: branch, onBranch: branchCheck.Outcome == policy.Pass,
			approval: runApproval, approvalNote: approvalNote}
	}
	in := policy.Input{Facts: gr.doc, Config: cfg, Now: now}
	evs := policy.Evaluators(opsRules(cfg, gateRules(), reviewed), cfg)
	ok, results, evalErr := policy.EvaluateAll(ctx, evs, in)
	allow = allow && ok
	checks = append(checks, results...)
	checks = append(checks, skippedValidate(cfg, opsNoPlanDetail))
	if len(gr.evidence) > 0 {
		allow = false
		checks = append(checks, gr.evidence...)
	}

	factsPath := filepath.Join(g.dir, ".glassops", "facts.json")
	if err := facts.Write(factsPath, gr.doc); err != nil {
		allow = false
		checks = append(checks, policy.Result{Rule: evidencePrefix + "facts", Outcome: policy.Fail, Detail: err.Error()})
	} else {
		res.Artifacts = append(res.Artifacts, factsPath)
	}

	expires, capped, blackoutCapped := opsExpiry(cfg, tgt.Tier, now)
	p := permit.Permit{
		Schema:             permit.Schema,
		ID:                 newPermitID(),
		Kind:               permit.KindOperations,
		Allow:              allow,
		IssuedAt:           now,
		ExpiresAt:          expires,
		Target:             tgt,
		Commit:             cictx.SHA,
		ConfigSHA256:       loaded.SHA256(),
		ExecCommandsSHA256: execSHAs,
		Operations:         names,
		OperationParams:    opParams,
		Login:              login,
		Run:                currentRun(c),
		Checks:             checks,
	}
	if p.ID == "" {
		return stop("permit", errors.New("could not generate a PERMIT Id"))
	}
	if reviewedOnly {
		actor, _ := gr.doc.String(facts.CIActor)
		p.SeparationOfDuties = &permit.SoD{Mode: "reviewed_config", Mechanism: configCommitMech + ":" + cfgCommit, Deployer: actor}
		if runApproval != nil {
			p.SeparationOfDuties.Approver = runApproval.Approver
		}
	} else {
		p.SeparationOfDuties = sodBlock(checks, gr.doc)
	}

	for _, ch := range checks {
		addPolicyCheck(res, ch)
	}
	if err := app.signPermit(ctx, res, &p, signer, cfg.Policy.Permit.SignWaitDuration()); err != nil {
		return stop("permit", fmt.Errorf("sign: %v", err))
	}
	if err := gateWrite(permitPath, p); err != nil {
		return stop("permit", fmt.Errorf("write: %v", err))
	}
	res.Artifacts = append(res.Artifacts, permitPath)
	res.Facts["gate.allow"] = allow
	res.Facts["gate.ephemeral"] = false
	res.Facts["gate.permit_id"] = p.ID
	res.Facts["gate.expires_at"] = p.ExpiresAt.Format(time.RFC3339)
	res.Facts["gate.expires_at_window_end"] = capped
	res.Facts["gate.expires_at_blackout_start"] = blackoutCapped
	if p.Run != nil {
		res.Facts["gate.run"] = p.Run.String()
	}
	res.Facts["gate.exec_commands_sha256"] = execSHAs
	if pp := plainParams(opParams); pp != nil {
		res.Facts["gate.operation_params"] = pp
	}
	verdict := "deny"
	if allow {
		verdict = "allow"
	}
	expiry := p.ExpiresAt.Format(time.RFC3339)
	switch {
	case capped:
		expiry += ", when the deploy window closes"
	case blackoutCapped:
		expiry += ", when a blackout starts"
	}
	res.AddCheck("permit", run.StatusPass, fmt.Sprintf("operations PERMIT for %s: %s, signed, written to %s, expires %s", strings.Join(names, ", "), verdict, permitPath, expiry))
	if !allow {
		res.Degrade(run.StatusFail)
	}
	if evalErr != nil {
		res.AddCheck("policy.evaluate", run.StatusError, evalErr.Error())
	}
	return app.finish(res, c, g)
}

// opsNames returns the operation names from --ops, trimmed, without repeats and sorted. An empty
// name is an error.
func opsNames(in []string) ([]string, error) {
	var out []string
	for _, n := range in {
		n = strings.TrimSpace(n)
		if n == "" {
			return nil, errors.New("--ops names an empty operation")
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("--ops names no operation")
	}
	slices.Sort(out)
	return out, nil
}

// loginsText names logins for a message, sorted, with the default login as "the default login".
func loginsText(logins []string) string {
	out := make([]string, 0, len(logins))
	for _, l := range logins {
		if l == "" {
			l = "the default login"
		}
		out = append(out, l)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func knownOperations(cfg *config.Config) string {
	names := cfg.OperationNames()
	if len(names) == 0 {
		return ". It declares no operations"
	}
	return ". It declares " + strings.Join(names, ", ")
}

// opsBranchCheck requires the run's ref to be the default branch. The default branch is what the
// CI reports, which is the repository's default branch in the GitHub event payload and
// CI_DEFAULT_BRANCH on GitLab, or else policy.operations.branch, which defaults to main.
// A pull request, a tag and any other branch fail. It returns the check and the branch it used.
func (app *App) opsBranchCheck(cfg *config.Config, c ci.Context) (policy.Result, string) {
	branch, source := app.opsDefaultBranch(cfg, c)
	got, isBranch := refBranch(c)
	switch {
	case !isBranch:
		return policy.Result{Rule: "default_branch", Outcome: policy.Fail, Detail: fmt.Sprintf("the run's ref %q is not a branch, and operations run only from %s (%s)", c.Ref, branch, source)}, branch
	case got != branch:
		return policy.Result{Rule: "default_branch", Outcome: policy.Fail, Detail: fmt.Sprintf("the run is on branch %s, and operations run only from the default branch %s (%s)", got, branch, source)}, branch
	}
	return policy.Result{Rule: "default_branch", Outcome: policy.Pass, Detail: fmt.Sprintf("the run is on the default branch %s (%s)", branch, source)}, branch
}

// refBranch returns the branch the CI context names. A GitHub, GitLab or Bitbucket ref is
// refs/heads/<branch>. The local CI reports the bare branch name.
func refBranch(c ci.Context) (string, bool) {
	if b, ok := strings.CutPrefix(c.Ref, "refs/heads/"); ok && b != "" {
		return b, true
	}
	if c.CI == "local" && c.Ref != "" && c.Ref != "HEAD" && !strings.HasPrefix(c.Ref, "refs/") {
		return c.Ref, true
	}
	return "", false
}

// opsDefaultBranch is the default branch operations must run from, and where it came from. It
// reads what the CI already gives without an API call: the event payload file GitHub Actions
// writes, and GitLab's CI_DEFAULT_BRANCH. Any other CI uses policy.operations.branch.
func (app *App) opsDefaultBranch(cfg *config.Config, c ci.Context) (branch, source string) {
	switch c.CI {
	case "github":
		if path := app.Getenv("GITHUB_EVENT_PATH"); path != "" {
			if b := githubDefaultBranch(path); b != "" {
				return b, "the GitHub event payload"
			}
		}
	case "gitlab":
		if b := strings.TrimSpace(app.Getenv("CI_DEFAULT_BRANCH")); b != "" {
			return b, "CI_DEFAULT_BRANCH"
		}
	}
	if cfg.Policy.Operations.Branch != "" {
		return cfg.Policy.Operations.Branch, "policy.operations.branch"
	}
	return cfg.Policy.Operations.BranchName(), "the default, " + config.DefaultOperationsBranch
}

// githubDefaultBranch reads repository.default_branch from the event payload GitHub Actions
// writes at GITHUB_EVENT_PATH. It returns "" when the file or the field is missing.
func githubDefaultBranch(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var ev struct {
		Repository struct {
			DefaultBranch string `json:"default_branch"`
		} `json:"repository"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return ""
	}
	return strings.TrimSpace(ev.Repository.DefaultBranch)
}

// configCommit finds the commit that last changed the config file. The config must be committed,
// because a schedule_ok operation is approved by the review of that commit, and an operation
// declared in an untracked file was reviewed by nobody. The path is passed relative to the
// project dir.
func (app *App) configCommit(g *globals, loaded *config.Loaded) (string, policy.Result) {
	fail := func(why string) (string, policy.Result) {
		return "", policy.Result{Rule: "config_commit", Outcome: policy.Fail, Detail: why}
	}
	if loaded.Path == "" {
		return fail("there is no glassops.yaml, so no operation is declared")
	}
	rel, err := filepath.Rel(g.dir, loaded.Path)
	if err != nil {
		rel = loaded.Path
	}
	out, err := app.Run(g.dir, "git", "log", "-1", "--format=%H", "--", filepath.ToSlash(rel))
	sha := strings.TrimSpace(string(out))
	if err != nil {
		return fail("git log failed, so the commit that last changed the config cannot be found")
	}
	if sha == "" {
		return fail(fmt.Sprintf("%s is not committed, so no reviewed commit declares the operations", filepath.ToSlash(rel)))
	}
	return sha, policy.Result{Rule: "config_commit", Outcome: policy.Pass, Detail: fmt.Sprintf("%s was last changed by commit %s", filepath.ToSlash(rel), short(sha))}
}

// opsExpiry is when an operations PERMIT issued at now expires: after policy.operations.ttl, or
// when the deploy window of tier closes when policy.operations.window is on, or when the next
// blackout for the tier starts when policy.operations.blackout is on, whichever is first.
func opsExpiry(cfg *config.Config, tier string, now time.Time) (expires time.Time, windowCapped, blackoutCapped bool) {
	p := cfg.Policy.Operations
	expires = now.Add(p.TTLDuration())
	if p.ApplyWindow() {
		if end, inside, err := policy.WindowEnd(cfg, tier, now); err == nil && inside && end.Before(expires) {
			expires, windowCapped = end.UTC(), true
		}
	}
	if p.ApplyBlackout() {
		if start, ok := policy.BlackoutStart(cfg, tier, now); ok && start.Before(expires) {
			expires, windowCapped, blackoutCapped = start.UTC(), false, true
		}
	}
	return expires, windowCapped, blackoutCapped
}

// permitVerifyOps is permit verify for an operations PERMIT. It reads no plan. It checks the
// signature, expiry, lifetime against policy.operations.ttl, target, commit and config hash, and that each
// operation the PERMIT lists is still declared, on this target, with the command the PERMIT binds.
func (app *App) permitVerifyOps(g *globals, o *permitVerifyOptions, res *run.Result, c ci.CI, proj *project,
	loaded *config.Loaded, t providers.Target, p permit.Permit, stop func(string, error) error) error {
	signer, err := permit.VerifierFor(permit.ForKind(proj.cfg, permit.KindOperations), permit.Keys{HMACKey: func() ([]byte, error) {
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
	res.Facts["permit.id"] = p.ID
	res.Facts["permit.kind"] = p.KindOf()
	res.Facts["permit.operations"] = p.Operations
	res.Facts["permit.expires_at"] = p.ExpiresAt.UTC()
	if p.Run != nil {
		res.Facts["permit.run"] = p.Run.String()
	}
	res.AddCheck("permit.kind", run.StatusPass, p.KindOf())

	commit := c.Context().SHA
	if commit == "" {
		return stop("commit", errors.New("the CI gave no commit to check the PERMIT against"))
	}
	if len(p.Operations) == 0 {
		res.AddCheck("permit", run.StatusFail, "the operations PERMIT lists no operation")
		return app.finish(res, c, g)
	}
	for _, name := range p.Operations {
		op, ok := proj.cfg.Operations[name]
		switch {
		case !ok:
			res.AddCheck("permit", run.StatusFail, fmt.Sprintf("operation %s is not declared in glassops.yaml", name))
			return app.finish(res, c, g)
		case op.Target != o.target:
			res.AddCheck("permit", run.StatusFail, fmt.Sprintf("operation %s is on target %s, not %s", name, op.Target, o.target))
			return app.finish(res, c, g)
		}
		err := permit.VerifyOperations(p, signer, permit.ExpectOps{
			TargetName:      o.target,
			TargetID:        proj.provider.CanonicalID(t.ID),
			CanonicalID:     proj.provider.CanonicalID,
			Commit:          commit,
			ConfigSHA256:    loaded.SHA256(),
			Operation:       name,
			OperationConfig: &op,
			Now:             app.Now(),
			MaxTTL:          proj.cfg.Policy.Operations.TTLDuration(),
			// In a GitHub Actions run, say whether an op step of this run would take the PERMIT.
			// Anywhere else the run is reported, not checked.
			Run:    currentRun(c),
			AnyRun: currentRun(c) == nil,
		})
		if err != nil {
			if isPermitRefusal(err) {
				res.AddCheck("permit", run.StatusFail, err.Error())
				return app.finish(res, c, g)
			}
			return stop("permit", err)
		}
	}
	allows := strings.Join(p.Operations, ", ")
	if pp := plainParams(p.OperationParams); pp != nil {
		res.Facts["permit.params"] = pp
		var parts []string
		for _, name := range p.Operations {
			op := proj.cfg.Operations[name]
			if cmd, err := permit.ResolveOperation(op, p.OperationParams[name]); err == nil && cmd.Argv != nil {
				parts = append(parts, fmt.Sprintf("%s (%s) as %s", name, paramsText(p.OperationParams[name]), argvText(cmd.Argv)))
				continue
			}
			parts = append(parts, name)
		}
		allows = strings.Join(parts, ", ")
	}
	res.AddCheck("permit", run.StatusPass, fmt.Sprintf("operations permit %s allows %s on %s until %s", p.ID, allows, o.target, p.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")))
	return app.finish(res, c, g)
}

// permitPathOf is the PERMIT file a command reads: the flag, or the default under the project dir.
func permitPathOf(g *globals, flag string) string {
	if flag != "" {
		return flag
	}
	return filepath.Join(g.dir, ".glassops", "permit.json")
}
