package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/guard"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/pipeline"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
	"github.com/glassops-platform/glassops/internal/providers/salesforce"
)

// sessionShellRunner runs an exec step's command that holds a session. It is shellRunner in
// its own process group, and on Linux and macOS it kills the whole group when the command
// ends, so nothing the command started keeps the login. Tests replace it.
var sessionShellRunner = func(ctx context.Context, dir string, env []string, command string, stdout, stderr io.Writer) (int, error) {
	return runInGroup(ctx, exec.CommandContext(ctx, "sh", "-c", command), dir, env, stdout, stderr)
}

// sessionArgvRunner runs the argument list of an operation whose run is a list. It is
// sessionShellRunner with no shell: argv[0] is the program and each later element is one
// argument, whatever it holds. Tests replace it.
var sessionArgvRunner = func(ctx context.Context, dir string, env []string, argv []string, stdout, stderr io.Writer) (int, error) {
	if len(argv) == 0 || argv[0] == "" {
		return -1, errors.New("the argument list names no program")
	}
	if err := checkBatchArgv(dir, argv); err != nil {
		return -1, err
	}
	return runInGroup(ctx, exec.CommandContext(ctx, argv[0], argv[1:]...), dir, env, stdout, stderr)
}

// runInGroup runs cmd in its own process group, and on Linux and macOS kills the whole group
// when the command ends, so nothing the command started keeps the login.
func runInGroup(ctx context.Context, cmd *exec.Cmd, dir string, env []string, stdout, stderr io.Writer) (int, error) {
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessGroup(cmd) }
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	_ = killProcessGroup(cmd)
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && ctx.Err() == nil {
		// The command exited but something it started held the output open. That process
		// group is killed above, and the command's own exit code stands.
		return cmd.ProcessState.ExitCode(), nil
	}
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() >= 0 && ctx.Err() == nil {
		return ee.ExitCode(), nil
	}
	if ctx.Err() != nil {
		return -1, fmt.Errorf("stopped: %w", ctx.Err())
	}
	return -1, err
}

// sessionStep is what an exec step with a target needs to run its command.
type sessionStep struct {
	sess providers.Session
	// env is added to the command's environment. It points the provider's tools at the
	// session and holds no secret.
	env []string
	// revoker ends the session's token at the target after the command, or is nil when the
	// provider cannot.
	revoker providers.SessionRevoker
	// op is the command an op step runs, resolved with the values its PERMIT records, or nil
	// for a step that carries its own run.
	op *opRun
}

// opRun is what an op step runs once its PERMIT is verified: the command and the values the
// PERMIT records for it.
type opRun struct {
	cmd    permit.OperationCommand
	params map[string]permit.ParamValue
	// read is true for a read operation, which runs under a read PERMIT. pm is that PERMIT. The
	// session is then checked again before the command runs, see recheckRead.
	read bool
	pm   permit.Permit
	// argv, when not nil, is the argument list to run in place of cmd.Argv. It differs only in
	// the paths of private copies of the data files. cleanup removes the copies.
	argv    []string
	cleanup func()
	// outDir is the fresh output folder of a read operation, and prRunAttempt the attempt of the
	// pull request's run that requested the read, from the workflow_run event. Both go into the
	// results statement.
	outDir       string
	prRunAttempt string
}

// errReserve marks a stop because the API requests left are below the reserve. The command
// has not run, and the step exits with exitcode.Reserve.
var errReserve = errors.New("the API reserve is reached")

// revoke ends the session's token so a copy the command made stops working. A failure is a
// warning: the command has run, and the token still expires on its own.
func (ss *sessionStep) revoke(ctx context.Context, c ci.CI, res *run.Result) {
	if ss.revoker == nil {
		return
	}
	// A cancelled run still revokes, with a short budget of its own.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := ss.revoker.RevokeSession(rctx, ss.sess); err != nil {
		res.Facts["exec.token_revoked"] = false
		msg := fmt.Sprintf("the session's token was not revoked: %v. It still expires on its own", err)
		res.AddCheck("revoke", run.StatusSkipped, msg)
		c.Annotate(ci.Warning, "exec: "+msg)
		return
	}
	res.Facts["exec.token_revoked"] = true
	res.AddCheck("revoke", run.StatusPass, "the session's token was revoked at the target")
}

