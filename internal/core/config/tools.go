package config

import (
	"fmt"
	"regexp"

	"gopkg.in/yaml.v3"
)

// Tools holds the tools glassops setup installs, each at an exact version, so config_sha256
// binds them.
type Tools struct {
	SF SFTools `yaml:"sf,omitempty" json:"sf,omitempty"`
}

// SFTools holds what glassops setup installs into the sf CLI.
type SFTools struct {
	// Plugins maps a plugin's npm package name to the exact version to install.
	Plugins map[string]Plugin `yaml:"plugins,omitempty" json:"plugins,omitempty"`
}

// Plugin is one sf plugin at an exact version. In YAML it is the version on its own, such as
// 2.0.1, or {version: 2.0.1, unsigned: true}.
type Plugin struct {
	Version string `yaml:"version" json:"version"`
	// Unsigned allows a plugin that is not digitally signed. sf asks before it installs one,
	// and setup answers yes only when this is true.
	Unsigned bool `yaml:"unsigned,omitempty" json:"unsigned,omitempty"`
}

// UnmarshalYAML accepts "2.0.1" and {version: 2.0.1, unsigned: true}.
func (p *Plugin) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		p.Version = n.Value
		return nil
	}
	type plain Plugin
	return n.Decode((*plain)(p))
}

// PluginNames returns the names under tools.sf.plugins, sorted.
func (t Tools) PluginNames() []string { return sortedKeys(t.SF.Plugins) }

var (
	// pluginNamePattern is an npm package name, scoped or not, in lower case.
	pluginNamePattern = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)
	// exactVersionPattern is one exact semantic version, with an optional prerelease. A range
	// such as ^2.0.1 or 2.x does not match.
	exactVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z][0-9A-Za-z.-]*)?$`)
)

// checkTools applies the rules for tools. The schema checks the same patterns, and this
// repeats them for a config built in code.
func checkTools(c *Config) []string {
	var problems []string
	for _, name := range c.Tools.PluginNames() {
		pl := c.Tools.SF.Plugins[name]
		where := "tools.sf.plugins." + name
		if !pluginNamePattern.MatchString(name) || len(name) > 214 {
			problems = append(problems, fmt.Sprintf("%s: %q is not an npm package name", where, name))
		}
		if !exactVersionPattern.MatchString(pl.Version) {
			problems = append(problems, fmt.Sprintf("%s: %q is not one exact version, such as 2.0.1. Ranges are not allowed", where, pl.Version))
		}
	}
	return problems
}
