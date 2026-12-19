package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/opresults"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/pipeline"
	"github.com/glassops-platform/glassops/internal/core/redact"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/core/telemetry"
	"github.com/glassops-platform/glassops/internal/providers"
)

// telemetryExport sends the finished run record when telemetry is configured. Tests replace
// it.
var telemetryExport = telemetry.Export

// ResultsDirEnv is the variable an exec step reads to find the results dir.
const ResultsDirEnv = "GLASSOPS_RESULTS_DIR"

type runOptions struct {
	dryRun bool
}

func newRunCommand(app *App, g *globals) *cobra.Command {
	o := &runOptions{}
	cmd := &cobra.Command{
		Use:   "run <pipeline>",
		Short: "Run a pipeline from glassops.yaml",
		Long: "run runs the steps of one pipeline in order in this process. A step's when decides\n" +
			"whether it runs after an earlier step failed: success (the default) runs only when\n" +
			"nothing before failed, failure runs only when something did, always runs anyway.\n" +
			"After plan writes an empty plan, later steps run only with when always. An exec\n" +
			"step runs its run command with sh -c in the project dir, with " + ResultsDirEnv + "\n" +
			"set, and writes exec.<n>.json. A zero exit passes and any other exit fails. Every\n" +
			"step gets this run's --dir, --config, --results-dir and --ci. Before the first\n" +
			"step, glassops results from an earlier run are removed from the results dir, and\n" +
			"other files there are kept. The exit code is the worst of all steps. A cancel\n" +
			"stops the current step and still runs the when always steps. With --dry-run it\n" +
			"prints the steps without running them or removing anything.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return app.runPipeline(cmd.Context(), g, o, args[0])
		},
	}
	cmd.Flags().BoolVar(&o.dryRun, "dry-run", false, "print the steps without running them")
	return cmd
}

