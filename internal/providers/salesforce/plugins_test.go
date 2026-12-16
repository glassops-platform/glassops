package salesforce

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/providers"
)

var _ providers.PluginManager = (*Provider)(nil)

func TestPluginsReadsTheInstalledVersions(t *testing.T) {
	var seen []Cmd
	out := `[{"name":"@salesforce/plugin-flow","version":"2.0.1"},{"name":"sfdx-git-delta","version":"6.1.0"}]`
	p := NewWithOptions(Options{Exec: func(_ context.Context, c Cmd) (Output, error) {
		seen = append(seen, c)
		return Output{Stdout: []byte(out)}, nil
	}})
	got, err := p.Plugins()
	if err != nil || got["@salesforce/plugin-flow"] != "2.0.1" || got["sfdx-git-delta"] != "6.1.0" {
		t.Fatalf("plugins %v, err %v", got, err)
	}
	if len(seen) != 1 || seen[0].Name != "sf" || !slices.Equal(seen[0].Args, []string{"plugins", "--json"}) {
		t.Fatalf("commands %+v", seen)
	}
	for _, k := range ProtectedEnv {
		if !slices.Contains(seen[0].Unset, k) {
			t.Fatalf("sf plugins --json could see %s: unset %v", k, seen[0].Unset)
		}
	}
	out = "not json"
	if _, err := p.Plugins(); err == nil {
		t.Fatal("unreadable output was accepted")
	}
}

// sf lists a just-in-time plugin it has not installed with type jit and the version it would
// install. It is not installed, so setup must install it and a step must not take it as there.
func TestPluginsLeavesOutJustInTimePlugins(t *testing.T) {
	for _, out := range []string{
		`[{"name":"@salesforce/plugin-community","version":"4.0.13","type":"user"},{"name":"@salesforce/plugin-custom-metadata","version":"4.0.11","type":"jit"},{"name":"@oclif/plugin-help","version":"6.2.33","type":"core"}]`,
		`{"status":0,"result":[{"name":"@salesforce/plugin-community","version":"4.0.13","type":"user"},{"name":"@salesforce/plugin-custom-metadata","version":"4.0.11","type":"jit"},{"name":"@oclif/plugin-help","version":"6.2.33","type":"core"}]}`,
	} {
		p := NewWithOptions(Options{Exec: func(_ context.Context, c Cmd) (Output, error) {
			return Output{Stdout: []byte(out)}, nil
		}})
		got, err := p.Plugins()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := got["@salesforce/plugin-custom-metadata"]; ok {
			t.Fatalf("a jit plugin sf has not installed counted as installed: %v", got)
		}
		if got["@salesforce/plugin-community"] != "4.0.13" || got["@oclif/plugin-help"] != "6.2.33" {
			t.Fatalf("installed plugins %v", got)
		}
	}
}

func TestInstallPlugin(t *testing.T) {
	var calls []Cmd
	exit := 0
	stderr := ""
	p := NewWithOptions(Options{Exec: func(_ context.Context, c Cmd) (Output, error) {
		calls = append(calls, c)
		return Output{ExitCode: exit, Stderr: []byte(stderr)}, nil
	}})
	unset := []string{"GLASSOPS_PERMIT_KEY", "SF_PROD_AUTH_URL"}
	if err := p.InstallPlugin(context.Background(), "@salesforce/plugin-flow", "2.0.1", false, unset); err != nil {
		t.Fatal(err)
	}
	c := calls[0]
	if c.Name != "sf" || !slices.Equal(c.Args, []string{"plugins", "install", "@salesforce/plugin-flow@2.0.1"}) {
		t.Fatalf("command %s %q", c.Name, c.Args)
	}
	if string(c.Stdin) != "n\n" || !containsAll(c.Unset, unset) || !containsAll(c.Unset, ProtectedEnv) {
		t.Fatalf("stdin %q, unset %v", c.Stdin, c.Unset)
	}
	if err := p.InstallPlugin(context.Background(), "sfdx-git-delta", "6.1.0", true, nil); err != nil {
		t.Fatal(err)
	}
	if string(calls[1].Stdin) != "y\n" {
		t.Fatalf("an unsigned plugin got %q", calls[1].Stdin)
	}

	exit, stderr = 1, "This plugin is not digitally signed and its authenticity cannot be verified.\nInstallation cancelled\n"
	err := p.InstallPlugin(context.Background(), "some-plugin", "1.0.0", false, nil)
	if err == nil || !strings.Contains(err.Error(), "exited 1: Installation cancelled") || !strings.Contains(err.Error(), "unsigned: true") {
		t.Fatalf("err %v", err)
	}
}

func containsAll(list, want []string) bool {
	for _, w := range want {
		if !slices.Contains(list, w) {
			return false
		}
	}
	return true
}

// Every program the provider runs, through the exec runner or the tool runner, starts without
// the PERMIT key and the OIDC token request variables, even when Cmd.Env names one.
func TestProviderRunnersDropProtectedVariables(t *testing.T) {
	if os.Getenv("GLASSOPS_ENV_HELPER") == "1" {
		t.Skip("running as the helper")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ProtectedEnv {
		t.Setenv(k, "synthetic-secret")
	}
	t.Setenv("GLASSOPS_KEEP_ME", "1")
	t.Setenv("GLASSOPS_ENV_HELPER", "1")
	args := []string{"-test.run=^TestEnvHelperProcess$"}

	viaTool, err := runTool(exe, args...)
	if err != nil {
		t.Fatalf("tool runner: %v", err)
	}
	res, err := osExec(context.Background(), Cmd{Name: exe, Args: args, Env: []string{"GLASSOPS_PERMIT_KEY=again"}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("exec runner: %v, exit %d", err, res.ExitCode)
	}
	for name, out := range map[string]string{"tool runner": string(viaTool), "exec runner": string(res.Stdout)} {
		if !strings.Contains(out, "GLASSOPS_KEEP_ME=1") {
			t.Fatalf("%s: the helper printed no environment:\n%s", name, out)
		}
		for _, k := range ProtectedEnv {
			if strings.Contains(out, k+"=") {
				t.Fatalf("%s: the child saw %s", name, k)
			}
		}
	}
}

// TestEnvHelperProcess prints its environment, one variable per line, when the test above runs
// it as a child.
func TestEnvHelperProcess(t *testing.T) {
	if os.Getenv("GLASSOPS_ENV_HELPER") != "1" {
		return
	}
	os.Stdout.WriteString(strings.Join(os.Environ(), "\n") + "\n")
	os.Exit(0)
}
