package policy

import (
	"strings"

	"github.com/glassops-platform/glassops/internal/core/config"
)

// Reference returns the decision reference policy.decisions gives the check named rule, or ""
// when it gives none. The most specific key wins: window.prod is tried before window, and
// rego.protected_profile before rego.
func Reference(cfg *config.Config, rule string) string {
	if cfg == nil {
		return ""
	}
	for name := rule; ; {
		if ref, ok := cfg.Policy.Decisions[name]; ok {
			return ref
		}
		i := strings.LastIndexByte(name, '.')
		if i < 0 {
			return ""
		}
		name = name[:i]
	}
}

// Annotate sets each rule result's Decision from cfg and changes nothing else. It replaces a
// Decision an evaluator set, so the config is the only source.
func Annotate(cfg *config.Config, results []Result) {
	for i := range results {
		results[i].Decision = Reference(cfg, results[i].Rule)
	}
}
