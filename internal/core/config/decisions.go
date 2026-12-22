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
	decisionValuePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._#-]{0,31}$`)
	decisionRunPattern   = regexp.MustCompile(`[A-Za-z0-9]{10,}`)
)

// longestWord is the longest run of letters a reference may hold. A run of 10 or more that has a
// digit in it is refused whatever its length, which still leaves room for a date.
const longestWord = 16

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
		if !slices.Contains(DecisionRules, first) && (len(key) > 40 || looksLikeSecret(key)) {
			problems = append(problems, "policy.decisions: a key is not a rule name and is not shown, because it looks like a secret. A key is a check name and the value is the reference")
			continue
		}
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
			add("not a decision reference. Use 1 to 32 letters, digits and . _ # -, such as ADR-044. A URL or a sentence is not accepted")
		case looksLikeSecret(v):
			add("the value looks like a secret or an Id. Use a short reference, such as ADR-044")
		}
	}
	return problems
}

// looksLikeSecret reports a run of letters and digits that an org Id, a hash or a token has and a
// reference does not need. It catches a value pasted by mistake. It is not a secret scanner: a
// secret made of short parts passes.
func looksLikeSecret(v string) bool {
	for _, run := range decisionRunPattern.FindAllString(v, -1) {
		if strings.ContainsAny(run, "0123456789") || len(run) > longestWord {
			return true
		}
	}
	return false
}
