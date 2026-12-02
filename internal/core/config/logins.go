package config

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// LoginNames returns the names of the target's extra logins, sorted.
func (t Target) LoginNames() []string {
	names := make([]string, 0, len(t.Logins))
	for n := range t.Logins {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// LoginAuth returns the auth for the named login. An empty name is the default login, the
// target's own Auth. A name the target does not define is an error that lists the ones it does.
func (t Target) LoginAuth(name string) (Auth, error) {
	if name == "" {
		return t.Auth, nil
	}
	if a, ok := t.Logins[name]; ok {
		return a, nil
	}
	if len(t.Logins) == 0 {
		return Auth{}, fmt.Errorf("login %q: the target defines no logins", name)
	}
	return Auth{}, fmt.Errorf("login %q is not defined on the target, which has %s", name, strings.Join(t.LoginNames(), ", "))
}

// loginNamePattern is the same shape as every other name in the config: a lower case letter,
// then lower case letters, digits, "_" and "-". The schema enforces it too.
var loginNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// checkLogins applies the rules for targets.<name>.logins and the login of an exec step.
func checkLogins(c *Config) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, name := range sortedKeys(c.Targets) {
		for _, ln := range c.Targets[name].LoginNames() {
			if !loginNamePattern.MatchString(ln) {
				add("targets.%s.logins.%s: a login name is a lower case letter, then lower case letters, digits, _ or -", name, ln)
			}
		}
	}
	for _, pn := range sortedKeys(c.Pipelines) {
		for i, s := range c.Pipelines[pn] {
			if s.Login == "" {
				continue
			}
			where := fmt.Sprintf("pipelines.%s[%d].login", pn, i)
			switch {
			case s.Run != ExecStep:
				add("%s: only an exec step takes a login", where)
			case s.Target == "":
				add("%s: a login needs target, so name the target it belongs to", where)
			default:
				t, isTarget := c.Targets[s.Target]
				if !isTarget {
					if _, isEnv := c.Environments[s.Target]; isEnv {
						add("%s: %q is an environment, and its login comes from env create. Only a target under targets defines logins", where, s.Target)
					}
					// A target that does not exist is already reported by the target check.
					continue
				}
				if _, err := t.LoginAuth(s.Login); err != nil {
					add("%s: target %s: %v", where, s.Target, err)
				}
			}
		}
	}
	return problems
}
