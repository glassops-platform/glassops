package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/pipeline"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// opNamePattern is the rule for an operation name. glassops op checks it before the name is
// used in a result file name.
var opNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

func newOpCommand(app *App, g *globals) *cobra.Command {
	var permitPath string
	cmd := &cobra.Command{
		Use:   "op <name>",
		Short: "Run an operation that gate --ops has already allowed",
		Long: "op runs one operation from glassops.yaml under the operations PERMIT gate --ops\n" +
			"wrote, the same way an op exec step in a pipeline does. It never gates, and it\n" +
			"refuses when there is no PERMIT. It checks the PERMIT, the tree and any file\n" +
			"param before it logs in. The values of a list run come only from the PERMIT, so\n" +
			"op takes no --param. It runs the command with the session, masks the output,\n" +
			"kills what the command left running and revokes the token. It writes\n" +
			"op.<name>.json and exits with the command's status: 0 on exit 0, 1 on any other\n" +
			"exit, and 2 when it refused or could not run the command.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return app.runOp(cmd.Context(), g, args[0], permitPath)
		},
	}
	cmd.Flags().StringVar(&permitPath, "permit", "", "PERMIT file (default <dir>/.glassops/permit.json), such as one gate --ops --permit wrote earlier in the run")
	return cmd
}

// runOp is glassops op. It refuses with no PERMIT, before anything else is read, and otherwise
// runs the operation as an op exec step does.
func (app *App) runOp(ctx context.Context, g *globals, name, permitFlag string) error {
	if !opNamePattern.MatchString(name) {
		return &exitcode.ExitError{Code: exitcode.Error, Err: fmt.Errorf("%q is not an operation name: lower case letters, digits, _ and -, starting with a letter", name)}
	}
	c, err := app.detectCI(g)
	if err != nil {
		return &exitcode.ExitError{Code: exitcode.Error, Err: err}
	}
	res := run.New("op."+name, app.Now)
	path := permitPathOf(g, permitFlag)
	if abs, err := filepath.Abs(path); err == nil {
		// The flag is relative to where op runs, not to the project dir.
		path = abs
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		res.Facts["exec.op"] = name
		res.AddCheck("permit", run.StatusError, fmt.Sprintf("there is no PERMIT at %s. glassops op never gates, so run gate --ops %s first, or for a read operation gate --read %s with --pr <number> --pr-head <sha>, or with --default-branch", path, name, name))
		return app.finish(res, c, g)
	}
	s := pipeline.Step{Name: config.ExecStep, Op: name, When: pipeline.Success, Raw: "op " + name, PermitPath: path}
	if code := app.runExec(ctx, g, c, s, res); code != exitcode.OK {
		return &exitcode.ExitError{Code: code}
	}
	return nil
}
