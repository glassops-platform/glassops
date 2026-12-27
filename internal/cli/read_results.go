package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/opresults"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/pipeline"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// checkResults is the check of a read operation's output folder and results statement.
const checkResults = "results"

// requestingAttempt returns the attempt of the pull request's run that requested the read,
// from the workflow_run event GitHub wrote for this job. The event's run must be the one the
// PERMIT records. It returns "" when the payload carries no attempt, and for a read for the
// default branch, which no other run requested.
func (app *App) requestingAttempt(c ci.CI, pm permit.Permit) (string, error) {
	if pm.DefaultBranch != nil {
		return "", nil
	}
	wr, why := readWorkflowRun(c.Context().Event, app.Getenv("GITHUB_EVENT_PATH"))
	if why != "" {
		return "", fmt.Errorf("the results statement names the pull request's run that asked for this read, and it cannot be read: %s", why)
	}
	if pm.PullRequest != nil && pm.PullRequest.RunID != "" && strconv.FormatInt(wr.ID, 10) != pm.PullRequest.RunID {
		return "", fmt.Errorf("this job was started by workflow run %d, and PERMIT %s was made for workflow run %s", wr.ID, pm.ID, pm.PullRequest.RunID)
	}
	if wr.RunAttempt <= 0 {
		return "", nil
	}
	return strconv.FormatInt(wr.RunAttempt, 10), nil
}

// makeOutputDir makes the empty output folder of read operation op in the results folder and
// returns its absolute path. A folder or file already there is refused, because what an
// earlier run left would enter the statement.
func makeOutputDir(g *globals, op string) (string, error) {
	results, err := filepath.Abs(g.results())
	if err != nil {
		return "", fmt.Errorf("results dir: %v", err)
	}
	if err := os.MkdirAll(results, 0o755); err != nil {
		return "", fmt.Errorf("results dir: %v", err)
	}
	dir := filepath.Join(results, opresults.OutputName(op))
	// An earlier run's folder, statement or bundle is refused, so nothing it left can pass for
	// this run's.
	for _, p := range []string{dir, filepath.Join(results, opresults.StatementName(op)), filepath.Join(results, opresults.BundleName(op))} {
		if _, err := os.Lstat(p); err == nil {
			return "", fmt.Errorf("%s already exists. What an earlier run left would pass for this read's results, so remove it or use a fresh results folder", p)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%s: %v", p, err)
		}
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", fmt.Errorf("the output folder %s: %v", dir, err)
	}
	return dir, nil
}

// removeResults removes the statement and bundle of operation op next to its output folder. They
// did not exist before the command ran, so any found when no statement is signed were written by
// the command, or are half of a failed write.
func removeResults(outDir, op string) {
	dir := filepath.Dir(outDir)
	_ = os.Remove(filepath.Join(dir, opresults.StatementName(op)))
	_ = os.Remove(filepath.Join(dir, opresults.BundleName(op)))
}

// readResults signs the results statement of a read operation that exited 0, and adds the
// results check to res. A command that exited with any other code gets no statement. A walk or
// signing failure is an error, so the step exits 2 and the output is left unsigned. When no
// statement is signed, no statement or bundle is left on disk.
func (app *App) readResults(ctx context.Context, g *globals, c ci.CI, s pipeline.Step, op *opRun, res *run.Result, started time.Time, code int) {
	finished := app.Now()
	if code != 0 {
		removeResults(op.outDir, s.Op)
		res.AddCheck(checkResults, run.StatusSkipped, fmt.Sprintf("the command exited %d, so no results statement was signed, and nothing vouches for what is in %s", code, op.outDir))
		return
	}
	detail, err := app.writeReadResults(ctx, g, c, s, op, res, started, finished, code)
	if err != nil {
		removeResults(op.outDir, s.Op)
		res.AddCheck(checkResults, run.StatusError, fmt.Sprintf("%v. The files in %s are not vouched for", err, op.outDir))
		return
	}
	res.AddCheck(checkResults, run.StatusPass, detail)
}

