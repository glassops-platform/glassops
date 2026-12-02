package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

type installCall struct {
	name, version string
	unsigned      bool
	unset         []string
}

// pluginProvider is the session provider with sf plugins. An install sets the version unless
// fail names the plugin. It never logs in for an install, and records each one.
type pluginProvider struct {
	sessionProvider
	installed map[string]string
	installs  []installCall
	fail      map[string]bool
	listCalls int
}

func (p *pluginProvider) Plugins() (map[string]string, error) {
	p.listCalls++
	out := map[string]string{}
	for k, v := range p.installed {
		out[k] = v
	}
	return out, nil
}

func (p *pluginProvider) InstallPlugin(_ context.Context, name, version string, unsigned bool, unset []string) error {
	p.installs = append(p.installs, installCall{name, version, unsigned, unset})
	if p.fail[name] {
		return errors.New("sf plugins install " + name + "@" + version + " exited 1: Installation cancelled")
	}
	p.installed[name] = version
	return nil
}

const pluginsConfig = paramsRunConfig + `  setup-then-publish:
    - setup
    - step: exec
      op: publish-site
tools:
  sf:
    plugins:
      "@salesforce/plugin-community": 3.3.21
      sfdx-git-delta: { version: 6.1.0, unsigned: true }
`

func pluginsHarness(t *testing.T, installed map[string]string) (*harness, *pluginProvider, *int) {
	t.Helper()
	h, fp, logins := paramsHarness(t)
	h.write(t, "glassops.yaml", pluginsConfig)
	pp := &pluginProvider{sessionProvider: sessionProvider{fp}, installed: installed, fail: map[string]bool{}}
	h.app.Providers = providers.Registry{pp}
	return h, pp, logins
}

func (h *harness) setup() int {
	return Execute(h.app, []string{"setup", "--dir", h.dir, "--ci", "github"})
}

func TestSetupInstallsPluginsWithNoSessionOrKey(t *testing.T) {
	h, pp, logins := pluginsHarness(t, map[string]string{"sfdx-git-delta": "6.1.0", "@salesforce/plugin-community": "3.0.0"})
	if code := h.setup(); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if *logins != 0 || len(pp.sessions) != 0 {
		t.Fatalf("setup logged in: %d logins", *logins)
	}
	// Only the plugin at another version is installed.
	if len(pp.installs) != 1 || pp.installs[0].name != "@salesforce/plugin-community" || pp.installs[0].version != "3.3.21" || pp.installs[0].unsigned {
		t.Fatalf("installs %+v", pp.installs)
	}
	unset := pp.installs[0].unset
	if !slices.Contains(unset, permit.KeyEnv) || !slices.Contains(unset, "SF_PROD_AUTH_URL") {
		t.Fatalf("the install could see %v", unset)
	}
	r := h.result(t, "setup")
	if checkDetail(r, "plugin.@salesforce/plugin-community") != "installed 3.3.21" || checkDetail(r, "plugin.sfdx-git-delta") != "already at 6.1.0" {
		t.Fatalf("checks %+v", r.Checks)
	}
	// A second run installs nothing.
	pp.installs = nil
	if code := h.setup(); code != exitcode.OK || len(pp.installs) != 0 {
		t.Fatalf("exit %d, installs %+v", code, pp.installs)
	}
}

func TestSetupPassesUnsignedOnlyWhenConfigured(t *testing.T) {
	h, pp, _ := pluginsHarness(t, map[string]string{})
	if code := h.setup(); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	got := map[string]bool{}
	for _, c := range pp.installs {
		got[c.name] = c.unsigned
	}
	if got["sfdx-git-delta"] != true || got["@salesforce/plugin-community"] != false || len(got) != 2 {
		t.Fatalf("installs %+v", pp.installs)
	}
}

func TestSetupFailureIsAnError(t *testing.T) {
	h, pp, _ := pluginsHarness(t, map[string]string{})
	pp.fail["@salesforce/plugin-community"] = true
	if code := h.setup(); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	r := h.result(t, "setup")
	if checkStatus(r, "plugin.@salesforce/plugin-community") != run.StatusError || checkStatus(r, "plugin.sfdx-git-delta") != run.StatusPass {
		t.Fatalf("checks %+v", r.Checks)
	}
}

func TestSetupWithNoPluginsIsSkipped(t *testing.T) {
	h, _, _ := paramsHarness(t)
	if code := h.setup(); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if r := h.result(t, "setup"); checkStatus(r, "plugins") != run.StatusSkipped {
		t.Fatalf("checks %+v", r.Checks)
	}
}

// A provider that cannot install plugins refuses setup when plugins are listed.
func TestSetupNeedsAPluginManager(t *testing.T) {
	h, _, _ := paramsHarness(t)
	h.write(t, "glassops.yaml", pluginsConfig)
	if code := h.setup(); code != exitcode.Error {
		t.Fatalf("exit %d, want 2", code)
	}
	if d := checkDetail(h.result(t, "setup"), "plugins"); !strings.Contains(d, "cannot install sf plugins") {
		t.Fatalf("detail %q", d)
	}
}

// An op step refuses before any login when a configured plugin is missing, and names setup.
// setup as an earlier pipeline step makes the same pipeline pass.
func TestOpStepNeedsTheConfiguredPlugins(t *testing.T) {
	h, pp, logins := pluginsHarness(t, map[string]string{"sfdx-git-delta": "6.1.0"})
	if code := h.ops("publish-site", "--param", "site=Portfolio"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	*logins = 0
	t.Setenv(permit.KeyEnv, syntheticKey)
	ar := fakeSessionArgv(t, 0)
	if code := h.runPipeline("publish"); code != exitcode.Error {
		t.Fatalf("exit %d, want 2. output:\n%s", code, h.out)
	}
	if ar.calls != 0 || *logins != 0 {
		t.Fatalf("runs %d, logins %d", ar.calls, *logins)
	}
	d := checkDetail(h.result(t, "exec.1"), "plugins")
	if !strings.Contains(d, "sf plugin @salesforce/plugin-community 3.3.21 is not installed") || !strings.Contains(d, "Run glassops setup") {
		t.Fatalf("plugins detail %q", d)
	}

	if code := h.runPipeline("setup-then-publish"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if ar.calls != 1 || len(pp.installs) != 1 || *logins != 1 {
		t.Fatalf("runs %d, installs %+v, logins %d", ar.calls, pp.installs, *logins)
	}
}

func TestDoctorReportsPluginVersions(t *testing.T) {
	h, _, _ := pluginsHarness(t, map[string]string{"sfdx-git-delta": "6.1.0", "@salesforce/plugin-community": "3.0.0"})
	h.tools["git rev-parse --is-shallow-repository"] = "false\n"
	h.env["SF_PROD_AUTH_URL"] = "set"
	if code := h.exec("doctor"); code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	r := h.result(t, "doctor")
	if checkStatus(r, "plugin.sfdx-git-delta") != run.StatusPass || checkDetail(r, "plugin.sfdx-git-delta") != "6.1.0" {
		t.Fatalf("checks %+v", r.Checks)
	}
	if d := checkDetail(r, "plugin.@salesforce/plugin-community"); checkStatus(r, "plugin.@salesforce/plugin-community") != run.StatusFail ||
		!strings.Contains(d, "3.0.0 installed, and the config wants 3.3.21. Run glassops setup") {
		t.Fatalf("detail %q", d)
	}
	got, _ := r.Facts["tools.sf.plugins"].(map[string]any)
	if got["@salesforce/plugin-community"] != "3.0.0" {
		t.Fatalf("facts %v", r.Facts)
	}
}
