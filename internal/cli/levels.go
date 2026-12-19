package cli

import (
	"fmt"
	"strings"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
)

// testLevelEnv is the variable --test-level falls back to.
const testLevelEnv = "GLASSOPS_TEST_LEVEL"

// The values of validate.test_level_source, test.level_source and permit.test_level_source.
const (
	levelSourceDefault  = "default"
	levelSourceArgument = "argument"
)

// Fact names gate sets in the facts document for the PERMIT's test level, which Rego reads.
const (
	factPermitTestLevel       = "permit.test_level"
	factPermitTestLevelSource = "permit.test_level_source"
)

// Setting names, for messages.
const (
	settingSalesforceLevel = "salesforce.test_level"
	settingTestLevel       = "test.level"
)

// chosenTestLevel is the level the run chose: --test-level, else GLASSOPS_TEST_LEVEL, else "".
func (app *App) chosenTestLevel(g *globals) string {
	if v := strings.TrimSpace(g.testLevel); v != "" {
		return v
	}
	return strings.TrimSpace(app.Getenv(testLevelEnv))
}

// levelPick is the test level a command runs at and where it came from.
type levelPick struct {
	Level string
	// Source is levelSourceDefault, or levelSourceArgument when the run chose it.
	Source string
}

// pickLevel resolves the test level for tier from levels, the setting's map. With nothing
// chosen it is the tier's first level, or "" when none is configured, which leaves the provider
// on its own default. A chosen level must be in the tier's list, and anything else, including
// any choice for a tier that lists none, is an error with exit code 2. The error names the
// allowed levels and is returned before any login.
func pickLevel(setting string, levels map[string]config.LevelList, tier, chosen string) (levelPick, error) {
	list := config.LevelsFor(levels, tier)
	if chosen == "" {
		return levelPick{Level: list.First(), Source: levelSourceDefault}, nil
	}
	if !list.Contains(chosen) {
		allowed := "it lists none for this tier"
		if len(list) > 0 {
			allowed = "allowed: " + strings.Join(list, ", ")
		}
		return levelPick{}, &exitcode.ExitError{Code: exitcode.Error, Err: fmt.Errorf(
			"test level %q is not allowed for tier %s, %s lists the levels a tier may run (%s)", chosen, tier, setting, allowed)}
	}
	return levelPick{Level: chosen, Source: levelSourceArgument}, nil
}

// levelsText describes a tier's allowed levels for doctor: "RunLocalTests (default), RunRelevantTests".
func levelsText(list config.LevelList) string {
	out := make([]string, 0, len(list))
	for i, l := range list {
		if i == 0 {
			l += " (default)"
		}
		out = append(out, l)
	}
	return strings.Join(out, ", ")
}
