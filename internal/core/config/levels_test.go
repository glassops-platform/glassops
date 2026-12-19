package config

import (
	"strings"
	"testing"
)

func TestTestLevelsAcceptAStringOrAList(t *testing.T) {
	cfg, err := Parse([]byte(`version: 1
provider: salesforce
targets:
  prod: { id: 00D000000000001AAA, tier: prod, auth: { method: sfdx-url, url: $X } }
salesforce:
  test_level:
    prod: [RunLocalTests, RunRelevantTests]
    default: RunSpecifiedTests
test:
  level:
    prod: [RunLocalTests, RunAllTestsInOrg]
    default: RunLocalTests
`))
	if err != nil {
		t.Fatal(err)
	}
	sf := cfg.Salesforce.TestLevel
	if got := LevelsFor(sf, "prod"); len(got) != 2 || got.First() != "RunLocalTests" || !got.Contains("RunRelevantTests") {
		t.Fatalf("prod = %v", got)
	}
	// A string is a list of one, and a tier with no entry falls back to default.
	if got := LevelsFor(sf, "qa"); len(got) != 1 || got.First() != "RunSpecifiedTests" {
		t.Fatalf("qa = %v", got)
	}
	if got := LevelsFor(cfg.Test.Level, "prod"); got.First() != "RunLocalTests" || !got.Contains("RunAllTestsInOrg") {
		t.Fatalf("test.level prod = %v", got)
	}
	if got := LevelsFor(nil, "prod"); got.First() != "" || got.Contains("x") {
		t.Fatalf("no setting = %v", got)
	}
}

func TestTestLevelListsAreChecked(t *testing.T) {
	const head = "version: 1\nprovider: salesforce\n"
	cases := map[string]string{
		"empty list":              head + "salesforce:\n  test_level:\n    prod: []\n",
		"repeated level":          head + "salesforce:\n  test_level:\n    prod: [RunLocalTests, RunLocalTests]\n",
		"unknown salesforce name": head + "salesforce:\n  test_level:\n    prod: [RunLocalTests, RunSomeTests]\n",
		"not a level":             head + "salesforce:\n  test_level:\n    prod: 3\n",
		"empty test.level list":   head + "test:\n  level:\n    prod: []\n",
		"repeated test.level":     head + "test:\n  level:\n    prod: [a, a]\n",
		"empty test.level name":   head + "test:\n  level:\n    prod: [\"\"]\n",
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestCheckLevelsOnABuiltConfig(t *testing.T) {
	problems := checkLevels("salesforce.test_level", map[string]LevelList{
		"a": {}, "b": {"RunLocalTests", "RunLocalTests"}, "c": {"Nope"}, "d": {"RunLocalTests"},
	}, SalesforceTestLevels)
	text := strings.Join(problems, "\n")
	for _, want := range []string{"a: lists no level", "b: level RunLocalTests is listed twice", `c: "Nope" is not a test level`} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	if len(problems) != 3 {
		t.Fatalf("problems = %v", problems)
	}
}
