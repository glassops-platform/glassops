package config

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	// Embed the time zone database so window validation does not depend on the host,
	// for example a minimal container image without tzdata.
	_ "time/tzdata"
)

var (
	orgIDPattern    = regexp.MustCompile(`^00D[a-zA-Z0-9]{12}([a-zA-Z0-9]{3})?$`)
	targetIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	envRefPattern   = regexp.MustCompile(`^\$([A-Z_][A-Z0-9_]*)$`)
)

// ProdTier is the tier name the design gives special treatment: at most one target may use it.
const ProdTier = "prod"

// tierKinds is the kind each tier with a guard rule requires. It matches the guard. A target
// of one of these tiers may repeat its kind but not declare another.
var tierKinds = map[string]string{ProdTier: "production", "devhub": "production", "ephemeral": "scratch"}

// Check applies the rules the schema cannot express and returns one line per problem.
func Check(c *Config) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	problems = append(problems, checkLevels("salesforce.test_level", c.Salesforce.TestLevel, SalesforceTestLevels)...)
	problems = append(problems, checkLevels("test.level", c.Test.Level, nil)...)

	names := sortedKeys(c.Targets)
	idOwner := map[string]string{}
	var prodTargets []string
	for _, name := range names {
		t := c.Targets[name]
		if t.ID != "" && !envRefPattern.MatchString(t.ID) {
			if c.Provider == ExecProvider {
				// An exec target names its own Id, so any plain identifier is allowed and two
				// targets compare exactly.
				if !targetIDPattern.MatchString(t.ID) {
					add("targets.%s.id: %q must be letters, digits and . _ : / -, starting with a letter or digit", name, t.ID)
				} else if other, ok := idOwner[t.ID]; ok {
					add("targets.%s.id: same Id as targets.%s", name, other)
				} else {
					idOwner[t.ID] = name
				}
			} else if !orgIDPattern.MatchString(t.ID) {
				add("targets.%s.id: %q does not look like an org Id. Write a Salesforce org Id or a $VAR", name, t.ID)
			} else {
				key := canonicalOrgID(t.ID)
				if other, ok := idOwner[key]; ok {
					add("targets.%s.id: same org Id as targets.%s", name, other)
				} else {
					idOwner[key] = name
				}
			}
		}
		if t.Tier == ProdTier {
			prodTargets = append(prodTargets, name)
		}
		if need, ok := tierKinds[t.Tier]; ok && t.Kind != "" && t.Kind != need {
			add("targets.%s.kind: tier %s needs kind %s, not %s", name, t.Tier, need, t.Kind)
		}
	}
	if len(prodTargets) > 1 {
		add("targets: at most one target may have tier prod, found %s", strings.Join(prodTargets, ", "))
	}

	for _, tier := range sortedKeys(c.Policy.Windows) {
		for i, w := range c.Policy.Windows[tier] {
			if _, err := time.LoadLocation(w.TZ); err != nil {
				add("policy.windows.%s[%d].tz: unknown time zone %q", tier, i, w.TZ)
			}
			if w.From == w.To {
				add("policy.windows.%s[%d]: from and to are both %s", tier, i, w.From)
			}
		}
	}

	for i, b := range c.Policy.Blackouts {
		from, errFrom := time.Parse(time.DateOnly, b.From)
		to, errTo := time.Parse(time.DateOnly, b.To)
		if errFrom != nil {
			add("policy.blackouts[%d].from: %q is not a valid date", i, b.From)
		}
		if errTo != nil {
			add("policy.blackouts[%d].to: %q is not a valid date", i, b.To)
		}
		if errFrom == nil && errTo == nil && to.Before(from) {
			add("policy.blackouts[%d]: to (%s) is before from (%s)", i, b.To, b.From)
		}
	}

	if c.Policy.PermitTTL != "" {
		d, err := time.ParseDuration(c.Policy.PermitTTL)
		switch {
		case err != nil:
			add("policy.permit_ttl: %q is not a duration, such as 2h or 90m", c.Policy.PermitTTL)
		case d < MinPermitTTL || d > MaxPermitTTL:
			add("policy.permit_ttl: %s is outside %s to %s", c.Policy.PermitTTL, MinPermitTTL, MaxPermitTTL)
		}
	}

	if w := c.Policy.Permit.SignWait; w != "" {
		d, err := time.ParseDuration(w)
		switch {
		case err != nil:
			add("policy.permit.sign_wait: %q is not a duration, such as 45m", w)
		case d < 0 || d > MaxSignWait:
			add("policy.permit.sign_wait: %s is outside 0 to %s", w, MaxSignWait)
		}
	}

	if sod := c.Policy.Rules.SeparationOfDuties; sod != nil && sod.Approval != nil {
		a := sod.Approval
		if a.Environment == "" && a.Label == "" {
			add("policy.rules.separation_of_duties.approval: set environment or label")
		}
		if a.Label != "" && len(a.Approvers) == 0 {
			add("policy.rules.separation_of_duties.approval: label %q needs approvers", a.Label)
		}
	}

	if c.Policy.Permit.Method() == SigningSigstore {
		if c.Policy.Permit.Identity == "" || c.Policy.Permit.Issuer == "" {
			add("policy.permit: sigstore signing needs both identity and issuer")
		}
	}

	problems = append(problems, checkProtectedPaths(c.Policy.ProtectedPaths)...)
	problems = append(problems, checkDecisions(c.Policy.Decisions)...)
	problems = append(problems, checkPolicyAgents(c.Policy.Agents)...)

	if c.Provider == ExecProvider && len(c.Exec.Paths) == 0 {
		add("exec.paths: provider exec needs at least one path to plan from")
	}

	for _, name := range sortedKeys(c.Environments) {
		e := c.Environments[name]
		if _, ok := c.Targets[e.DevHub]; !ok {
			add("environments.%s.devhub: %q is not a configured target", name, e.DevHub)
		}
		if e.Reserve != nil {
			if p := e.Reserve.Problem(); p != "" {
				add("environments.%s.reserve.%s", name, p)
			}
		}
	}

	for _, name := range sortedKeys(c.Pipelines) {
		for i, s := range c.Pipelines[name] {
			if strings.TrimSpace(s.Run) == "" {
				add("pipelines.%s[%d]: empty step", name, i)
			}
			if s.Target != "" {
				_, isTarget := c.Targets[s.Target]
				_, isEnv := c.Environments[s.Target]
				if !isTarget && !isEnv {
					add("pipelines.%s[%d].target: %q is not a configured target or environment", name, i, s.Target)
				}
			}
		}
	}
	if v := c.Analyze.ConfigFile; v != "" {
		if err := CheckFilePath(v); err != nil {
			add("analyze.config_file: %v", err)
		}
	}
	for i, v := range c.Analyze.Target {
		if err := CheckFilePath(v); err != nil {
			add("analyze.target[%d]: %v", i, err)
		}
	}
	problems = append(problems, checkLogins(c)...)
	problems = append(problems, checkReads(c)...)
	problems = append(problems, checkOperations(c)...)
	problems = append(problems, checkTools(c)...)
	problems = append(problems, checkAgents(c)...)
	return problems
}

