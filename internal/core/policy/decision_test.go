package policy

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
)

func decisionsConfig(d map[string]string) *config.Config {
	return &config.Config{Policy: config.Policy{Decisions: d}}
}

func TestReferenceTakesTheMostSpecificKey(t *testing.T) {
	cfg := decisionsConfig(map[string]string{
		"window": "ADR-1", "window.prod": "ADR-2", "rego": "ADR-3", "rego.protected_profile": "ADR-4", "coverage_min": "ADR-5",
	})
	for rule, want := range map[string]string{
		"window": "ADR-1", "window.qa": "ADR-1", "window.prod": "ADR-2",
		"rego": "ADR-3", "rego.other": "ADR-3", "rego.protected_profile": "ADR-4", "rego.protected_profile.x": "ADR-4",
		"coverage_min.org": "ADR-5", "coverage_minimum": "", "blackout": "", "": "", ".": "", "guard": "",
	} {
		if got := Reference(cfg, rule); got != want {
			t.Errorf("Reference(%q) = %q, want %q", rule, got, want)
		}
	}
	if Reference(nil, "window") != "" || Reference(&config.Config{}, "window") != "" {
		t.Error("a config with no decisions gave a reference")
	}
}

// Every built-in rule must accept a key, so a rule added later is not forgotten.
func TestEveryDefaultRuleCanNameADecision(t *testing.T) {
	for _, r := range Default() {
		if !slices.Contains(config.DecisionRules, r.Name()) {
			t.Errorf("config.DecisionRules does not list %q", r.Name())
		}
	}
}

type decisionEvaluator struct {
	name string
	out  []Result
	err  error
}

func (e decisionEvaluator) Name() string { return e.name }
func (e decisionEvaluator) Evaluate(context.Context, Input) ([]Result, error) {
	return slices.Clone(e.out), e.err
}

func TestEvaluateAllReferencesNeverChangeTheVerdict(t *testing.T) {
	evs := []Evaluator{
		decisionEvaluator{name: "go", out: []Result{
			{Rule: "coverage_min", Outcome: Fail, Detail: "low"},
			{Rule: "window.prod", Outcome: Pass, Detail: "open"},
			// An evaluator cannot bring its own reference.
			{Rule: "blackout", Outcome: Skipped, Detail: "none", Decision: "FORGED-1"},
		}},
		decisionEvaluator{name: "rego", err: errors.New("opa is missing")},
	}
	plainAllow, plain, plainErr := EvaluateAll(context.Background(), evs, Input{Config: &config.Config{}})
	allow, got, err := EvaluateAll(context.Background(), evs, Input{Config: decisionsConfig(map[string]string{
		"coverage_min": "ADR-044", "window": "ADR-051", "rego": "ADR-060",
	})})
	if allow || plainAllow || err == nil || plainErr == nil {
		t.Fatalf("allow %v and %v, errors %v and %v, want denies with an error", allow, plainAllow, err, plainErr)
	}
	want := []string{"ADR-044", "ADR-051", "", "ADR-060"}
	if len(got) != len(want) || len(plain) != len(want) {
		t.Fatalf("results %+v", got)
	}
	for i := range got {
		if got[i].Decision != want[i] {
			t.Errorf("%s has decision %q, want %q", got[i].Rule, got[i].Decision, want[i])
		}
		if plain[i].Decision != "" {
			t.Errorf("%s has decision %q with none configured", plain[i].Rule, plain[i].Decision)
		}
		got[i].Decision = ""
	}
	if !reflect.DeepEqual(got, plain) {
		t.Errorf("a reference changed more than itself:\n%+v\n%+v", got, plain)
	}
}