// execSession prepares an exec step that names a target, or an op step, which carries its
// target from the operation and needs an operations PERMIT instead (see verifyOpsPermit).
// On any tier but ephemeral a plain step first
// checks, before any login, that a PERMIT allows this target, commit, plan and config and binds
// the step's command, and that the working tree is the PERMIT's commit. Then it logs in, runs
// the guard and asks the provider for the session's environment. Each failure adds a check to
// res and returns an error. The caller closes the session.
func (app *App) execSession(ctx context.Context, g *globals, c ci.CI, s pipeline.Step, res *run.Result) (*sessionStep, error) {
	fail := func(check string, err error) (*sessionStep, error) {
		res.AddCheck(check, run.StatusError, err.Error())
		return nil, err
	}
	proj, err := app.loadProject(g)
	if err != nil {
		return fail("config", err)
	}
	res.Provider = proj.provider.Name()
	enver, ok := proj.provider.(providers.SessionEnver)
	if !ok {
		return fail("session", fmt.Errorf("provider %s cannot hand a session to an exec step, so target %s is not allowed on it", proj.provider.Name(), s.Target))
	}
	t, err := app.targetWithLogin(proj.cfg, s.Target, s.Login)
	if err != nil {
		return fail("target", err)
	}
	res.Target = t.Name
	res.Facts["exec.target"] = t.Name
	res.Facts["exec.tier"] = t.Tier
	if s.Login != "" {
		// The name only. A login's username, key and token never reach a result.
		res.Facts["exec.login"] = s.Login
	}

	var op *opRun
	switch {
	case s.Op != "":
		if op, err = app.verifyOpsPermit(g, c, proj, t, s, res); err != nil {
			return nil, err
		}
	case t.Tier == guard.TierEphemeral:
		res.AddCheck("permit", run.StatusSkipped, fmt.Sprintf("target %s is tier %s, which needs only the guard", t.Name, guard.TierEphemeral))
	default:
		cs, err := providers.ReadChangeSet(filepath.Join(g.dir, ".glassops", "plan.json"))
		if err != nil {
			return fail("plan", err)
		}
		if err := providers.CheckDigest(g.dir, cs); err != nil {
			return fail("plan", err)
		}
		cfgSHA, err := app.configSHA256(g, proj)
		if err != nil {
			return fail("config", err)
		}
		commit, err := app.deployCommit(g, c)
		if err != nil {
			return fail("commit", err)
		}
		pm, err := app.verifyPermit(&deployOptions{}, g, proj.cfg, permit.Expect{
			TargetName:        t.Name,
			TargetID:          proj.provider.CanonicalID(t.ID),
			Commit:            commit,
			PlanSHA256:        cs.SHA256,
			ConfigSHA256:      cfgSHA,
			ChangeSetSHA256:   permit.ChangeSetDigest(cs),
			ExecCommandSHA256: permit.ExecCommandDigest(s.Exec),
			Now:               app.Now(),
			MaxTTL:            proj.cfg.Policy.TTL(),
			CanonicalID:       proj.provider.CanonicalID,
		})
		if pm.ID != "" {
			res.Facts["exec.permit_id"] = pm.ID
		}
		if err != nil {
			return fail("permit", err)
		}
		res.AddCheck("permit", run.StatusPass, fmt.Sprintf("PERMIT %s binds this command for %s at %s", pm.ID, t.Name, short(commit)))
		// The command runs from the working tree, so a script file it names is bound only
		// when the tree is the PERMIT's commit.
		if err := app.checkTree(g, pm.Commit); err != nil {
			return fail("tree", err)
		}
		res.AddCheck("tree", run.StatusPass, fmt.Sprintf("HEAD is %s and no tracked file is modified", short(pm.Commit)))
	}

	if err := app.checkPlugins(proj); err != nil {
		return fail("plugins", err)
	}

	var sess providers.Session
	if op != nil && op.read {
		// The PERMIT can be minutes old, so what gate proved about the login is proved again, and
		// the API requests left are read again, right before the command runs.
		rs, insp, err := app.readLogins(ctx, c, proj, t, op.pm, res)
		if err != nil {
			return nil, err
		}
		err = app.recheckRead(ctx, proj, t, rs, insp, op.pm, res)
		_ = insp.Close()
		if err != nil {
			_ = rs.Close()
			return nil, err
		}
		sess = rs
	} else {
		// A read-only login in a plain exec step is guarded through its inspector too.
		ls, info, err := app.connectLogin(ctx, proj.cfg, proj.provider, t)
		if err != nil {
			return fail("guard", err)
		}
		as := ""
		if s.Login != "" {
			as = " as login " + s.Login
		}
		res.AddCheck("guard", run.StatusPass, fmt.Sprintf("logged in to %s%s, tier %s, kind %s", t.Name, as, t.Tier, info.Kind))
		sess = ls
	}
	var paths map[string]string
	if op != nil && len(proj.cfg.Operations[s.Op].DataParams()) > 0 {
		// The last step before the command: the data files are copied, and the copies are
		// hashed, so what the command reads is what the PERMIT bound.
		dop := proj.cfg.Operations[s.Op]
		var cleanup func()
		paths, cleanup, err = stageDataParams(g.dir, s.Op, dop, op.params)
		if err != nil {
			_ = sess.Close()
			return fail("data", err)
		}
		op.cleanup = cleanup
		res.AddCheck("data", run.StatusPass, fmt.Sprintf("data params %s were copied and hashed again, and the command gets the copies", strings.Join(dop.DataParams(), ", ")))
	}
	stop := func(check string, err error) (*sessionStep, error) {
		if op != nil && op.cleanup != nil {
			op.cleanup()
		}
		if op != nil && op.outDir != "" {
			// Still empty, since the command never ran. A retry can make it again.
			_ = os.Remove(op.outDir)
		}
		_ = sess.Close()
		return fail(check, err)
	}
	env, err := enver.SessionEnv(sess)
	if err != nil {
		return stop("session", err)
	}
	if op != nil && op.read {
		// A read gets a fresh output folder, and its results statement names the pull request's
		// run that asked for it.
		if op.prRunAttempt, err = app.requestingAttempt(c, op.pm); err != nil {
			return stop(checkResults, err)
		}
		if op.outDir, err = makeOutputDir(g, s.Op); err != nil {
			return stop(checkResults, err)
		}
		if proj.cfg.Operations[s.Op].UsesOutput() {
			if paths == nil {
				paths = map[string]string{}
			}
			paths[config.OutputPlaceholder] = op.outDir
		}
	}
	if len(paths) > 0 {
		argv, err := proj.cfg.Operations[s.Op].CommandWithPaths(permit.Values(op.params), paths)
		if err != nil {
			return stop("data", err)
		}
		op.argv = argv
	}
	res.Facts["exec.session"] = true
	revoker, _ := proj.provider.(providers.SessionRevoker)
	return &sessionStep{sess: sess, env: env, revoker: revoker, op: op}, nil
}