// canonicalOrgID compares 15- and 18-character Ids by their first 15 characters, which are
// the case-sensitive Id itself. The last 3 are a checksum suffix.
func canonicalOrgID(id string) string {
	if len(id) > 15 {
		return id[:15]
	}
	return id
}

// EnvRefs lists every $VAR the config refers to, sorted and without duplicates.
func EnvRefs(c *Config) []string {
	set := map[string]bool{}
	note := func(v string) {
		if m := envRefPattern.FindStringSubmatch(v); m != nil {
			set[m[1]] = true
		}
	}
	for _, t := range c.Targets {
		for _, v := range []string{t.ID, t.Auth.Username, t.Auth.ClientID, t.Auth.Key, t.Auth.URL, t.Auth.Token} {
			note(v)
		}
		for _, a := range t.Logins {
			for _, v := range []string{a.Username, a.ClientID, a.Key, a.URL, a.Token} {
				note(v)
			}
		}
		for _, a := range t.Agents {
			note(a.User)
		}
	}
	for _, e := range c.Environments {
		note(e.Shape)
	}
	for _, v := range c.Telemetry.OTLP.Headers {
		note(v)
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// checkProtectedPaths checks policy.protected_paths. An entry is a clean relative path that may
// hold the glob characters * and ?, and ** as a whole segment. The characters that other tools
// read as glob, negation or pathspec syntax are refused, so every entry has one reading.
func checkProtectedPaths(entries []string) []string {
	var problems []string
	seen := map[string]bool{}
	for i, v := range entries {
		add := func(format string, args ...any) {
			problems = append(problems, fmt.Sprintf("policy.protected_paths[%d]: ", i)+fmt.Sprintf(format, args...))
		}
		if err := CheckFilePath(v); err != nil {
			add("%v", err)
			continue
		}
		if strings.HasPrefix(v, "!") {
			add("%q starts with !, which is not supported. An entry only adds paths", v)
			continue
		}
		if strings.ContainsAny(v, "[]{}") {
			add("%q holds [ ] { or }, which are not supported. Use * and ? inside a segment, or ** as a whole segment", v)
			continue
		}
		bad := false
		for _, seg := range strings.Split(v, "/") {
			if strings.Contains(seg, "**") && seg != "**" {
				add("%q uses ** inside a segment. Write ** as a whole segment, such as a/**/b", v)
				bad = true
				break
			}
		}
		if bad {
			continue
		}
		if seen[v] {
			add("%q is listed twice", v)
		}
		seen[v] = true
	}
	return problems
}
