package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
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

// Fact keys gate --read adds to the facts document, for Rego rules.
const (
	factReadLogin      = "read.login"
	factReadFor        = "read.for"
	factReadPRNumber   = "read.pr.number"
	factReadPRFork     = "read.pr.fork"
	factReadObjects    = "read.objects_writable"
	factReadCode       = "read.code"
	factReadReserve    = "read.reserve_left"
	readNoPlanDetail   = "read PERMIT, no plan"
	gateReadFlagDetail = "--read makes a read PERMIT and reads no plan, so it cannot be combined with --plan, --deploy-command, --exec-command or --no-connect"
	gateReadSigstore   = "a read PERMIT is signed with Sigstore only, because an HMAC key held by the job that reads would let a pull request's code sign for itself. Set policy.permit.signing: sigstore"
)

var headSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}([0-9a-fA-F]{24})?$`)

// readReviewed is the separation of duties result for a read PERMIT. A read has no person to
// approve it, so the reviewed config on the default branch is the approval, as it is for a
// schedule_ok operation. The default_branch check denies a run off the default branch.
type readReviewed struct {
	names    []string
	commit   string
	branch   string
	onBranch bool
}

func (readReviewed) Name() string { return sodRule }
func (r readReviewed) Evaluate(policy.Input) []policy.Result {
	detail := fmt.Sprintf("read operations %s: the reviewed config at commit %s on %s is the approval",
		strings.Join(r.names, ", "), short(r.commit), r.branch)
	if !r.onBranch {
		detail = fmt.Sprintf("read operations %s: the config at commit %s is the approval only once it is reviewed on %s, and the default_branch check requires that",
			strings.Join(r.names, ", "), short(r.commit), r.branch)
	}
	return []policy.Result{{Rule: sodRule, Outcome: policy.Pass, Detail: detail, Mechanism: configCommitMech}}
}

// readRules builds the rules a read PERMIT runs from the rules gate has: blackout, and
// separation of duties as the reviewed config. The rules that need a plan, and the deploy
// window, are recorded as skipped.
func readRules(all []policy.Rule, reviewed readReviewed) []policy.Rule {
	var rules []policy.Rule
	for _, n := range []string{"plan_not_empty", "coverage_min", "destructive_needs_label", "analyzer_max_severity"} {
		rules = append(rules, opsSkip{n, readNoPlanDetail})
	}
	rules = append(rules, opsSkip{"window", "a read is not a change, so the deploy window does not apply"})
	for _, r := range all {
		if r.Name() == "blackout" {
			rules = append(rules, r)
		}
	}
	return append(rules, reviewed)
}

// readExpiry is when a read PERMIT issued at now expires: after policy.reads.ttl, or when the next
// blackout for the tier starts, whichever is first.
func readExpiry(cfg *config.Config, tier string, now time.Time) (expires time.Time, blackoutCapped bool) {
	expires = now.Add(cfg.Policy.Reads.TTLDuration())
	if start, ok := policy.BlackoutStart(cfg, tier, now); ok && start.Before(expires) {
		return start.UTC(), true
	}
	return expires, false
}

// gateRead is gate --read. It issues a PERMIT of kind read for named read operations and one
// pull request, or with --default-branch for this run on the default branch, with no plan. A flag that does not fit, a name that is not a read operation,
// operations on different targets or logins, an ephemeral target, HMAC signing and a value
// that fails its limits stop it with exit 2 before any PERMIT is written. Every later problem,
// such as a ref that is not the default branch, a pull request that moved, a login that is not
// read only or a reserve that is reached, still produces a signed PERMIT that denies. A
// problem that stopped gate from seeing a piece of evidence denies it and exits 2.
func (app *App) gateRead(ctx context.Context, g *globals, o *gateOptions, c ci.CI, proj *project, loaded *config.Loaded) error {
	cfg := loaded.Config
	rememberProjectDir(cfg, g.dir)

	res := run.New("gate", app.Now)
	res.Provider = proj.provider.Name()
	res.Facts["gate.kind"] = permit.KindRead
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

	if o.planPath != "" || o.deployCommand != "" || len(o.execCommands) > 0 || o.noConnect {
		return stop("read", errors.New(gateReadFlagDetail))
	}
	names, err := nameList("--read", o.read)
	if err != nil {
		return stop("read", err)
	}
	res.Facts["gate.operations"] = names
	// What the read is for is always asked for by name. If a missing --pr meant the default
	// branch, a trusted pull request job that lost the number would skip every check of the
	// pull request.
	switch {
	case o.defaultBranch && o.prGiven:
		return stop("read", errors.New("--default-branch makes a read PERMIT for this run on the default branch, and --pr and --pr-head make one for a pull request, so give only one"))
	case o.defaultBranch:
	case o.prNumber <= 0:
		return stop("read", errors.New("--read needs --pr, the number of the pull request the reads are for, or --default-branch for a build of the default branch"))
	case !headSHAPattern.MatchString(o.prHead):
		return stop("read", errors.New("--read needs --pr-head, the full head commit of the pull request"))
	}
	if permit.Method(cfg) != config.SigningSigstore {
		return stop("permit.key", errors.New(gateReadSigstore))
	}

	// Every named operation must be a declared read operation on one target and one login.
	var missing, notRead []string
	var targets, logins []string
	for _, n := range names {
		op, ok := cfg.Operations[n]
		switch {
		case !ok:
			missing = append(missing, n)
		case !op.Read:
			notRead = append(notRead, n)
		default:
			if !slices.Contains(targets, op.Target) {
				targets = append(targets, op.Target)
			}
			if !slices.Contains(logins, op.Login) {
				logins = append(logins, op.Login)
			}
		}
	}
	switch {
	case len(missing) > 0:
		return stop("read", fmt.Errorf("operation %s is not declared in glassops.yaml at this commit%s", strings.Join(missing, ", "), knownOperations(cfg)))
	case len(notRead) > 0:
		return stop("read", fmt.Errorf("operation %s is not a read operation (read: true), and a read PERMIT can authorize only read operations. Use gate --ops for it", strings.Join(notRead, ", ")))
	case len(targets) > 1:
		slices.Sort(targets)
		return stop("read", fmt.Errorf("operations %s are on different targets (%s), and one PERMIT is for one target", strings.Join(names, ", "), strings.Join(targets, ", ")))
	case len(logins) > 1:
		slices.Sort(logins)
		return stop("read", fmt.Errorf("operations %s run as different logins (%s), and one PERMIT is for one login", strings.Join(names, ", "), strings.Join(logins, ", ")))
	}
	targetName, login := targets[0], logins[0]
	if o.target != "" && o.target != targetName {
		return stop("read", fmt.Errorf("--target %s, but %s is on target %s", o.target, strings.Join(names, ", "), targetName))
	}
	res.Target = targetName
	res.Facts["read.login"] = login

	// The guard logs in with the read operation's own login, never the target's default one.
	t, err := app.targetWithLogin(cfg, targetName, login)
	if err != nil {
		return stop("target", err)
	}
	res.Facts["target.source"] = targetSource(t)
	if t.Tier == guard.TierEphemeral {
		return stop("read", fmt.Errorf("target %s is tier %s. Reads are for long lived targets, and an ephemeral target needs no PERMIT", targetName, guard.TierEphemeral))
	}
	it, inspectorName, err := app.readInspector(cfg, targetName, login)
	if err != nil {
		return stop("target", err)
	}
	ct := cfg.Targets[targetName]
	ro, _ := ct.LoginReadOnly(login)

	given, err := parseParamFlags(o.params, names)
	if err != nil {
		return stop("params", err)
	}
	bindings, err := app.bindOperations(g, cfg, names, given, strings.TrimSpace(c.Context().SHA))
	if err != nil {
		return stop("params", err)
	}

	signer, err := permit.SignerFor(permit.ForKind(cfg, permit.KindRead), permit.Keys{
		HMACKey: func() ([]byte, error) { return nil, errors.New(gateReadSigstore) },
	})
	if err != nil {
		return stop("permit.key", err)
	}

	gr := &gateRun{app: app, cfg: cfg, proj: proj, doc: facts.New()}
	cictx := c.Context()
	if cictx.SHA == "" {
		gr.evidenceFail("commit", "the CI reported no commit, so the PERMIT cannot be bound to one")
	}
	execSHAs := execDigests(bindings)
	opParams := operationParams(bindings)

	gr.doc.Set(factPermitKind, permit.KindRead)
	gr.doc.Set(factOpsNames, names)
	gr.doc.Set(factReadLogin, login)
	if o.defaultBranch {
		gr.doc.Set(factReadFor, readForDefaultBranch)
	} else {
		gr.doc.Set(factReadFor, readForPullRequest)
		gr.doc.Set(factReadPRNumber, o.prNumber)
	}
	for op, ps := range opParams {
		for name, v := range ps {
			gr.doc.Set(factPermitParams+op+"."+name, v.Value)
		}
	}

	tgt, guardCheck, inspCheck, readSess, inspSess := gr.readLoginFacts(ctx, t, it, inspectorName)
	if inspSess != nil {
		defer inspSess.Close()
	}
	if readSess != nil {
		defer readSess.Close()
	}
	checks := []policy.Result{guardCheck, inspCheck}
	for _, b := range bindings {
		detail := "runs " + argvText(b.cmd.Argv) + " as an argument list, with no shell"
		if len(b.params) > 0 {
			detail += ", with " + paramsText(b.params)
		}
		checks = append(checks, policy.Result{Rule: "command." + b.name, Outcome: policy.Pass, Detail: detail})
	}
	allow := true

	gr.ciFacts(ctx, cictx, false)

	branchCheck, branch := app.opsBranchCheck(cfg, cictx)
	branchCheck.Detail = strings.Replace(branchCheck.Detail, "operations run only", "reads run only", 1)
	gr.doc.Set(factOpsBranch, branch)
	checks = append(checks, branchCheck)

	treeCheck := policy.Result{Rule: "tree", Outcome: policy.Pass, Detail: fmt.Sprintf("HEAD is %s and no tracked file is modified", short(cictx.SHA))}
	if cictx.SHA != "" {
		if err := app.checkTree(g, cictx.SHA); err != nil {
			treeCheck = policy.Result{Rule: "tree", Outcome: policy.Fail, Detail: err.Error()}
		}
	} else {
		treeCheck = policy.Result{Rule: "tree", Outcome: policy.Fail, Detail: "the CI reported no commit, so the tree cannot be checked"}
	}
	checks = append(checks, treeCheck)

	cfgCommit, cfgCheck := app.configCommit(g, loaded)
	gr.doc.Set(factOpsConfigSHA, cfgCommit)
	checks = append(checks, cfgCheck)

	// What the read is for: the pull request, or this run on the default branch.
	var pr *permit.PullRequest
	var db *permit.DefaultBranch
	var boundRun *permit.Run
	if o.defaultBranch {
		checks = append(checks, readEventCheck(cfg, names, c))
		db, boundRun = &permit.DefaultBranch{Name: branch, Event: cictx.Event}, currentRun(c)
	} else {
		var prCheck policy.Result
		prCheck, pr = app.readPullRequest(ctx, gr, cfg, cictx, o)
		checks = append(checks, prCheck)
		if pr != nil {
			gr.doc.Set(factReadPRFork, pr.Fork)
		} else {
			// The PERMIT always names the pull request it was asked for, and a deny without a
			// read of it says what was asked.
			pr = &permit.PullRequest{Number: o.prNumber, HeadSHA: o.prHead}
		}
	}

	// What the read login can change, read by the inspector.
	proof := permit.ReadOnly{Login: login, WritableObjects: []string{}, SystemPermissions: []string{}, Code: []permit.CodeItem{}}
	switch {
	case readSess == nil || inspSess == nil:
		gr.evidenceFail("read_only", "a login did not pass the guard, so what the read login can change was not read")
	default:
		f, err := inspectLogin(ctx, proj.provider, inspSess, readSess)
		if err != nil {
			gr.evidenceFail("read_only", err.Error())
			break
		}
		rp := judgeReadOnly(login, ro, f)
		checks = append(checks, rp.checks...)
		proof = rp.proof
		gr.doc.Set(factReadObjects, proof.WritableObjects)
		var code []string
		for _, ci := range proof.Code {
			code = append(code, ci.Type+":"+ci.Name)
		}
		gr.doc.Set(factReadCode, code)
	}

	// The API requests left, read by the inspector.
	var reading *permit.ReserveReading
	switch {
	case ct.ReserveFor(login) == nil:
		checks = append(checks, policy.Result{Rule: checkReserve, Outcome: policy.Skipped, Detail: "the target and the login set no reserve"})
	case inspSess == nil:
		gr.evidenceFail("reserve", "the inspector did not pass the guard, so the API requests left were not read")
	default:
		r, reached, err := readReserve(ctx, proj.provider, ct, login, inspSess)
		switch {
		case err != nil:
			gr.evidenceFail("reserve", err.Error())
		case reached:
			checks = append(checks, policy.Result{Rule: checkReserve, Outcome: policy.Fail, Detail: r.Detail})
			fallthrough
		default:
			reading = &permit.ReserveReading{Remaining: r.Remaining, Max: r.Max, Floor: r.Floor}
			gr.doc.Set(factReadReserve, r.Remaining)
			if !reached {
				checks = append(checks, policy.Result{Rule: checkReserve, Outcome: policy.Pass, Detail: r.Detail})
			}
		}
	}

	now := app.Now().UTC()
	reviewed := readReviewed{names: names, commit: cfgCommit, branch: branch, onBranch: branchCheck.Outcome == policy.Pass}
	in := policy.Input{Facts: gr.doc, Config: cfg, Now: now}
	evs := policy.Evaluators(readRules(gateRules(), reviewed), cfg)
	ok, results, evalErr := policy.EvaluateAll(ctx, evs, in)
	checks = append(checks, results...)
	checks = append(checks, skippedValidate(cfg, readNoPlanDetail))
	if len(gr.evidence) > 0 {
		allow = false
		checks = append(checks, gr.evidence...)
	}
	for _, ch := range checks {
		if ch.Outcome.Denies() {
			allow = false
		}
	}
	allow = allow && ok

	factsPath := filepath.Join(g.dir, ".glassops", "facts.json")
	if err := facts.Write(factsPath, gr.doc); err != nil {
		allow = false
		checks = append(checks, policy.Result{Rule: evidencePrefix + "facts", Outcome: policy.Fail, Detail: err.Error()})
	} else {
		res.Artifacts = append(res.Artifacts, factsPath)
	}

	expires, blackoutCapped := readExpiry(cfg, tgt.Tier, now)
	p := permit.Permit{
		Schema:             permit.Schema,
		ID:                 newPermitID(),
		Kind:               permit.KindRead,
		Allow:              allow,
		IssuedAt:           now,
		ExpiresAt:          expires,
		Target:             tgt,
		Commit:             cictx.SHA,
		ConfigSHA256:       loaded.SHA256(),
		ExecCommandsSHA256: execSHAs,
		Operations:         names,
		OperationParams:    opParams,
		PullRequest:        pr,
		DefaultBranch:      db,
		Run:                boundRun,
		ReadOnly:           &proof,
		Reserve:            reading,
		Checks:             checks,
	}
	if p.ID == "" {
		return stop("permit", errors.New("could not generate a PERMIT Id"))
	}
	actor, _ := gr.doc.String(facts.CIActor)
	p.SeparationOfDuties = &permit.SoD{Mode: "reviewed_config", Mechanism: configCommitMech + ":" + cfgCommit, Deployer: actor}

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
	res.Facts["gate.expires_at_blackout_start"] = blackoutCapped
	res.Facts["gate.exec_commands_sha256"] = execSHAs
	if pp := plainParams(opParams); pp != nil {
		res.Facts["gate.operation_params"] = pp
	}
	verdict := "deny"
	if allow {
		verdict = "allow"
	}
	expiry := p.ExpiresAt.Format(time.RFC3339)
	if blackoutCapped {
		expiry += ", when a blackout starts"
	}
	res.AddCheck("permit", run.StatusPass, fmt.Sprintf("read PERMIT for %s, %s: %s, signed, written to %s, expires %s", strings.Join(names, ", "), readSubject(p), verdict, permitPath, expiry))
	if !allow {
		res.Degrade(run.StatusFail)
	}
	if evalErr != nil {
		res.AddCheck("policy.evaluate", run.StatusError, evalErr.Error())
	}
	return app.finish(res, c, g)
}

// readLoginFacts sets the target.* facts for read-only login t and runs the guard on it through
// its inspector, it. Both logins are checked against the same target Id. The inspector goes
// first, with the full guard. A least-privilege read login often cannot read the target's own
// record, so its Id comes from its own login and its kind from the inspector. It returns the
// guard check and the guard.inspector check. A session is nil when its login did not pass, and
// the caller closes the others.
func (r *gateRun) readLoginFacts(ctx context.Context, t, it providers.Target, inspectorName string) (tgt permit.Target, guardCheck, inspCheck policy.Result, readSess, inspSess providers.Session) {
	_, inspCheck, inspSess, inspInfo := r.targetFactsVia(ctx, it, false, func() (providers.Session, providers.TargetInfo, error) {
		return r.app.connect(ctx, r.proj.provider, it)
	}, "")
	inspCheck.Rule = "guard.inspector"
	inspCheck.Detail = fmt.Sprintf("inspector login %s: %s", inspectorName, inspCheck.Detail)
	tgt, guardCheck, readSess, _ = r.targetFactsVia(ctx, t, false, func() (providers.Session, providers.TargetInfo, error) {
		return r.app.connectRead(ctx, r.proj.provider, t, inspInfo)
	}, fmt.Sprintf(", the Id from read login %s, the kind from inspector login %s", t.Login, inspectorName))
	return tgt, guardCheck, inspCheck, readSess, inspSess
}

// nameList returns names from flag, trimmed, without repeats and sorted. An empty name is an
// error.
func nameList(flag string, in []string) ([]string, error) {
	var out []string
	for _, n := range in {
		n = strings.TrimSpace(n)
		if n == "" {
			return nil, fmt.Errorf("%s names an empty operation", flag)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s names no operation", flag)
	}
	slices.Sort(out)
	return out, nil
}

// permitVerifyRead is permit verify for a read PERMIT. It reads no plan and needs no login. It
// checks the signature (Sigstore only), expiry, a lifetime of at most policy.reads.ttl, the
// target, the commit and the config hash, that each operation the PERMIT lists is still a read
// operation on this target with the command the PERMIT binds, that each data file still has the
// digest the PERMIT recorded, and with --pr or --default-branch that the PERMIT is for that. In a
// GitHub Actions run a PERMIT for the default branch must be this run's. It prints the kind and
// what the PERMIT is for.
func (app *App) permitVerifyRead(g *globals, o *permitVerifyOptions, res *run.Result, c ci.CI, proj *project,
	loaded *config.Loaded, t providers.Target, p permit.Permit, stop func(string, error) error) error {
	if permit.Method(proj.cfg) != config.SigningSigstore {
		return stop("key", errors.New(gateReadSigstore))
	}
	signer, err := permit.VerifierFor(permit.ForKind(proj.cfg, permit.KindRead), permit.Keys{HMACKey: func() ([]byte, error) {
		return nil, errors.New(gateReadSigstore)
	}})
	if err != nil {
		return stop("key", err)
	}
	res.Facts["permit.id"] = p.ID
	res.Facts["permit.kind"] = p.KindOf()
	res.Facts["permit.operations"] = p.Operations
	res.Facts["permit.expires_at"] = p.ExpiresAt.UTC()
	res.AddCheck("permit.kind", run.StatusPass, p.KindOf())
	if p.PullRequest != nil {
		res.Facts["permit.pull_request"] = p.PullRequest.Number
		res.Facts["permit.pull_request_fork"] = p.PullRequest.Fork
	}
	if p.DefaultBranch != nil {
		res.Facts["permit.default_branch"] = p.DefaultBranch.Name
		res.Facts["permit.event"] = p.DefaultBranch.Event
		if p.Run != nil {
			res.Facts["permit.run"] = p.Run.String()
		}
	}
	if o.defaultBranch && currentRun(c) == nil {
		return stop(checkPermitRun, errDefaultBranchNoRun)
	}
	if p.DefaultBranch != nil && c.Name() != "github" {
		res.AddCheck(checkPermitRun, run.StatusSkipped, fmt.Sprintf("the PERMIT was made in %s, and this is not a GitHub Actions run, so the run was not checked", p.Run))
	}

	commit := c.Context().SHA
	if commit == "" {
		return stop("commit", errors.New("the CI gave no commit to check the PERMIT against"))
	}
	if len(p.Operations) == 0 {
		res.AddCheck("permit", run.StatusFail, "the read PERMIT lists no operation")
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
		err := permit.VerifyRead(p, signer, permit.ExpectRead{
			TargetName:      o.target,
			TargetID:        proj.provider.CanonicalID(t.ID),
			CanonicalID:     proj.provider.CanonicalID,
			Commit:          commit,
			ConfigSHA256:    loaded.SHA256(),
			Operation:       name,
			OperationConfig: &op,
			PRNumber:        o.pr,
			DefaultBranch:   o.defaultBranch,
			// Off GitHub, without --default-branch, the check above says the run was not checked.
			// On GitHub a missing run Id is a refusal.
			Run:    currentRun(c),
			AnyRun: c.Name() != "github",
			Now:    app.Now(),
			MaxTTL: proj.cfg.Policy.Reads.TTLDuration(),
		})
		if err == nil {
			err = checkDataParams(g, name, op, p.OperationParams[name])
		}
		if err != nil {
			if isPermitRefusal(err) {
				res.AddCheck("permit", run.StatusFail, err.Error())
				return app.finish(res, c, g)
			}
			return stop("permit", err)
		}
	}
	res.AddCheck("permit", run.StatusPass, fmt.Sprintf("read permit %s allows %s on %s for %s until %s", p.ID,
		strings.Join(p.Operations, ", "), o.target, readSubject(p), p.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z")))
	return app.finish(res, c, g)
}