func (app *App) writeReadResults(ctx context.Context, g *globals, c ci.CI, s pipeline.Step, op *opRun, res *run.Result, started, finished time.Time, code int) (string, error) {
	files, err := opresults.Walk(op.outDir)
	if err != nil {
		return "", fmt.Errorf("the output folder cannot be listed: %w", err)
	}
	digest, err := permit.Digest(op.pm)
	if err != nil {
		return "", err
	}
	st := opresults.Statement{
		Schema:          opresults.Schema,
		Operation:       s.Op,
		GlassOpsVersion: app.Version,
		Permit:          opresults.PermitRef{ID: op.pm.ID, Kind: op.pm.KindOf(), SHA256: digest},
		Request:         opresults.Request{ArgvSHA256: op.cmd.Digest, Params: op.params},
		// The org Id is the PERMIT's, which the guard checked this step's login against.
		Target:     opresults.Target{Name: op.pm.Target.Name, ID: op.pm.Target.ID, Login: s.Login},
		StartedAt:  started,
		FinishedAt: finished,
		ExitCode:   code,
		Files:      files,
	}
	if pr := op.pm.PullRequest; pr != nil {
		st.PullRequest = &opresults.PullRequest{Number: pr.Number, HeadSHA: pr.HeadSHA, RunID: pr.RunID, RunAttempt: op.prRunAttempt}
	}
	if db := op.pm.DefaultBranch; db != nil {
		st.Schema = opresults.SchemaDefaultBranch
		st.DefaultBranch = &opresults.DefaultBranch{Name: db.Name, Commit: op.pm.Commit, Event: db.Event}
	}
	if r := currentRun(c); r != nil {
		st.Run = &opresults.Run{CI: r.CI, Repository: r.Repository, ID: r.ID, Attempt: c.Context().RunAttempt}
	}
	canon, err := opresults.Canonical(st)
	if err != nil {
		return "", err
	}

	proj, err := app.loadProject(g)
	if err != nil {
		return "", err
	}
	cfg := permit.ForKind(proj.cfg, permit.KindRead)
	signer, err := permit.SignerFor(cfg, permit.Keys{HMACKey: func() ([]byte, error) { return nil, errors.New(gateReadSigstore) }})
	if err != nil {
		return "", fmt.Errorf("the results statement cannot be signed: %w", err)
	}
	value, err := app.signStatement(ctx, res, canon, signer, proj.cfg.Policy.Permit.SignWaitDuration())
	if err != nil {
		return "", err
	}
	bundle, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return "", errors.New("the signature is not valid base64")
	}

	dir := filepath.Dir(op.outDir)
	statementPath := filepath.Join(dir, opresults.StatementName(s.Op))
	if err := os.WriteFile(statementPath, canon, 0o644); err != nil {
		return "", fmt.Errorf("write the results statement: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, opresults.BundleName(s.Op)), bundle, 0o644); err != nil {
		return "", fmt.Errorf("write the results statement's bundle: %w", err)
	}
	var bytes int64
	for _, f := range files {
		bytes += f.Size
	}
	sum := sha256.Sum256(canon)
	res.Facts["op.results_sha256"] = hex.EncodeToString(sum[:])
	res.Facts["op.results_files"] = len(files)
	res.Facts["op.results_bytes"] = bytes
	res.Artifacts = append(res.Artifacts, statementPath)
	return fmt.Sprintf("signed %s for %d files, %d bytes, in %s as %s", opresults.StatementName(s.Op), len(files), bytes, opresults.OutputName(s.Op), cfg.Policy.Permit.Identity), nil
}

// signStatement signs data. With wait 0, or a failure that would repeat, it signs once.
// Otherwise it tries again after 15s, 30s, 1m and so on up to 5m apart while wait, counted from
// the first try, has not gone by, as gate does for a PERMIT.
func (app *App) signStatement(ctx context.Context, res *run.Result, data []byte, signer permit.Signer, wait time.Duration) (string, error) {
	start := app.Now()
	gap := signFirstGap
	for try := 1; ; try++ {
		value, err := signer.Sign(data)
		if err == nil {
			if try > 1 {
				res.Facts["op.results_sign_tries"] = try
			}
			return value, nil
		}
		if wait <= 0 || !retryableSign(err) || app.Now().Add(gap).After(start.Add(wait)) {
			res.Facts["op.results_sign_tries"] = try
			if out, ok := permit.CosignOutput(err); ok {
				res.Facts["op.results_sign_output"] = out
			}
			return "", fmt.Errorf("the results statement was not signed: %w", err)
		}
		fmt.Fprintf(app.Stderr, "glassops: signing try %d of the results statement failed: %s. Trying again in %s\n", try, oneLine(err.Error()), gap)
		if serr := gateSleep(ctx, gap); serr != nil {
			return "", fmt.Errorf("the results statement was not signed, the run stopped: %v", serr)
		}
		gap = min(gap*2, signMaxGap)
	}
}