// resolveOp returns the exec step an op step stands for: s with the operation's target and
// login, and its run text as Exec when run is a string. A list run is resolved later, with the
// values its PERMIT records. The step keeps Op, which is how execSession knows to ask for an
// operations PERMIT. An operation the config does not declare is an error.
func (app *App) resolveOp(g *globals, s pipeline.Step) (pipeline.Step, error) {
	proj, err := app.loadProject(g)
	if err != nil {
		return s, err
	}
	op, ok := proj.cfg.Operations[s.Op]
	if !ok {
		return s, fmt.Errorf("operation %q is not declared under operations in the config", s.Op)
	}
	s.Exec, s.Target, s.Login = op.Run, op.Target, op.Login
	return s, nil
}

// verifyOpsPermit is the permit check of an op step. Before any login it reads the PERMIT,
// refuses a target of tier ephemeral, which gate --ops refuses too, and checks that the PERMIT
// is an operations PERMIT that binds this operation, its command, this target, commit and
// config, and has not expired. It reads no plan. Then it checks that the working tree is the
// PERMIT's commit, and that each file param is the blob the PERMIT records. It adds each check to
// res and returns an error on the first failure. On success it returns the command to run,
// resolved with the values the PERMIT records and never with values from anywhere else.
func (app *App) verifyOpsPermit(g *globals, c ci.CI, proj *project, t providers.Target, s pipeline.Step, res *run.Result) (*opRun, error) {
	fail := func(check string, err error) (*opRun, error) {
		res.AddCheck(check, run.StatusError, err.Error())
		return nil, err
	}
	op, ok := proj.cfg.Operations[s.Op]
	if !ok {
		return fail("operation", fmt.Errorf("operation %q is not declared under operations in the config", s.Op))
	}
	// The step's target and login came from an earlier read of the config. They must be the
	// operation's own, which is what the PERMIT binds through the config hash.
	if op.Target != t.Name || op.Login != s.Login {
		return fail("operation", fmt.Errorf("operation %s is on target %s with login %q, and the step was resolved to target %s with login %q. Run it again", s.Op, op.Target, op.Login, t.Name, s.Login))
	}
	if t.Tier == guard.TierEphemeral {
		return fail("permit", fmt.Errorf("operation %s runs on target %s, which is tier %s. Operations are for long lived targets, and an ephemeral target needs no PERMIT, so use an exec step with a target", s.Op, t.Name, guard.TierEphemeral))
	}
	cfgSHA, err := app.configSHA256(g, proj)
	if err != nil {
		return fail("config", err)
	}
	commit, err := app.deployCommit(g, c)
	if err != nil {
		return fail("commit", err)
	}
	kind := permit.KindOperations
	if op.Read {
		kind = permit.KindRead
		// A read PERMIT is signed with Sigstore only. With another method configured, nothing
		// here could tell a real read PERMIT from one a pull request's code signed.
		if permit.Method(proj.cfg) != config.SigningSigstore {
			return fail("permit", errors.New(gateReadSigstore))
		}
	}
	verifier, err := permit.VerifierFor(permit.ForKind(proj.cfg, kind), permit.Keys{HMACKey: app.permitKey, NewHMAC: permitFuncs.signer})
	if err != nil {
		return fail("permit", err)
	}
	permitPath := s.PermitPath
	switch {
	case permitPath == "":
		permitPath = filepath.Join(g.dir, ".glassops", "permit.json")
	case !filepath.IsAbs(permitPath):
		// A step's permit key is relative to the project dir.
		permitPath = filepath.Join(g.dir, permitPath)
	}
	pm, err := permitFuncs.read(permitPath)
	if errors.Is(err, fs.ErrNotExist) {
		return fail("permit", fmt.Errorf("read PERMIT: there is no PERMIT at %s. An operation never gates itself, so run gate --ops %s first", permitPath, s.Op))
	}
	if err != nil {
		return fail("permit", fmt.Errorf("read PERMIT: %w", err))
	}
	if pm.ID != "" {
		res.Facts["exec.permit_id"] = pm.ID
	}
	res.Facts["exec.permit_kind"] = pm.KindOf()
	if op.Read {
		err = permit.VerifyRead(pm, verifier, permit.ExpectRead{
			TargetName:      t.Name,
			TargetID:        proj.provider.CanonicalID(t.ID),
			CanonicalID:     proj.provider.CanonicalID,
			Commit:          commit,
			ConfigSHA256:    cfgSHA,
			Operation:       s.Op,
			OperationConfig: &op,
			Now:             app.Now(),
			MaxTTL:          proj.cfg.Policy.Reads.TTLDuration(),
			// A PERMIT for the default branch runs only in the run that asked for it.
			Run: currentRun(c),
		})
	} else {
		err = permit.VerifyOperations(pm, verifier, permit.ExpectOps{
			TargetName:      t.Name,
			TargetID:        proj.provider.CanonicalID(t.ID),
			CanonicalID:     proj.provider.CanonicalID,
			Commit:          commit,
			ConfigSHA256:    cfgSHA,
			Operation:       s.Op,
			OperationConfig: &op,
			Now:             app.Now(),
			MaxTTL:          proj.cfg.Policy.Operations.TTLDuration(),
			// An op step always checks the run, so a PERMIT made in another run never runs here.
			Run: currentRun(c),
		})
	}
	if err != nil {
		return fail("permit", fmt.Errorf("PERMIT %s does not allow operation %s: %w", pm.ID, s.Op, err))
	}
	// The values come from the signed PERMIT only, so the command is the one gate bound.
	params := pm.OperationParams[s.Op]
	cmd, err := permit.ResolveOperation(op, params)
	if err != nil {
		return fail("permit", fmt.Errorf("PERMIT %s does not allow operation %s: %w", pm.ID, s.Op, err))
	}
	detail := fmt.Sprintf("operations PERMIT %s binds operation %s for %s at %s", pm.ID, s.Op, t.Name, short(commit))
	if op.Read {
		detail = fmt.Sprintf("read PERMIT %s binds operation %s for %s at %s, for %s", pm.ID, s.Op, t.Name, short(commit), readSubject(pm))
	}
	if len(params) > 0 {
		detail += ", with " + paramsText(params)
	}
	res.AddCheck("permit", run.StatusPass, detail)
	// The command runs from the working tree, so a script file it names is bound only when
	// the tree is the PERMIT's commit.
	if err := app.checkTree(g, pm.Commit); err != nil {
		return fail("tree", err)
	}
	res.AddCheck("tree", run.StatusPass, fmt.Sprintf("HEAD is %s and no tracked file is modified", short(pm.Commit)))
	if files := op.FileParams(); len(files) > 0 {
		if err := app.checkFileParams(g, s.Op, op, params); err != nil {
			return fail("files", err)
		}
		res.AddCheck("files", run.StatusPass, fmt.Sprintf("file params %s are the blobs the PERMIT bound", strings.Join(files, ", ")))
	}
	if files := op.DataParams(); len(files) > 0 {
		if err := checkDataParams(g, s.Op, op, params); err != nil {
			return fail("data", err)
		}
		res.AddCheck("data", run.StatusPass, fmt.Sprintf("data params %s are the files the PERMIT bound", strings.Join(files, ", ")))
	}
	if cmd.Argv != nil {
		// Windows runs a .cmd or .bat program through cmd.exe, so a value with cmd.exe syntax in
		// it is refused here, before any login.
		if err := checkBatchArgv(g.dir, cmd.Argv); err != nil {
			return fail("argv", err)
		}
	}
	return &opRun{cmd: cmd, params: params, read: op.Read, pm: pm}, nil
}

