package config

import (
	"fmt"
	"strings"

	"github.com/glassops-platform/glassops/internal/core/agentevidence"
)

// checkPolicyAgents checks what the schema cannot of policy.agents: that each trailer pattern
// compiles.
func checkPolicyAgents(a AgentsPolicy) []string {
	var problems []string
	for i, p := range a.Trailers {
		if _, err := agentevidence.CompileTrailer(p); err != nil {
			msg := strings.TrimPrefix(err.Error(), "error parsing regexp: ")
			problems = append(problems, fmt.Sprintf("policy.agents.trailers[%d]: not a regular expression: %s", i, msg))
		}
	}
	return problems
}