// shellRunner runs an exec step's command and returns its exit status. A command that
// cannot be started, or that was stopped by a signal or a cancel, returns an error. Tests
// replace it.
var shellRunner = func(ctx context.Context, dir string, env []string, command string, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// A child that keeps the output pipes open after a cancel cannot hold the run forever.
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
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

// cleanupTimeout bounds each when: always step after a cancel. Tests shorten it.
var cleanupTimeout = pipeline.DefaultCleanupTimeout

func (app *App) runPipeline(ctx context.Context, g *globals, o *runOptions, name string) error {
	proj, err := app.loadProject(g)
	if err != nil {
		return err
	}
	steps, err := pipeline.Resolve(proj.cfg, name)
	if err != nil {
		return &exitcode.ExitError{Code: exitcode.Error, Err: fmt.Errorf("pipeline %s: %w", name, err)}
	}
	globalArgs := g.args()
	if level := app.chosenTestLevel(g); level != "" {
		// Every glassops step gets the level the run chose, so they all agree on it.
		globalArgs = append(globalArgs, "--test-level="+level)
	}

	if o.dryRun {
		fmt.Fprintf(app.Stdout, "pipeline %s, %d steps, each glassops step also gets: %s\n", name, len(steps), strings.Join(globalArgs, " "))
		for _, s := range steps {
			if s.IsExec() && s.Op != "" {
				fmt.Fprintf(app.Stdout, "%2d. [%s] exec: operation %s%s (result exec.%d.json)\n", s.Index, s.When, s.Op, describeOp(proj.cfg, s.Op), s.ExecN)
				continue
			}
			if s.IsExec() {
				on := ""
				if s.Target != "" {
					on = " logged in to " + s.Target
					if s.Login != "" {
						on += " as login " + s.Login
					}
				}
				fmt.Fprintf(app.Stdout, "%2d. [%s] exec: sh -c %q%s (result exec.%d.json)\n", s.Index, s.When, s.Exec, on, s.ExecN)
				continue
			}
			fmt.Fprintf(app.Stdout, "%2d. [%s] glassops %s\n", s.Index, s.When, strings.Join(s.Argv, " "))
		}
		return nil
	}

	c, err := app.detectCI(g)
	if err != nil {
		return &exitcode.ExitError{Code: exitcode.Error, Err: err}
	}
	res := run.New("run", app.Now)
	res.Provider = proj.provider.Name()
	res.Facts["run.pipeline"] = name

	// Results from an earlier run would read as evidence of this one, for example to a
	// report step, so they go before the first step runs.
	removed, err := removeStaleResults(g.results())
	if err != nil {
		return &exitcode.ExitError{Code: exitcode.Error, Err: fmt.Errorf("remove stale results: %w", err)}
	}
	res.Facts["run.stale_removed"] = removed

	total := len(steps)
	r := &pipeline.Runner{
		Command: app.Execute,
		Globals: globalArgs,
		Exec: func(ctx context.Context, s pipeline.Step) (int, string) {
			return app.execStep(ctx, g, c, s)
		},
		PlanEmpty: func() (bool, error) {
			cs, err := providers.ReadChangeSet(filepath.Join(g.dir, ".glassops", "plan.json"))
			if err != nil {
				return false, fmt.Errorf("read the plan the plan step wrote: %w", err)
			}
			return cs.Empty, nil
		},
		PolicyOnly: func() bool {
			cs, err := providers.ReadChangeSet(filepath.Join(g.dir, ".glassops", "plan.json"))
			return err == nil && cs.Empty && cs.PolicyOnly
		},
		Before: func(s pipeline.Step) {
			fmt.Fprintf(app.Stdout, "==> [%d/%d] %s\n", s.Index, total, stepLabel(s))
		},
		Skipped: func(s pipeline.Step, reason string) {
			fmt.Fprintf(app.Stdout, "==> [%d/%d] %s: skipped, %s\n", s.Index, total, stepLabel(s), reason)
		},
		Now:            app.Now,
		CleanupTimeout: cleanupTimeout,
	}
	out := r.Run(ctx, steps)

	res.Facts["run.steps"] = out.Records
	res.Facts["run.exit_code"] = out.Exit
	res.Facts["run.empty_plan"] = out.EmptyPlan
	res.Facts["run.policy_only"] = out.PolicyOnly
	res.Facts["run.cancelled"] = out.Cancelled
	for _, rec := range out.Records {
		res.AddCheck(fmt.Sprintf("step.%d.%s", rec.Index, rec.Step), recordStatus(rec), recordDetail(rec))
		if rec.Result != "" {
			res.Artifacts = append(res.Artifacts, rec.Result)
		}
	}
	if out.Cancelled {
		res.AddError(errors.New("the run was cancelled"))
	}
	// The run's status follows the worst exit code, so the run exits with that code.
	res.Degrade(exitStatus(out.Exit))
	err = app.finish(res, c, g)
	if out.Exit == exitcode.AgentInactive {
		err = &exitcode.ExitError{Code: exitcode.AgentInactive, Err: errAgentInactive}
	}
	// Export runs after the record is written. A failed export only warns, so it never
	// changes the exit code.
	if proj.cfg.Telemetry.Enabled() {
		if xerr := telemetryExport(ctx, proj.cfg, res); xerr != nil {
			c.Annotate(ci.Warning, "run: telemetry export failed: "+xerr.Error())
		}
	}
	return err
}

// describeOp is what a dry run adds to an op step: the operation's command, target and login,
// or a note that the config declares no such operation.
func describeOp(cfg *config.Config, name string) string {
	op, ok := cfg.Operations[name]
	if !ok {
		return " (not declared in operations)"
	}
	d := fmt.Sprintf(": sh -c %q logged in to %s", op.Run, op.Target)
	if op.IsList() {
		d = fmt.Sprintf(": argv %s logged in to %s", argvText(op.Argv), op.Target)
		if names := sortedNames(op.Params); len(names) > 0 {
			d = fmt.Sprintf(": argv %s, values from the PERMIT for %s, logged in to %s", argvText(op.Argv), strings.Join(names, ", "), op.Target)
		}
	}
	if op.Login != "" {
		d += " as login " + op.Login
	}
	return d
}

// removeStaleResults removes the glassops results an earlier run left in dir: run.json and
// every *.json file whose schema is the result schema. It does not recurse and leaves every
// other file, such as SARIF or JUnit, alone. A missing dir removes nothing. It returns how
// many files it removed.
func removeStaleResults(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		if name != "run.json" && !isResultFile(path) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// isResultFile reports whether path holds JSON whose schema is the result schema.
func isResultFile(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var head struct {
		Schema string `json:"schema"`
	}
	return json.Unmarshal(data, &head) == nil && head.Schema == run.Schema
}

// args are the global flags in the form every step receives, so each one reads the same
// project and writes to the same results dir as the run. The = form keeps an empty value
// as one argument.
func (g *globals) args() []string {
	return []string{
		"--dir=" + g.dir,
		"--config=" + g.configPath,
		"--results-dir=" + g.resultsDir,
		"--ci=" + g.ciName,
	}
}

// execStep runs one exec step with sh -c in the project dir and writes exec.<n>.json. It
// returns the exit code and the result path.
func (app *App) execStep(ctx context.Context, g *globals, c ci.CI, s pipeline.Step) (int, string) {
	step := fmt.Sprintf("exec.%d", s.ExecN)
	res := run.New(step, app.Now)
	res.Facts["exec.index"] = s.Index
	path := filepath.Join(g.results(), step+".json")
	return app.runExec(ctx, g, c, s, res), path
}

// runExec runs the command of an exec step, or of the operation an op step or glassops op
// names, and writes res. It returns the exit code.
func (app *App) runExec(ctx context.Context, g *globals, c ci.CI, s pipeline.Step, res *run.Result) int {
	if s.Op != "" {
		// An op step takes its target, command and login from operations.<name>. From here
		// it runs the same path as a step that names a target, under an operations PERMIT.
		res.Facts["exec.op"] = s.Op
		resolved, err := app.resolveOp(g, s)
		if err != nil {
			res.AddCheck("operation", run.StatusError, err.Error())
			return app.finishCode(res, c, g)
		}
		s = resolved
	}
	// The label names the command in check details: the run text, or the operation's name for
	// a list run, whose arguments are known only once its PERMIT is read.
	label := s.Exec
	if label == "" {
		label = "operation " + s.Op
	} else {
		res.Facts["exec.run"] = s.Exec
	}

	results, err := filepath.Abs(g.results())
	if err == nil {
		err = os.MkdirAll(results, 0o755)
	}
	if err != nil {
		res.AddCheck("command", run.StatusError, fmt.Sprintf("%s: results dir: %v", label, err))
		return app.finishCode(res, c, g)
	}
	// The exec step sees the process environment, not app.Getenv, because App has no way
	// to list the environment. Tests replace shellRunner instead.
	env := append(os.Environ(), ResultsDirEnv+"="+results)
	runner := shellRunner
	var stdout, stderr io.Writer = app.Stdout, app.Stderr
	var afterCommand func()
	var argv []string
	var readOp *opRun
	if s.Target != "" {
		ss, err := app.execSession(ctx, g, c, s, res)
		if errors.Is(err, errReserve) {
			// A refusal to start, not a failure. The code tells a workflow to fall back.
			_ = app.finishCode(res, c, g)
			return exitcode.Reserve
		}
		if err != nil {
			return app.finishCode(res, c, g)
		}
		if ss.op != nil {
			if ss.op.cleanup != nil {
				defer ss.op.cleanup()
			}
			if len(ss.op.params) > 0 {
				res.Facts["op.params"] = permit.Values(ss.op.params)
			}
			if ss.op.cmd.Argv != nil {
				argv = ss.op.cmd.Argv
				label = argvText(argv)
				res.Facts["exec.argv"] = argv
				if ss.op.argv != nil {
					// Only the paths of the data file copies and of the output folder differ, and
					// the digest is the bound one.
					argv = ss.op.argv
				}
				res.Facts["exec.argv_sha256"] = ss.op.cmd.Digest
			}
		}
		if ss.op != nil && ss.op.read {
			readOp = ss.op
			env = append(env, opresults.OutputEnv+"="+ss.op.outDir)
		}
		defer func() { _ = ss.sess.Close() }()
		// The session's variables come last, so they win over any the job already set.
		env = append(withoutProtectedEnv(env), ss.env...)
		ow, ew := redact.NewLineWriter(app.Stdout), redact.NewLineWriter(app.Stderr)
		stdout, stderr = ow, ew
		// After the command, whatever its exit: flush the masked output, then end the token
		// so nothing the command copied outlives the step.
		afterCommand = func() {
			_ = ow.Close()
			_ = ew.Close()
			ss.revoke(ctx, c, res)
		}
		runner = sessionShellRunner
	}
	var code int
	started := app.Now()
	if argv != nil {
		// A list run goes to the program as an argument list. No shell reads the values.
		code, err = sessionArgvRunner(ctx, g.dir, env, argv, stdout, stderr)
	} else {
		code, err = runner(ctx, g.dir, env, s.Exec, stdout, stderr)
	}
	if afterCommand != nil {
		afterCommand()
	}
	if err != nil {
		res.AddCheck("command", run.StatusError, fmt.Sprintf("%s: %v", label, err))
		return app.finishCode(res, c, g)
	}
	res.Facts["exec.exit_code"] = code
	res.AddCheck("command", execStatus(code), fmt.Sprintf("%s: exit %d", label, code))
	if readOp != nil {
		app.readResults(ctx, g, c, s, readOp, res, started, code)
	}
	return app.finishCode(res, c, g)
}

// finishCode is finish for a step inside run. It prints any error and returns only the
// exit code, which is all the runner needs.
func (app *App) finishCode(res *run.Result, c ci.CI, g *globals) int {
	err := app.finish(res, c, g)
	if err == nil {
		return exitcode.OK
	}
	var ee *exitcode.ExitError
	if errors.As(err, &ee) {
		if ee.Err != nil {
			printErr(app.Stderr, ee.Err)
		}
		return ee.Code
	}
	printErr(app.Stderr, err)
	return exitcode.Error
}

// execStatus reads an exec command's exit status the way check reads a script's: 0 pass,
// any other exit a fail. A command that could not start, was killed by a signal or was
// cancelled never gets here, it is an error.
func execStatus(code int) run.Status {
	if code == 0 {
		return run.StatusPass
	}
	return run.StatusFail
}

func exitStatus(code int) run.Status {
	switch code {
	case exitcode.OK:
		return run.StatusPass
	case exitcode.Fail:
		return run.StatusFail
	}
	return run.StatusError
}

func recordStatus(rec pipeline.Record) run.Status {
	if rec.Skipped {
		return run.StatusSkipped
	}
	if rec.Error != "" {
		return run.StatusError
	}
	return exitStatus(*rec.ExitCode)
}

func recordDetail(rec pipeline.Record) string {
	if rec.Skipped {
		return "skipped, " + rec.SkipReason
	}
	d := fmt.Sprintf("exit %d in %s", *rec.ExitCode, time.Duration(rec.DurationMS)*time.Millisecond)
	if rec.Error != "" {
		d += ", " + rec.Error
	}
	return d
}

func stepLabel(s pipeline.Step) string {
	if s.IsExec() && s.Op != "" {
		return fmt.Sprintf("exec.%d: operation %s", s.ExecN, s.Op)
	}
	if s.IsExec() {
		return fmt.Sprintf("exec.%d: %s", s.ExecN, s.Exec)
	}
	return strings.Join(s.Argv, " ")
}
