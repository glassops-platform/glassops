package config

import (
	"fmt"
	"regexp"
)

// AgentReleaseSwitch releases an agent change as a new version of the agent, deployed inactive
// while the current version keeps serving, then switched to in one activation call. It is the
// only release mode.
const AgentReleaseSwitch = "switch"

// Agent is one agent under targets.<name>.agents, keyed by the agent's API name.
type Agent struct {
	// User is the agent user's username, or a $VAR that holds it. The release writes it into
	// the agent's definition, because a definition deployed without one clears the agent user.
	// It is never written to the repo or to a plan file.
	User string `yaml:"user,omitempty" json:"user,omitempty"`
	// Release is how a change reaches the target. Empty means switch.
	Release string `yaml:"release,omitempty" json:"release,omitempty"`
}

// ReleaseMode returns Release with the default applied.
func (a Agent) ReleaseMode() string {
	if a.Release == "" {
		return AgentReleaseSwitch
	}
	return a.Release
}

// agentNamePattern is a Salesforce API name: a letter first, then letters, digits and single
// underscores, not ending in one, at most 80 characters.
var agentNamePattern = regexp.MustCompile(`^[A-Za-z](?:[A-Za-z0-9]|_[A-Za-z0-9]){0,79}$`)

// AgentNameValid reports whether name can be an agent's API name.
func AgentNameValid(name string) bool { return agentNamePattern.MatchString(name) }

// checkAgents checks targets.<name>.agents.
func checkAgents(c *Config) []string {
	var problems []string
	for _, name := range sortedKeys(c.Targets) {
		t := c.Targets[name]
		for _, bot := range sortedKeys(t.Agents) {
			a := t.Agents[bot]
			key := fmt.Sprintf("targets.%s.agents.%s", name, bot)
			if c.Provider != "" && c.Provider != "salesforce" {
				problems = append(problems, fmt.Sprintf("%s: agents are released by provider salesforce only, and this project uses %s", key, c.Provider))
			}
			if !AgentNameValid(bot) {
				problems = append(problems, fmt.Sprintf("%s: %q is not an agent API name: a letter first, then letters, digits and single underscores, at most 80 characters", key, bot))
			}
			if a.User == "" {
				problems = append(problems, fmt.Sprintf("%s.user: required. Name the agent user's username, or a $VAR that holds it", key))
			}
			if a.Release != "" && a.Release != AgentReleaseSwitch {
				problems = append(problems, fmt.Sprintf("%s.release: %q, want %s", key, a.Release, AgentReleaseSwitch))
			}
		}
	}
	return problems
}

// ResolveRef returns v, or the value of the variable when v is a $VAR reference. ok is false
// when the variable is unset or empty.
func ResolveRef(v string, lookup func(string) (string, bool)) (string, bool) {
	m := envRefPattern.FindStringSubmatch(v)
	if m == nil {
		return v, v != ""
	}
	got, ok := lookup(m[1])
	if !ok || got == "" {
		return "", false
	}
	return got, true
}
