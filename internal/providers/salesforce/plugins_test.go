package salesforce

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/providers"
)

var _ providers.PluginManager = (*Provider)(nil)

func TestPluginsReadsTheInstalledVersions(t *testing.T) {
	p := NewWithRunner(func(name string, args ...string) ([]byte, error) {
		if name+" "+strings.Join(args, " ") != "sf plugins --json" {
			return nil, errors.New("unexpected command")
		}
		return []byte(`[{"name":"@salesforce/plugin-flow","version":"2.0.1"},{"name":"sfdx-git-delta","version":"6.1.0"}]`), nil
	})
	got, err := p.Plugins()
	if err != nil || got["@salesforce/plugin-flow"] != "2.0.1" || got["sfdx-git-delta"] != "6.1.0" {
		t.Fatalf("plugins %v, err %v", got, err)
	}
	broken := NewWithRunner(func(string, ...string) ([]byte, error) { return []byte("not json"), nil })
	if _, err := broken.Plugins(); err == nil {
		t.Fatal("unreadable output was accepted")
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
	if string(c.Stdin) != "n\n" || !slices.Equal(c.Unset, unset) {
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
