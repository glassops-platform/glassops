package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

func newSetupCommand(app *App, g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Install the tools glassops.yaml lists, with no login",
		Long: "setup installs each sf plugin under tools.sf.plugins at its exact version, with\n" +
			"sf plugins install. A plugin already at that version is left as it is. setup never\n" +
			"logs in and holds no session, and the install does not see GLASSOPS_PERMIT_KEY, the\n" +
			"OIDC token request variables or any variable the config names as a $VAR. sf asks\n" +
			"before it installs a plugin that\n" +
			"is not digitally signed, and setup answers yes only for an entry with\n" +
			"unsigned: true. It writes setup.json and exits 2 when a plugin could not be\n" +
			"installed at its version. It also runs as a pipeline step.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.setup(cmd.Context(), g)
		},
	}
}

// setup installs tools.sf.plugins through the provider. It never logs in.
func (app *App) setup(ctx context.Context, g *globals) error {
	c, err := app.detectCI(g)
	if err != nil {
		return &exitcode.ExitError{Code: exitcode.Error, Err: err}
	}
	res := run.New("setup", app.Now)
	proj, err := app.loadProject(g)
	if err != nil {
		res.AddCheck("config", run.StatusError, err.Error())
		return app.finish(res, c, g)
	}
	res.Provider = proj.provider.Name()
	cfg := proj.cfg
	names := cfg.Tools.PluginNames()
	if len(names) == 0 {
		res.AddCheck("plugins", run.StatusSkipped, "tools.sf.plugins lists no plugins")
		return app.finish(res, c, g)
	}
	pm, ok := proj.provider.(providers.PluginManager)
	if !ok {
		res.AddCheck("plugins", run.StatusError, fmt.Sprintf("tools.sf.plugins lists plugins, and provider %s cannot install sf plugins. Use provider salesforce", proj.provider.Name()))
		return app.finish(res, c, g)
	}
	installed, err := pm.Plugins()
	if err != nil {
		res.AddCheck("plugins", run.StatusError, err.Error())
		return app.finish(res, c, g)
	}
	// The install runs code from a package registry, so it sees no PERMIT key, no OIDC token
	// request variables and none of the credentials the config names.
	unset := append(append([]string{}, protectedEnv...), config.EnvRefs(cfg)...)
	var tried []string
	for _, name := range names {
		want := cfg.Tools.SF.Plugins[name]
		if installed[name] == want.Version {
			continue
		}
		tried = append(tried, name)
		if err := pm.InstallPlugin(ctx, name, want.Version, want.Unsigned, unset); err != nil {
			res.AddCheck("plugin."+name, run.StatusError, err.Error())
		}
	}
	if len(tried) > 0 {
		if installed, err = pm.Plugins(); err != nil {
			res.AddCheck("plugins", run.StatusError, err.Error())
			return app.finish(res, c, g)
		}
	}
	got := map[string]string{}
	for _, name := range names {
		want := cfg.Tools.SF.Plugins[name]
		got[name] = installed[name]
		if hasCheck(res, "plugin."+name) {
			continue
		}
		switch v := installed[name]; {
		case v == want.Version && slices.Contains(tried, name):
			res.AddCheck("plugin."+name, run.StatusPass, "installed "+v)
		case v == want.Version:
			res.AddCheck("plugin."+name, run.StatusPass, "already at "+v)
		case v == "":
			res.AddCheck("plugin."+name, run.StatusError, fmt.Sprintf("sf does not list it after the install, and the config wants %s", want.Version))
		default:
			res.AddCheck("plugin."+name, run.StatusError, fmt.Sprintf("sf lists %s after the install, and the config wants %s", v, want.Version))
		}
	}
	res.Facts["setup.plugins"] = got
	return app.finish(res, c, g)
}

// checkPlugins refuses when tools.sf.plugins lists a plugin that is not installed at its
// version, so a configured command never runs against a CLI it was not written for. It reads
// nothing when the config lists no plugins.
func (app *App) checkPlugins(proj *project) error {
	names := proj.cfg.Tools.PluginNames()
	if len(names) == 0 {
		return nil
	}
	pm, ok := proj.provider.(providers.PluginManager)
	if !ok {
		return fmt.Errorf("tools.sf.plugins lists plugins, and provider %s cannot list sf plugins, so they cannot be shown to be installed", proj.provider.Name())
	}
	installed, err := pm.Plugins()
	if err != nil {
		return err
	}
	if wrong := pluginProblems(proj.cfg, installed); len(wrong) > 0 {
		return fmt.Errorf("%s. Run glassops setup first, which installs tools.sf.plugins", strings.Join(wrong, ", "))
	}
	return nil
}

// pluginProblems lists each configured plugin that is missing or at another version.
func pluginProblems(cfg *config.Config, installed map[string]string) []string {
	var out []string
	for _, name := range cfg.Tools.PluginNames() {
		want := cfg.Tools.SF.Plugins[name].Version
		switch got := installed[name]; {
		case got == "":
			out = append(out, fmt.Sprintf("sf plugin %s %s is not installed", name, want))
		case got != want:
			out = append(out, fmt.Sprintf("sf plugin %s is at %s and the config wants %s", name, got, want))
		}
	}
	return out
}

// doctorPlugins adds one check per plugin under tools.sf.plugins, named plugin.<name>, that
// compares the installed version with the configured one.
func (app *App) doctorPlugins(res *run.Result, cfg *config.Config, p providers.Provider) {
	names := cfg.Tools.PluginNames()
	if len(names) == 0 || p == nil {
		return
	}
	pm, ok := p.(providers.PluginManager)
	if !ok {
		res.AddCheck("plugins", run.StatusFail, fmt.Sprintf("tools.sf.plugins lists plugins, and provider %s cannot list or install sf plugins", p.Name()))
		return
	}
	installed, err := pm.Plugins()
	if err != nil {
		res.AddCheck("plugins", run.StatusFail, err.Error())
		return
	}
	got := map[string]string{}
	for _, name := range names {
		want := cfg.Tools.SF.Plugins[name].Version
		v := installed[name]
		got[name] = v
		switch {
		case v == want:
			res.AddCheck("plugin."+name, run.StatusPass, v)
		case v == "":
			res.AddCheck("plugin."+name, run.StatusFail, fmt.Sprintf("not installed, and the config wants %s. Run glassops setup", want))
		default:
			res.AddCheck("plugin."+name, run.StatusFail, fmt.Sprintf("%s installed, and the config wants %s. Run glassops setup", v, want))
		}
	}
	res.Facts["tools.sf.plugins"] = got
}

func hasCheck(res *run.Result, name string) bool {
	for _, c := range res.Checks {
		if c.Name == name {
			return true
		}
	}
	return false
}
