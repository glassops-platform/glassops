package evidence

import (
	"sort"
	"strings"

	"github.com/glassops-platform/glassops/internal/core/agentevidence"
	"github.com/glassops-platform/glassops/internal/core/permit"
)

// maxRollupIdentities is the most agent identities the rollup lists.
const maxRollupIdentities = 20

// AgentCount counts what the deploy and policy PERMITs recorded about coding agents. The other
// kinds cover no change, so they are in none of its numbers.
type AgentCount struct {
	// WithEvidence and WithoutEvidence split the PERMITs by whether gate recorded provenance. A
	// PERMIT without it says nothing about agents.
	WithEvidence    int `json:"permits_with_evidence"`
	WithoutEvidence int `json:"permits_without_evidence"`
	// Complete and Incomplete split WithEvidence.
	Complete   int `json:"complete"`
	Incomplete int `json:"incomplete"`
	// AgentAuthored is how many PERMITs show an agent. NoneFoundIncomplete is how many show none
	// with incomplete evidence, so an agent may have been missed there.
	AgentAuthored       int             `json:"agent_authored"`
	NoneFoundIncomplete int             `json:"none_found_incomplete"`
	BySource            map[string]int  `json:"by_source"`
	Identities          []IdentityCount `json:"identities"`
	// MoreIdentities is how many identities the list leaves out.
	MoreIdentities int            `json:"more_identities,omitempty"`
	Reasons        map[string]int `json:"reasons"`
}

// IdentityCount is one agent identity and the PERMITs that name it.
type IdentityCount struct {
	Identity string `json:"identity"`
	Permits  int    `json:"permits"`
}

// rollupProvenance is the part of a PERMIT's provenance the rollup counts.
type rollupProvenance struct {
	AgentAuthored bool     `json:"agent_authored"`
	Evidence      string   `json:"evidence"`
	Reasons       []string `json:"reasons"`
	Identities    []string `json:"identities"`
	Sources       []string `json:"sources"`
}

type agentTally struct {
	total      AgentCount
	identities map[string]int
}

func newAgentTally() *agentTally {
	return &agentTally{total: AgentCount{BySource: map[string]int{}, Reasons: map[string]int{}}, identities: map[string]int{}}
}

func (t *agentTally) count(p *rollupPermit) {
	if p.Kind != "" && p.Kind != permit.KindDeploy && p.Kind != permit.KindPolicy {
		return
	}
	pr := p.Provenance
	if pr == nil {
		t.total.WithoutEvidence++
		return
	}
	t.total.WithEvidence++
	if pr.Evidence == agentevidence.Complete {
		t.total.Complete++
	} else {
		t.total.Incomplete++
		if !pr.AgentAuthored {
			t.total.NoneFoundIncomplete++
		}
	}
	if pr.AgentAuthored {
		t.total.AgentAuthored++
	}
	once(t.total.BySource, pr.Sources, agentevidence.Clean)
	once(t.identities, pr.Identities, agentevidence.Clean)
	// A reason may name a commit or a pull request after a colon. Only its code is counted.
	once(t.total.Reasons, pr.Reasons, func(s string) string {
		code, _, _ := strings.Cut(s, ":")
		return agentevidence.Clean(code)
	})
}

// once adds one to m for each different key that values give.
func once(m map[string]int, values []string, key func(string) string) {
	seen := map[string]bool{}
	for _, v := range values {
		if k := key(v); k != "" && !seen[k] {
			seen[k] = true
			m[k]++
		}
	}
}

// result returns the counts, or nil when no PERMIT recorded provenance.
func (t *agentTally) result() *AgentCount {
	if t.total.WithEvidence == 0 {
		return nil
	}
	out := t.total
	out.Identities = make([]IdentityCount, 0, len(t.identities))
	for id, n := range t.identities {
		out.Identities = append(out.Identities, IdentityCount{Identity: id, Permits: n})
	}
	sort.Slice(out.Identities, func(i, j int) bool {
		a, b := out.Identities[i], out.Identities[j]
		if a.Permits != b.Permits {
			return a.Permits > b.Permits
		}
		return a.Identity < b.Identity
	})
	if n := len(out.Identities); n > maxRollupIdentities {
		out.MoreIdentities = n - maxRollupIdentities
		out.Identities = out.Identities[:maxRollupIdentities]
	}
	return &out
}

// writeText prints the counts, and nothing when there are none.
func (a *AgentCount) writeText(p func(string, ...any)) {
	if a == nil {
		return
	}
	p("\nAgent evidence\tPERMITs\n")
	p("  recorded\t%d\n", a.WithEvidence)
	p("  not recorded\t%d\n", a.WithoutEvidence)
	p("  complete\t%d\n", a.Complete)
	p("  incomplete\t%d\n", a.Incomplete)
	p("  shows an agent\t%d\n", a.AgentAuthored)
	p("  none found, incomplete\t%d\n", a.NoneFoundIncomplete)
	for _, k := range countKeys(a.BySource) {
		p("  source %s\t%d\n", k, a.BySource[k])
	}
	for _, k := range countKeys(a.Reasons) {
		p("  reason %s\t%d\n", k, a.Reasons[k])
	}
	for _, id := range a.Identities {
		p("  identity %s\t%d\n", id.Identity, id.Permits)
	}
	if a.MoreIdentities > 0 {
		p("  other identities\t%d not listed\n", a.MoreIdentities)
	}
}

func countKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
