package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// DecisionRules are the first segments a policy.decisions key may have: the built-in rules,
// validate_passed and rego.
var DecisionRules = []string{
	"plan_not_empty", "window", "blackout", "coverage_min", "destructive_needs_label",
	"separation_of_duties", "analyzer_max_severity", "validate_passed", "rego",
}

var (
	decisionKeyPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,119}$`)
	decisionValuePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._#-]{0,63}$`)
	decisionRunPattern   = regexp.MustCompile(`[A-Za-z0-9]{15,}`)
)

// longestPlainRun is the longest run of only letters or only digits a reference may hold.
const longestPlainRun = 24

// checkDecisions checks policy.decisions. A value ends up in signed, published PERMITs, so it
// must be a short reference, never a URL, an address, an Id or a key. A refused value is not
// repeated in the message, because it may be a secret pasted by mistake.
func checkDecisions(decisions map[string]string) []string {
	var problems []string
	for _, key := range sortedKeys(decisions) {
		add := func(format string, args ...any) {
			problems = append(problems, fmt.Sprintf("policy.decisions.%s: ", key)+fmt.Sprintf(format, args...))
		}
		first, _, _ := strings.Cut(key, ".")
		switch {
		case !decisionKeyPattern.MatchString(key) || strings.HasSuffix(key, ".") || strings.Contains(key, ".."):
			add("not a rule name. Use letters, digits, _ and -, with single dots between parts")
			continue
		case !slices.Contains(DecisionRules, first):
			add("unknown rule. Use one of %s", strings.Join(DecisionRules, ", "))
			continue
		}
		switch v := decisions[key]; {
		case !decisionValuePattern.MatchString(v):
			add("not a decision reference. Use 1 to 64 letters, digits and . _ # -, such as ADR-044. A URL or a sentence is not accepted")
		case looksLikeSecret(v):
			add("the value looks like a secret or an Id. Use a short reference, such as ADR-044")
		}
	}
	return problems
}

// looksLikeSecret reports a run of 15 or more letters and digits that mixes both, as an org Id,
// a hash or a token does, or a longer run of one of them than any reference needs.
func looksLikeSecret(v string) bool {
	for _, run := range decisionRunPattern.FindAllString(v, -1) {
		mixed := strings.ContainsAny(run, "0123456789") && strings.Trim(run, "0123456789") != ""
		if mixed || len(run) > longestPlainRun {
			return true
		}
	}
	return false
}