// readLogins is the login and guard of an op step that runs a read operation. First, with no
// login, the PERMIT must carry a read-only proof, its pull request, or for the default branch the
// event of this run, is checked again, and the login must be read only in the config. Then the inspector logs in and passes the full guard,
// and the read login is guarded through it, as connectRead says: a least-privilege read login
// often cannot read the target's own record. It returns both sessions, which the caller closes,
// and adds each check to res.
func (app *App) readLogins(ctx context.Context, c ci.CI, proj *project, t providers.Target, pm permit.Permit, res *run.Result) (sess, insp providers.Session, err error) {
	fail := func(check string, err error) (providers.Session, providers.Session, error) {
		res.AddCheck(check, run.StatusError, err.Error())
		return nil, nil, err
	}
	if pm.ReadOnly == nil {
		return fail("read_only", errors.New("the PERMIT records no read-only proof"))
	}
	if pm.DefaultBranch != nil {
		err = recheckReadEvent(c, pm, res)
	} else {
		err = app.recheckPullRequest(ctx, c, proj.cfg, pm, res)
	}
	if err != nil {
		return nil, nil, err
	}
	if !isReadOnlyLogin(proj.cfg, t) {
		return fail("read_only", fmt.Errorf("login %q of target %s is not read only in the config", t.Login, t.Name))
	}
	insp, inspInfo, inspectorName, err := app.connectInspector(ctx, proj.cfg, proj.provider, t)
	if err != nil {
		return fail("guard.inspector", err)
	}
	res.AddCheck("guard.inspector", run.StatusPass, fmt.Sprintf("logged in to %s as inspector login %s, tier %s, kind %s", t.Name, inspectorName, t.Tier, inspInfo.Kind))
	sess, info, err := app.connectRead(ctx, proj.provider, t, inspInfo)
	if err != nil {
		_ = insp.Close()
		return fail("guard", err)
	}
	res.AddCheck("guard", run.StatusPass, fmt.Sprintf("logged in to %s as login %s, tier %s, kind %s, the Id from the login and the kind from inspector login %s", t.Name, t.Login, t.Tier, info.Kind, inspectorName))
	return sess, insp, nil
}

