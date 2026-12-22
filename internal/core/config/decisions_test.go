package config

import (
	"strings"
	"testing"
)

func TestDecisionsAccepted(t *testing.T) {
	c, err := Parse([]byte(`version: 1
policy:
  decisions:
    coverage_min: ADR-044
    window: D09-14
    window.prod: PORTFOLIO-ADR-037
    validate_passed: DEC-2026.12
    rego: "SEC#12"
    rego.protected_profile: ADR-060
    rego.team.rule-1: a
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Policy.Decisions["window.prod"]; got != "PORTFOLIO-ADR-037" || len(c.Policy.Decisions) != 7 {
		t.Fatalf("decisions = %v", c.Policy.Decisions)
	}
}

func TestDecisionsRefused(t *testing.T) {
	cases := []struct{ name, key, value, want string }{
		{"empty", "coverage_min", "", "not a decision reference"},
		{"too long", "coverage_min", strings.Repeat("ab-", 11), "not a decision reference"},
		{"url", "coverage_min", "https://example.com/adr/44", "not a decision reference"},
		{"path", "coverage_min", "docs/adr/044.md", "not a decision reference"},
		{"email", "coverage_min", "a@example.com", "not a decision reference"},
		{"space", "coverage_min", "ADR 044", "not a decision reference"},
		{"two references", "coverage_min", "ADR-044,ADR-045", "not a decision reference"},
		{"newline", "coverage_min", "ADR-044\n", "not a decision reference"},
		{"variable", "coverage_min", "$DECISION", "not a decision reference"},
		{"table cell", "coverage_min", "ADR|044", "not a decision reference"},
		{"15 character Id", "coverage_min", "00D000000000001", "looks like a secret or an Id"},
		{"18 character Id", "coverage_min", "x-00D000000000001AAA", "looks like a secret or an Id"},
		{"commit", "coverage_min", "7f00da08fb33a966f670b761d30dc33c29f27992", "not a decision reference"},
		{"UUID", "coverage_min", "123e4567-e89b-12d3-a456-426614174000", "not a decision reference"},
		{"split Id", "coverage_min", "00D5g000001-AbCdEAK", "looks like a secret or an Id"},
		{"card number", "coverage_min", "1234567890123456", "looks like a secret or an Id"},
		{"long word", "coverage_min", strings.Repeat("a", 17), "looks like a secret or an Id"},
		{"unknown rule", "guard", "ADR-044", "unknown rule"},
		{"close to a rule", "coverage", "ADR-044", "unknown rule"},
		{"case", "Coverage_min", "ADR-044", "unknown rule"},
		{"empty key", "", "ADR-044", "not a rule name"},
		{"trailing dot", "rego.", "ADR-044", "not a rule name"},
		{"empty part", "rego..x", "ADR-044", "not a rule name"},
		{"key with a space", "rego.a b", "ADR-044", "not a rule name"},
		{"long key", "rego." + strings.Repeat("a", 120), "ADR-044", "not a rule name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Default("salesforce")
			c.Policy.Decisions = map[string]string{tc.key: tc.value}
			problems := Check(c)
			if len(problems) != 1 || !strings.HasPrefix(problems[0], "policy.decisions."+tc.key+": ") || !strings.Contains(problems[0], tc.want) {
				t.Fatalf("problems %q, want one with %q", problems, tc.want)
			}
			if len(tc.value) > 3 && strings.Contains(problems[0], tc.value) {
				t.Fatalf("the message repeats the refused value: %q", problems[0])
			}
		})
	}
}

func TestDecisionsAcceptOrdinaryReferences(t *testing.T) {
	for _, v := range []string{
		"ADR-044", "D09-14", "PLATFORM-1234", "SEC-2026#4", "ADR_0007", "DEC-20261221", "2026-12-21.3",
		"PORTFOLIO-ADR-037", "ARCHITECTURE-012", "da59259", "RFC2119",
	} {
		c := Default("salesforce")
		c.Policy.Decisions = map[string]string{"coverage_min": v}
		if problems := Check(c); len(problems) != 0 {
			t.Errorf("%s refused: %v", v, problems)
		}
	}
}

// A secret pasted on the wrong side of the colon is not repeated either.
func TestDecisionsNeverRepeatASecretKey(t *testing.T) {
	for _, key := range []string{"ghp_1234567890abcdefghijklmnopqrstuvwx", "00D000000000001AAA", strings.Repeat("ab-", 14)} {
		c := Default("salesforce")
		c.Policy.Decisions = map[string]string{key: "ADR-044"}
		problems := Check(c)
		if len(problems) != 1 || strings.Contains(problems[0], key) || !strings.Contains(problems[0], "not a rule name") {
			t.Errorf("problems %q", problems)
		}
	}
}

func TestNullKeyIsRefused(t *testing.T) {
	for _, doc := range []string{
		"version: 1\npolicy:\n  decisions:\n    null: ADR-1\n",
		"version: 1\npolicy:\n  decisions:\n    ~: ADR-1\n",
		"version: 1\npolicy:\n  decisions:\n    ? \n    : ADR-1\n",
	} {
		if _, err := Parse([]byte(doc)); err == nil || !strings.Contains(err.Error(), "null") {
			t.Errorf("%q: error %v, want one about a null key", doc, err)
		}
	}
}

// The schema runs before Check, so its messages must not repeat a refused value either.
func TestDecisionsParseNeverRepeatsAValue(t *testing.T) {
	for _, secret := range []string{"00D000000000001AAA", strings.Repeat("Ab1", 30)} {
		_, err := Parse([]byte("version: 1\npolicy:\n  decisions:\n    coverage_min: " + secret + "\n"))
		if err == nil {
			t.Fatalf("%d characters accepted", len(secret))
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the error repeats the value: %v", err)
		}
	}
	for _, bad := range []string{"{}", "ADR-044", "[ADR-044]", "{ coverage_min: 44 }", "{ coverage_min: [ADR-044] }"} {
		if _, err := Parse([]byte("version: 1\npolicy:\n  decisions: " + bad + "\n")); err == nil {
			t.Fatalf("decisions: %s was accepted", bad)
		}
	}
}
