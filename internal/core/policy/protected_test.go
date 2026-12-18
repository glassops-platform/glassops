package policy

import "testing"

func TestMatchProtected(t *testing.T) {
	cases := []struct {
		entry, file string
		want        bool
	}{
		// Plain entries: a file, or a directory on a path boundary.
		{"glassops.yaml", "glassops.yaml", true},
		{"glassops.yaml", "sub/glassops.yaml", false},
		{"scripts/bench", "scripts/bench", true},
		{"scripts/bench", "scripts/bench/run.sh", true},
		{"scripts/bench", "scripts/bench/a/b/c.sh", true},
		{"scripts/bench", "scripts/benchmarks/run.sh", false},
		{"scripts/bench", "scripts/benchmarks", false},
		{"scripts/bench", "scripts", false},
		// * and ? stay inside one segment.
		{"scripts/*", "scripts/run.sh", true},
		{"scripts/*", "scripts/sub/run.sh", false},
		{"scripts/*", "scripts", false},
		{"scripts/run.?h", "scripts/run.sh", true},
		{"scripts/run.?h", "scripts/run.h", false},
		{"scripts/run.?h", "scripts/run/sh", false},
		{"*.rego", "policy.rego", true},
		{"*.rego", "a/policy.rego", false},
		// * matches dotfiles, git has no hidden files.
		{"*", ".hidden", true},
		{"scripts/*.sh", "scripts/.run.sh", true},
		// A glob never matches a directory prefix.
		{"force-app/*", "force-app", false},
		{"scripts/sub*", "scripts/sub/run.sh", false},
		// A leading **/ matches at any depth.
		{"**/*.rego", "a.rego", true},
		{"**/*.rego", "a/b/c.rego", true},
		{"**/*.rego", "a/b/c.txt", false},
		{"**/x", "x", true},
		{"**/x", "a/x", true},
		{"**/x", "a/xx", false},
		// A middle ** matches zero or more segments.
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"a/**/b", "a/x/y/c", false},
		{"a/**/b", "b", false},
		{"force-app/**/sharingRules/*.xml", "force-app/main/default/sharingRules/Account.xml", true},
		{"force-app/**/sharingRules/*.xml", "force-app/sharingRules/Account.xml", true},
		{"force-app/**/sharingRules/*.xml", "force-app/main/default/sharingRules/sub/Account.xml", false},
		{"force-app/**/sharingRules/*.xml", "force-app/main/default/objects/Account.xml", false},
		// A trailing /** matches everything below, and not the directory itself.
		{"scripts/**", "scripts/run.sh", true},
		{"scripts/**", "scripts/a/b/run.sh", true},
		{"scripts/**", "scripts", false},
		{"scripts/**", "other/run.sh", false},
		{"**", "anything/at/all", true},
		// Case sensitive.
		{"Scripts/*", "scripts/run.sh", false},
		{"glassops.yaml", "GlassOps.yaml", false},
		// Empty input and an unreadable pattern match nothing.
		{"", "a", false},
		{"a", "", false},
		{"[a-*", "a", false},
	}
	for _, tc := range cases {
		if got := MatchProtected(tc.entry, tc.file); got != tc.want {
			t.Errorf("MatchProtected(%q, %q) = %v, want %v", tc.entry, tc.file, got, tc.want)
		}
	}
}

func TestIsGlob(t *testing.T) {
	for entry, want := range map[string]bool{"a/b": false, "a/*": true, "a?": true, "**/x": true, "a.rego": false} {
		if got := IsGlob(entry); got != want {
			t.Errorf("IsGlob(%q) = %v, want %v", entry, got, want)
		}
	}
}