// recheckRead is the check an op step makes of a read operation, after readLogins and right
// before the command runs. The inspector login reads what the read login can change, and the
// result must still be what the PERMIT recorded, so a class whose body changed after gate, a new
// class or a new permission stops the run. Then it reads the API requests left, and stops with
// errReserve when they are below the reserve. It adds each check to res.
func (app *App) recheckRead(ctx context.Context, proj *project, t providers.Target, sess, insp providers.Session, pm permit.Permit, res *run.Result) error {
	fail := func(check string, err error) error {
		res.AddCheck(check, run.StatusError, err.Error())
		return err
	}
	ct := proj.cfg.Targets[t.Name]
	ro, _ := ct.LoginReadOnly(t.Login)

	f, err := inspectLogin(ctx, proj.provider, insp, sess)
	if err != nil {
		return fail("read_only", err)
	}
	rp := judgeReadOnly(t.Login, ro, f)
	for _, ch := range rp.checks {
		if ch.Outcome.Denies() {
			return fail(ch.Rule, errors.New(ch.Detail))
		}
	}
	if diffs := sameProof(*pm.ReadOnly, rp.proof); len(diffs) > 0 {
		return fail("read_only", fmt.Errorf("what login %s can change differs from what the PERMIT recorded at gate: %s", t.Login, strings.Join(diffs, ", ")))
	}
	res.AddCheck("read_only", run.StatusPass, fmt.Sprintf("login %s can still change nothing the PERMIT did not record, and %d code bodies match their hashes", t.Login, len(pm.ReadOnly.Code)))

	r, reached, err := readReserve(ctx, proj.provider, ct, t.Login, insp)
	switch {
	case err != nil:
		return fail(checkReserve, err)
	case r == nil:
		return nil
	case reached:
		res.AddCheck(checkReserve, run.StatusFail, r.Detail+". Nothing ran")
		return errReserve
	}
	res.AddCheck(checkReserve, run.StatusPass, r.Detail)
	return nil
}

// protectedEnv names the variables a command that holds a session must never see: the PERMIT
// key, and the two GitHub Actions variables that request an OIDC token. Under Sigstore signing
// that token is what signs a PERMIT, so with either a command could sign its own.
var protectedEnv = salesforce.ProtectedEnv

// withoutProtectedEnv drops every variable in protectedEnv from env, so a command that holds a
// session can never sign its own PERMIT.
func withoutProtectedEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, p := range protectedEnv {
			if strings.EqualFold(k, p) {
				drop = true
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}
