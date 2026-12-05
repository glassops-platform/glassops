package cli

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/evidence"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
)

type evidencePackOptions struct {
	outDir     string
	runName    string
	permitPath string
}

func newEvidenceCommand(app *App, g *globals) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "evidence",
		Short: "Collect a run's governance evidence",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newEvidencePackCommand(app, g))
	return cmd
}

func newEvidencePackCommand(app *App, g *globals) *cobra.Command {
	o := &evidencePackOptions{}
	cmd := &cobra.Command{
		Use:   "pack",
		Short: "Copy the PERMIT and every step result into one evidence folder",
		Long: "evidence pack copies the PERMIT and every step result of this run into one folder,\n" +
			".glassops/evidence/<run>/ by default, with an index.json that names each file and\n" +
			"its sha256. A Sigstore PERMIT also gets its signed payload and its bundle as files, so\n" +
			"anyone can check it with cosign verify-blob. A deny is evidence too, so run it with\n" +
			"when: always. It only reads, never logs in and writes no result of its own. Uploading\n" +
			"the folder is left to the CI.\n" +
			"It exits 0 when the folder is written, whatever the run decided, and 2 when there is\n" +
			"nothing to pack or the folder already holds files.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.evidencePack(g, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.outDir, "out", "", "evidence folder (default <dir>/.glassops/evidence/<run>)")
	f.StringVar(&o.runName, "run", "", "run name in the index and the default folder (default the CI run id, with -<attempt> after a re-run, or local-<UTC time>)")
	f.StringVar(&o.permitPath, "permit", "", "PERMIT file (default <dir>/.glassops/permit.json)")
	return cmd
}

// evidencePack writes the evidence folder. It decides nothing, so the run's own outcome never
// changes its exit code.
func (app *App) evidencePack(g *globals, o *evidencePackOptions) error {
	fail := func(err error) error { return &exitcode.ExitError{Code: exitcode.Error, Err: err} }

	c, err := app.detectCI(g)
	if err != nil {
		return fail(err)
	}
	cx := c.Context()
	name := o.runName
	if name == "" && cx.RunID != "" {
		// A re-run keeps the run id, so a later attempt gets its own folder and its files never
		// mix with the first attempt's.
		name = cx.RunID
		if cx.RunAttempt != "" && cx.RunAttempt != "1" {
			name += "-" + cx.RunAttempt
		}
	}
	if name == "" {
		name = "local-" + app.Now().UTC().Format("20060102T150405Z")
	}
	if !evidence.ValidRun(name) {
		return fail(fmt.Errorf("%w: %q", evidence.ErrBadRun, name))
	}
	out := o.outDir
	if out == "" {
		out = filepath.Join(g.dir, ".glassops", "evidence", name)
	}

	idx, err := evidence.Pack(evidence.Options{
		ResultsDir: g.results(),
		PermitPath: permitPathOf(g, o.permitPath),
		Dir:        g.dir,
		OutDir:     out,
		Run:        name,
		CI: evidence.CI{
			Name:       c.Name(),
			Repository: cx.Repo,
			Ref:        cx.Ref,
			Event:      cx.Event,
			RunID:      cx.RunID,
			RunAttempt: cx.RunAttempt,
		},
		Commit:  cx.SHA,
		Version: app.Version,
		Now:     app.Now,
	})
	if err != nil {
		if errors.Is(err, evidence.ErrNothing) {
			return fail(fmt.Errorf("no results in %s and no readable PERMIT, so there is nothing to pack", g.results()))
		}
		return fail(err)
	}
	for _, s := range idx.Skipped {
		c.Annotate(ci.Warning, fmt.Sprintf("evidence pack: left out %s: %s", s.Name, s.Reason))
	}
	if err := c.SetOutput("evidence", out); err != nil {
		return fail(err)
	}
	fmt.Fprintf(app.Stdout, "evidence: %d files in %s, decision %s\n", len(idx.Files)+1, out, idx.Decision)
	return nil
}
