package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
)

func TestDoctorAgentActor(t *testing.T) {
	cfg := policyConfig("  agents:\n    identities: [Team-Agent, \"helper[bot]\"]\n")
	sigstore := strings.Replace(cfg, "  permit_ttl: 90m\n", "  permit_ttl: 90m\n  permit: { signing: sigstore, identity: x, issuer: y }\n", 1)
	for name, tc := range map[string]struct {
		cfg    string
		env    map[string]string
		status run.Status
		holds  []string
	}{
		"a person with every credential": {cfg, map[string]string{"GITHUB_ACTOR": "alice", permit.KeyEnv: doctorSecretValue, "SF_PROD_AUTH_URL": doctorSecretValue}, "", nil},
		"no identities configured":       {gateConfig, map[string]string{"GITHUB_ACTOR": "team-agent", permit.KeyEnv: doctorSecretValue}, "", nil},
		"an agent with nothing":          {cfg, map[string]string{"GITHUB_ACTOR": "team-agent", "SF_SCRATCH_AUTH_URL": doctorSecretValue}, run.StatusPass, nil},
		"an agent with the PERMIT key":   {cfg, map[string]string{"GITHUB_ACTOR": "team-agent", permit.KeyEnv: doctorSecretValue}, run.StatusFail, []string{permit.KeyEnv}},
		"an agent with an org login":     {cfg, map[string]string{"GITHUB_ACTOR": "helper[bot]", "SF_QA_AUTH_URL": doctorSecretValue}, run.StatusFail, []string{"SF_QA_AUTH_URL for target qa"}},
		"an agent re-ran a person's run": {cfg, map[string]string{"GITHUB_ACTOR": "alice", "GITHUB_TRIGGERING_ACTOR": "team-agent", permit.KeyEnv: doctorSecretValue}, run.StatusFail, []string{permit.KeyEnv}},
		"a person re-ran an agent's run": {cfg, map[string]string{"GITHUB_ACTOR": "team-agent", "GITHUB_TRIGGERING_ACTOR": "alice", permit.KeyEnv: doctorSecretValue}, run.StatusFail, []string{permit.KeyEnv}},
		"an agent that can sign":         {sigstore, map[string]string{"GITHUB_ACTOR": "team-agent", permit.OIDCRequestURLEnv: "https://x.example", permit.OIDCRequestTokenEnv: doctorSecretValue}, run.StatusFail, []string{"OIDC"}},
		"OIDC without Sigstore":          {cfg, map[string]string{"GITHUB_ACTOR": "team-agent", permit.OIDCRequestURLEnv: "https://x.example", permit.OIDCRequestTokenEnv: doctorSecretValue}, run.StatusPass, nil},
	} {
		t.Run(name, func(t *testing.T) {
			// A push and a manual run are checked too, not only pull requests.
			for _, event := range []string{"push", "workflow_dispatch"} {
				h, code := doctorEvent(t, tc.cfg, event, tc.env)
				noSecretPrinted(t, h)
				r := h.result(t, "doctor")
				i := slices.IndexFunc(r.Checks, func(c run.Check) bool { return c.Name == "agent.actor" })
				if tc.status == "" {
					if i >= 0 {
						t.Fatalf("%s: %+v", event, r.Checks[i])
					}
					continue
				}
				if i < 0 || r.Checks[i].Status != tc.status {
					t.Fatalf("%s: agent.actor missing or wrong: %+v", event, r.Checks)
				}
				for _, w := range tc.holds {
					if !strings.Contains(r.Checks[i].Detail, w) {
						t.Errorf("%s: %q does not name %s", event, r.Checks[i].Detail, w)
					}
				}
				if tc.status == run.StatusFail && code != exitcode.Fail {
					t.Errorf("%s: exit %d", event, code)
				}
			}
		})
	}
}

func TestDoctorWarnsAboutAgentListsThatDoNothing(t *testing.T) {
	for cfg, want := range map[string]bool{
		"  agents:\n    ignore: []\n":                          true,
		"  agents:\n    trailers: ['^X:']\n":                   true,
		"  agents:\n    evidence: true\n    ignore: []\n":      false,
		"  agents:\n    identities: [x]\n":                     false,
		"  agents:\n    evidence: true\n    trailers: ['x']\n": false,
	} {
		h, _ := doctorEvent(t, policyConfig(cfg), "push", nil)
		if got := strings.Contains(h.out.String(), "do nothing until policy.agents.evidence"); got != want {
			t.Errorf("%q: warned %v, want %v", cfg, got, want)
		}
	}
}

func TestPolicyAgentsConfig(t *testing.T) {
	for y, want := range map[string]string{
		"evidence: true":                     "",
		"ignore: []":                         "",
		"trailers: []":                       "",
		"identities: ['dependabot[bot]', a]": "",
		"identities: ['a_corp']":             "",
		"{}":                                 "agents",
		"identities: ['@alice']":             "identities",
		"identities: ['a b']":                "identities",
		"ignore: ['']":                       "ignore",
		"trailers: ['']":                     "trailers",
		"trailers: ['ok', '(']":              "policy.agents.trailers[1]: not a regular expression",
		"trailers: ['(?=x)']":                "policy.agents.trailers[0]",
		"unknown: 1":                         "unknown",
		"evidence: yes please":               "evidence",
	} {
		_, err := config.Parse([]byte(policyConfig("  agents: {" + strings.Trim(y, "{}") + "}\n")))
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", y, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: error %v, want %q", y, err, want)
		}
	}
	cfg := mustParse(t, policyConfig("  agents:\n    evidence: true\n    ignore: []\n"))
	if a := cfg.Policy.Agents; !a.Evidence || a.Ignore == nil || a.Trailers != nil {
		t.Fatalf("an empty list and an absent one must differ: %+v", a)
	}
}
