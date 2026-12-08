package config

import (
	"strings"
	"testing"
)

func TestAnalyzePathsChecked(t *testing.T) {
	ok := Default("salesforce")
	ok.Analyze.ConfigFile = "config/code-analyzer.yml"
	ok.Analyze.Target = []string{"packages", "force-app/**/*.cls"}
	if problems := Check(ok); len(problems) > 0 {
		t.Fatalf("good paths refused: %v", problems)
	}
	cases := []struct {
		name, file string
		target     []string
		want       string
	}{
		{"absolute file", "/etc/code-analyzer.yml", nil, "analyze.config_file"},
		{"file outside", "../code-analyzer.yml", nil, "analyze.config_file"},
		{"file with a flag", "--x", nil, "analyze.config_file"},
		{"target outside", "", []string{"packages", "../other"}, "analyze.target[1]"},
		{"absolute target", "", []string{"/work"}, "analyze.target[0]"},
		{"backslash target", "", []string{`packages\main`}, "analyze.target[0]"},
		{"target is the root", "", []string{"."}, "analyze.target[0]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Default("salesforce")
			c.Analyze.ConfigFile = tc.file
			c.Analyze.Target = tc.target
			problems := Check(c)
			if len(problems) != 1 || !strings.HasPrefix(problems[0], tc.want+": ") {
				t.Fatalf("problems %v, want one starting %s", problems, tc.want)
			}
		})
	}
}