type verifyResultsOptions struct {
	bundle, dir, permit, prHead string
	pr                          int
	// defaultBranch requires a statement for the default branch, and on GitHub from this run.
	defaultBranch bool
	// The flags given, so a flag given an empty value, such as an unset variable, is refused
	// and never read as a check left off.
	permitSet, prSet, prHeadSet bool
}

func newEvidenceVerifyResultsCommand(app *App, g *globals) *cobra.Command {
	o := &verifyResultsOptions{}
	cmd := &cobra.Command{
		Use:   "verify-results <statement>",
		Short: "Check a read operation's signed results statement and its output folder",
		Long: "evidence verify-results checks the results statement glassops op signed for a read\n" +
			"operation. The Sigstore signature must be by the identity that signs read PERMITs in\n" +
			"glassops.yaml, from the pinned repository. Every file in the output folder must be in\n" +
			"the statement with the same SHA-256 and size, and the folder must hold no other file.\n" +
			"--permit, --pr and --pr-head also tie the statement to a PERMIT file and a pull request.\n" +
			"--default-branch requires a read made for the default branch, and in a GitHub Actions\n" +
			"run one made in this same run.\n" +
			"It never logs in and writes no result file. It exits 0 when everything matches, 1 when\n" +
			"something does not, and 2 when a file cannot be read or the config is not set up for it.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f := cmd.Flags()
			o.permitSet, o.prSet, o.prHeadSet = f.Changed("permit"), f.Changed("pr"), f.Changed("pr-head")
			return app.verifyResults(g, args[0], o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.bundle, "bundle", "", "the signature bundle (default: the statement's name with .sigstore.json in place of .json)")
	f.StringVar(&o.dir, "output", "", "the output folder (default: op.<name>.out next to the statement)")
	f.StringVar(&o.permit, "permit", "", "a PERMIT file the statement must name, by id and by the SHA-256 of its signed bytes")
	f.IntVar(&o.pr, "pr", 0, "the pull request number the statement must be for")
	f.StringVar(&o.prHead, "pr-head", "", "the pull request head commit the statement must be for")
	f.BoolVar(&o.defaultBranch, "default-branch", false, "require a statement of a read for the default branch, made in this GitHub Actions run when there is one")
	return cmd
}

// verifyResults is glassops evidence verify-results.
func (app *App) verifyResults(g *globals, path string, o *verifyResultsOptions) error {
	var problems []string
	stop := func(err error) error {
		// What already failed is printed too, so the output is whole.
		for _, p := range problems {
			fmt.Fprintf(app.Stdout, "fail     %s\n", oneLine(p))
		}
		return &exitcode.ExitError{Code: exitcode.Error, Err: err}
	}
	switch {
	case o.permitSet && strings.TrimSpace(o.permit) == "":
		return stop(errors.New("--permit was given an empty path"))
	case o.prSet && o.pr <= 0:
		return stop(fmt.Errorf("--pr %d is not a pull request number", o.pr))
	case o.prHeadSet && strings.TrimSpace(o.prHead) == "":
		return stop(errors.New("--pr-head was given an empty commit"))
	case o.defaultBranch && (o.prSet || o.prHeadSet):
		return stop(errors.New("--default-branch asks for a read for the default branch, and --pr and --pr-head for one for a pull request, so give only one"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return stop(fmt.Errorf("read the statement: %w", err))
	}
	proj, err := app.loadProject(g)
	if err != nil {
		return err
	}
	if permit.Method(proj.cfg) != config.SigningSigstore {
		return stop(errors.New("results statements are signed with Sigstore only, and policy.permit.signing is not sigstore"))
	}
	cfg := permit.ForKind(proj.cfg, permit.KindRead)
	verifier, err := permit.VerifierFor(cfg, permit.Keys{HMACKey: func() ([]byte, error) { return nil, errors.New(gateReadSigstore) }})
	if err != nil {
		return stop(err)
	}
	bundlePath := o.bundle
	if bundlePath == "" {
		bundlePath = strings.TrimSuffix(path, ".json") + ".sigstore.json"
	}
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		return stop(fmt.Errorf("read the bundle: %w", err))
	}
	if err := verifier.Verify(data, base64.StdEncoding.EncodeToString(bundle)); err != nil {
		problems = append(problems, fmt.Sprintf("signature: %v", err))
	} else {
		fmt.Fprintf(app.Stdout, "pass     signature  signed by %s\n", cfg.Policy.Permit.Identity)
	}

	st, err := opresults.Parse(data)
	if err != nil {
		problems = append(problems, fmt.Sprintf("statement: %v", err))
		return app.verifyResultsEnd(problems)
	}
	dir := o.dir
	if dir == "" {
		dir = filepath.Join(filepath.Dir(path), opresults.OutputName(st.Operation))
	}
	got, err := opresults.Walk(dir)
	if err != nil {
		return stop(fmt.Errorf("the output folder: %w", err))
	}
	if diffs := opresults.Compare(st.Files, got); len(diffs) > 0 {
		problems = append(problems, "files: "+strings.Join(diffs, ", "))
	} else {
		fmt.Fprintf(app.Stdout, "pass     files      %d files in %s match the statement\n", len(got), dir)
	}

	if o.permitSet {
		p, err := permit.Read(o.permit)
		if err != nil {
			return stop(fmt.Errorf("read the PERMIT: %w", err))
		}
		digest, err := permit.Digest(p)
		switch {
		case err != nil:
			return stop(err)
		case p.ID != st.Permit.ID || digest != st.Permit.SHA256:
			problems = append(problems, fmt.Sprintf("permit: the statement names PERMIT %s (%s), and %s is PERMIT %s (%s)", st.Permit.ID, short(st.Permit.SHA256), o.permit, p.ID, short(digest)))
		default:
			fmt.Fprintf(app.Stdout, "pass     permit     PERMIT %s\n", p.ID)
		}
	}
	if st.DefaultBranch != nil {
		if o.prSet || o.prHeadSet {
			problems = append(problems, fmt.Sprintf("pull_request: the statement is for the default branch %s, not for a pull request", st.DefaultBranch.Name))
			return app.verifyResultsEnd(problems)
		}
		problem, err := app.checkBranchStatement(g, st, o.defaultBranch)
		if err != nil {
			return stop(err)
		}
		if problem != "" {
			problems = append(problems, problem)
		}
		return app.verifyResultsEnd(problems)
	}
	if o.defaultBranch {
		problems = append(problems, fmt.Sprintf("default_branch: the statement is for pull request %d, not for the default branch", st.PullRequest.Number))
		return app.verifyResultsEnd(problems)
	}
	if !o.prSet && !o.prHeadSet {
		fmt.Fprintf(app.Stdout, "info     pull_request %d at %s, not checked without --pr and --pr-head\n", st.PullRequest.Number, short(st.PullRequest.HeadSHA))
	}
	prOK := true
	if o.prSet && st.PullRequest.Number != o.pr {
		prOK = false
		problems = append(problems, fmt.Sprintf("pull_request: the statement is for pull request %d, not %d", st.PullRequest.Number, o.pr))
	}
	if o.prHeadSet && st.PullRequest.HeadSHA != o.prHead {
		prOK = false
		problems = append(problems, fmt.Sprintf("pull_request: the statement is for head %s, not %s", st.PullRequest.HeadSHA, o.prHead))
	}
	if (o.prSet || o.prHeadSet) && prOK {
		fmt.Fprintf(app.Stdout, "pass     pull_request %d at %s\n", st.PullRequest.Number, short(st.PullRequest.HeadSHA))
	}
	return app.verifyResultsEnd(problems)
}

func (app *App) verifyResultsEnd(problems []string) error {
	if len(problems) == 0 {
		fmt.Fprintln(app.Stdout, "verify-results: pass")
		return nil
	}
	for _, p := range problems {
		fmt.Fprintf(app.Stdout, "fail     %s\n", oneLine(p))
	}
	fmt.Fprintln(app.Stdout, "verify-results: fail")
	return &exitcode.ExitError{Code: exitcode.Fail}
}
