package config

import (
	"strings"
	"testing"
)

const agentsBase = `version: 1
provider: salesforce
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_URL }
    agents:
`

func TestAgentsLoad(t *testing.T) {
	c, err := Parse([]byte(agentsBase + `      Shop_Agent: { user: $SHOP_AGENT_USER }
      Help_Agent: { user: help.agent@example.com, release: switch }
`))
	if err != nil {
		t.Fatal(err)
	}
	a := c.Targets["prod"].Agents
	if a["Shop_Agent"].User != "$SHOP_AGENT_USER" || a["Shop_Agent"].ReleaseMode() != AgentReleaseSwitch || a["Help_Agent"].Release != "switch" {
		t.Fatalf("agents = %+v", a)
	}
}

func TestAgentsProblems(t *testing.T) {
	cases := map[string]string{
		"      Shop_Agent: { release: switch }\n":                        "/targets/prod/agents/Shop_Agent: missing property 'user'",
		"      Shop_Agent: { user: a@example.com, release: in_place }\n": "/targets/prod/agents/Shop_Agent/release: value must be 'switch'",
		"      Shop__Agent: { user: a@example.com }\n":                   "'Shop__Agent' does not match pattern",
		"      Shop_Agent: { user: \"\" }\n":                             "Shop_Agent",
	}
	for body, want := range cases {
		_, err := Parse([]byte(agentsBase + body))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", body, err, want)
		}
	}
}

func TestResolveRef(t *testing.T) {
	lookup := func(k string) (string, bool) {
		if k == "SET" {
			return "value", true
		}
		return "", false
	}
	for in, want := range map[string]string{"$SET": "value", "plain@example.com": "plain@example.com", "$UNSET": "", "": ""} {
		got, ok := ResolveRef(in, lookup)
		if got != want || ok != (want != "") {
			t.Errorf("ResolveRef(%q) = %q, %v", in, got, ok)
		}
	}
}

func TestAgentsNeedTheSalesforceProvider(t *testing.T) {
	yaml := strings.Replace(agentsBase, "provider: salesforce", "provider: exec", 1) + "      Shop_Agent: { user: a@example.com }\n"
	_, err := Parse([]byte(yaml))
	if err == nil || !strings.Contains(err.Error(), "provider salesforce only") {
		t.Fatalf("err = %v", err)
	}
}
