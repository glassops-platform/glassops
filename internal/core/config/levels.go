package config

import (
	"fmt"
	"slices"
	"sort"

	"gopkg.in/yaml.v3"
)

// LevelList is the test levels a tier allows. In YAML it is a single level, which is a list of
// one, or a non-empty list of distinct levels. The first entry is the tier's default.
type LevelList []string

// UnmarshalYAML accepts "RunLocalTests" and ["RunLocalTests", "RunRelevantTests"]. The schema
// has already checked the levels, so this only reads the two shapes.
func (l *LevelList) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		*l = LevelList{n.Value}
		return nil
	case yaml.SequenceNode:
		var list []string
		if err := n.Decode(&list); err != nil {
			return err
		}
		*l = LevelList(list)
		return nil
	}
	return fmt.Errorf("line %d: a test level is a name or a list of names", n.Line)
}

// First returns the default level, the first entry, or "" for an empty list.
func (l LevelList) First() string {
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

// Contains reports whether level is one of the list's levels.
func (l LevelList) Contains(level string) bool { return slices.Contains(l, level) }

// LevelsFor returns the levels a tier allows: the tier's own entry, else the "default" entry,
// else nil, which leaves the provider on its own default.
func LevelsFor(levels map[string]LevelList, tier string) LevelList {
	if l := levels[tier]; len(l) > 0 {
		return l
	}
	return levels["default"]
}

// SalesforceTestLevels are the levels salesforce.test_level may name.
var SalesforceTestLevels = []string{"NoTestRun", "RunSpecifiedTests", "RunLocalTests", "RunRelevantTests", "RunAllTestsInOrg"}

// checkLevels returns one problem per tier whose list is empty, repeats a level, or, when valid
// is not nil, names a level that is not in valid. The schema checks the same for a file. This
// covers a config built in code.
func checkLevels(setting string, levels map[string]LevelList, valid []string) []string {
	tiers := make([]string, 0, len(levels))
	for t := range levels {
		tiers = append(tiers, t)
	}
	sort.Strings(tiers)
	var out []string
	for _, tier := range tiers {
		list := levels[tier]
		if len(list) == 0 {
			out = append(out, fmt.Sprintf("%s.%s: lists no level", setting, tier))
			continue
		}
		seen := map[string]bool{}
		for _, lv := range list {
			switch {
			case lv == "":
				out = append(out, fmt.Sprintf("%s.%s: a level is empty", setting, tier))
			case seen[lv]:
				out = append(out, fmt.Sprintf("%s.%s: level %s is listed twice", setting, tier, lv))
			case valid != nil && !slices.Contains(valid, lv):
				out = append(out, fmt.Sprintf("%s.%s: %q is not a test level", setting, tier, lv))
			}
			seen[lv] = true
		}
	}
	return out
}
