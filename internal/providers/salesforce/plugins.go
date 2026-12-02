package salesforce

import (
	"context"
	"fmt"
	"strings"
)

// Plugins reads "sf plugins --json" and returns each plugin's version by name. sf runs without
// ProtectedEnv, because a plugin's hooks run on every sf command.
func (p *Provider) Plugins() (map[string]string, error) {
	res, err := p.exec(context.Background(), Cmd{Name: "sf", Args: []string{"plugins", "--json"}, Env: sfBaseEnv(), Unset: ProtectedEnv})
	if err != nil {
		return nil, fmt.Errorf("could not list sf plugins: %w", err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("could not list sf plugins: sf plugins --json exited %d: %s", res.ExitCode, lastLine(res.Stderr))
	}
	list, err := parsePlugins(res.Stdout)
	if err != nil {
		return nil, fmt.Errorf("could not read sf plugins output: %w", err)
	}
	m := make(map[string]string, len(list))
	for _, pl := range list {
		m[pl.Name] = pl.Version
	}
	return m, nil
}

// InstallPlugin runs "sf plugins install <name>@<version>" with no session. sf asks before it
// installs a plugin that is not digitally signed, and the answer written to its input is y only
// when unsigned is true. A signed plugin asks nothing. The variables in unset are removed from
// the install's environment.
func (p *Provider) InstallPlugin(ctx context.Context, name, version string, unsigned bool, unset []string) error {
	answer := "n\n"
	if unsigned {
		answer = "y\n"
	}
	out, err := p.exec(ctx, Cmd{
		Name:  "sf",
		Args:  []string{"plugins", "install", name + "@" + version},
		Env:   sfBaseEnv(),
		Unset: append(append([]string{}, unset...), ProtectedEnv...),
		Stdin: []byte(answer),
	})
	if err != nil {
		return fmt.Errorf("sf plugins install %s@%s: %w", name, version, err)
	}
	if out.ExitCode != 0 {
		msg := lastLine(out.Stderr)
		if msg == "" {
			msg = lastLine(out.Stdout)
		}
		hint := ""
		if !unsigned && strings.Contains(strings.ToLower(string(out.Stdout)+string(out.Stderr)), "not digitally signed") {
			hint = ". The plugin is not signed. Set unsigned: true on it under tools.sf.plugins to allow it"
		}
		return fmt.Errorf("sf plugins install %s@%s exited %d: %s%s", name, version, out.ExitCode, msg, hint)
	}
	return nil
}

// lastLine is the last line of b that is not blank, trimmed.
func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}
