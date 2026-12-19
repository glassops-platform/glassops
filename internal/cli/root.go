package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
)

// globals are the flags every command shares.
type globals struct {
	dir        string
	configPath string
	resultsDir string
	ciName     string
	// testLevel is --test-level. chosenTestLevel reads it, with GLASSOPS_TEST_LEVEL as the
	// fallback.
	testLevel string
}

func (g *globals) results() string {
	if g.resultsDir != "" {
		return g.resultsDir
	}
	return filepath.Join(g.dir, ".glassops", "results")
}

// NewRootCommand builds the command tree.
func NewRootCommand(app *App) *cobra.Command {
	g := &globals{}
	root := &cobra.Command{
		Use:   "glassops",
		Short: "Governed delivery pipelines that run the same in any CI or on a laptop",
		Long: "glassops runs each delivery step as its own command. Every command writes a\n" +
			"result to .glassops/results/ and exits 0 on pass, 1 on a policy or check\n" +
			"failure, and 2 on a tool or infrastructure error.",
		Version:       app.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(app.Stdout)
	root.SetErr(app.Stderr)

	pf := root.PersistentFlags()
	pf.StringVar(&g.dir, "dir", ".", "project root")
	pf.StringVar(&g.configPath, "config", "", "config file (default <dir>/glassops.yaml)")
	pf.StringVar(&g.resultsDir, "results-dir", "", "where results are written (default <dir>/.glassops/results)")
	pf.StringVar(&g.ciName, "ci", "auto", "CI system: auto, github, bitbucket, gitlab or local")
	pf.StringVar(&g.testLevel, "test-level", "", "test level for this run, one the target tier's salesforce.test_level or test.level lists (default the tier's first level, or $"+testLevelEnv+"). validate, test, gate, deploy and verify use it")

	root.AddCommand(
		newDoctorCommand(app, g),
		newInitCommand(app, g),
		newDescribeCommand(app, g),
		newPlanCommand(app, g),
		newValidateCommand(app, g),
		newGateCommand(app, g),
		newPermitCommand(app, g),
		newDeployCommand(app, g),
		newReportCommand(app, g),
		newEnvCommand(app, g),
		newTestCommand(app, g),
		newRunCommand(app, g),
		newCheckCommand(app, g),
		newAnalyzeCommand(app, g),
		newVerifyCommand(app, g),
		newOpCommand(app, g),
		newSetupCommand(app, g),
		newEvidenceCommand(app, g),
	)
	return root
}

// notImplemented is the error a command returns before its phase lands.
func notImplemented(name string) error {
	return &exitcode.ExitError{Code: exitcode.Error, Err: fmt.Errorf("%s is not implemented yet", name)}
}

// detectCI resolves the CI layer for a command.
func (app *App) detectCI(g *globals) (ci.CI, error) {
	return ci.Detect(g.ciName, app.Getenv, app.Stdout, g.dir)
}

// Execute runs the command tree with args and returns the process exit code. The first
// interrupt or SIGTERM cancels the command's context instead of killing the process, so
// sessions are closed and their temp dirs removed on the way out.
func Execute(app *App, args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return ExecuteContext(ctx, app, args)
}

// Execute builds a fresh command tree and runs argv in this process with ctx, sharing app,
// so every step sees one auth store and one clock. It returns the exit code. It installs no
// signal handler, so the caller, such as run, owns cancellation through ctx.
func (app *App) Execute(ctx context.Context, argv []string) int {
	return ExecuteContext(ctx, app, argv)
}

// ExecuteContext is Execute with a caller-supplied context, for tests.
func ExecuteContext(ctx context.Context, app *App, args []string) int {
	root := NewRootCommand(app)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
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
	// Flag and argument errors from cobra are usage problems, not check failures.
	printErr(app.Stderr, err)
	return exitcode.Error
}

// printErr prints err to w on one line, so a line break in an error message cannot start a
// new line that a CI runner reads as a workflow command.
func printErr(w io.Writer, err error) {
	fmt.Fprintln(w, "glassops:", oneLine(err.Error()))
}

// configFile is the config file path as Load resolves it: --config, else <dir>/glassops.yaml.
func (g *globals) configFile() string {
	if g.configPath != "" {
		return g.configPath
	}
	return filepath.Join(g.dir, config.FileName)
}
