package config

import (
	"strings"
	"testing"
)

func TestProtectedPathsChecked(t *testing.T) {
	ok := Default("salesforce")
	ok.Policy.ProtectedPaths = []string{
		"scripts/benchmarks", "config/sharing-defaults.json", "force-app/**/sharingRules/*.xml", "**/*.rego", "scripts/run.?h",
	}
	if problems := Check(ok); len(problems) > 0 {
		t.Fatalf("good entries refused: %v", problems)
	}
	cases := []struct {
		name  string
		paths []string
		want  string
	}{
		{"empty", []string{""}, "policy.protected_paths[0]: "},
		{"absolute", []string{"scripts", "/etc"}, "policy.protected_paths[1]: "},
		{"outside", []string{"../x"}, "policy.protected_paths[0]: "},
		{"dot", []string{"."}, "policy.protected_paths[0]: "},
		{"trailing slash", []string{"scripts/"}, "policy.protected_paths[0]: "},
		{"backslash", []string{`scripts\x`}, "policy.protected_paths[0]: "},
		{"leading colon", []string{":(glob)x"}, "policy.protected_paths[0]: "},
		{"leading dash", []string{"-x"}, "policy.protected_paths[0]: "},
		{"leading bang", []string{"!scripts"}, "policy.protected_paths[0]: "},
		{"bracket", []string{"a/[ab].txt"}, "policy.protected_paths[0]: "},
		{"close bracket", []string{"a]"}, "policy.protected_paths[0]: "},
		{"open brace", []string{"a/{x,y}"}, "policy.protected_paths[0]: "},
		{"close brace", []string{"a}"}, "policy.protected_paths[0]: "},
		{"double star inside a segment", []string{"a**b"}, "policy.protected_paths[0]: "},
		{"double star suffix", []string{"a/b**"}, "policy.protected_paths[0]: "},
		{"triple star", []string{"a/***"}, "policy.protected_paths[0]: "},
		{"duplicate", []string{"a", "b", "a"}, "policy.protected_paths[2]: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Default("salesforce")
			c.Policy.ProtectedPaths = tc.paths
			problems := Check(c)
			if len(problems) != 1 || !strings.HasPrefix(problems[0], tc.want) {
				t.Fatalf("problems %v, want one starting %q", problems, tc.want)
			}
		})
	}
}

func TestProtectedPathsParse(t *testing.T) {
	c, err := Parse([]byte("version: 1\npolicy:\n  protected_paths:\n    - scripts/bench\n    - \"**/*.rego\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Policy.ProtectedPaths; len(got) != 2 || got[0] != "scripts/bench" || got[1] != "**/*.rego" {
		t.Fatalf("protected_paths = %v", got)
	}
	if _, err := Parse([]byte("version: 1\npolicy:\n  protected_paths: []\n")); err == nil {
		t.Fatal("an empty protected_paths list was accepted")
	}
	if _, err := Parse([]byte("version: 1\npolicy:\n  protected_paths: scripts\n")); err == nil {
		t.Fatal("a string protected_paths was accepted")
	}
}
