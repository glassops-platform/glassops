package config

import (
	"strings"
	"testing"
)

const reserveBase = `version: 1
provider: salesforce
targets:
  devhub:
    id: 00D000000000001AAA
    tier: devhub
    auth: { method: sfdx-url, url: $HUB }
environments:
  ephemeral:
    devhub: devhub
`

func parseReserve(t *testing.T, reserve string) (*Config, error) {
	t.Helper()
	body := reserveBase
	if reserve != "" {
		body += "    reserve:\n      api_requests: " + reserve + "\n"
	}
	return Parse([]byte(body))
}

func TestReserveAcceptsShareAndCount(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want int
	}{
		{"0.4", 15000, 6000},
		{"0.4", 15001, 6001}, // a share is rounded up
		{"0.999", 100, 100},
		{"1", 15000, 1},
		{"2500", 15000, 2500},
		{"2500.0", 15000, 2500},
	}
	for _, tc := range cases {
		cfg, err := parseReserve(t, tc.in)
		if err != nil {
			t.Fatalf("api_requests %s: %v", tc.in, err)
		}
		r := cfg.Environments["ephemeral"].Reserve
		if r == nil {
			t.Fatalf("api_requests %s: Reserve is nil", tc.in)
		}
		if got := r.Count(tc.max); got != tc.want {
			t.Errorf("api_requests %s, max %d: Count = %d, want %d", tc.in, tc.max, got, tc.want)
		}
	}
}

func TestReserveRefusesBadValues(t *testing.T) {
	for _, in := range []string{"0", "-1", "-0.4", "1.5", "2500.5", "junk", `"0.4"`, "null", ".nan", ".inf"} {
		if _, err := parseReserve(t, in); err == nil {
			t.Errorf("api_requests %s was accepted", in)
		}
	}
}

func TestReserveErrorNamesTheKey(t *testing.T) {
	_, err := parseReserve(t, "1.5")
	if err == nil {
		t.Fatal("1.5 was accepted")
	}
	t.Log(err)
	if !strings.Contains(err.Error(), "api_requests") {
		t.Fatalf("error does not name api_requests: %v", err)
	}
}

func TestReserveRuleCatchesValuesTheSchemaWouldNot(t *testing.T) {
	for _, v := range []float64{0, -1, 1.5} {
		cfg := &Config{
			Targets:      map[string]Target{"devhub": {ID: "00D000000000001AAA"}},
			Environments: map[string]Environment{"e": {DevHub: "devhub", Reserve: &Reserve{APIRequests: v}}},
		}
		var found bool
		for _, p := range Check(cfg) {
			if strings.Contains(p, "environments.e.reserve.api_requests") {
				found = true
			}
		}
		if !found {
			t.Errorf("Check accepted api_requests %v", v)
		}
	}
}

func TestReserveIsOptional(t *testing.T) {
	cfg, err := parseReserve(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Environments["ephemeral"].Reserve != nil {
		t.Fatal("Reserve is set without a reserve key")
	}
}

func TestReserveRefusesUnknownKeyAndMissingAPIRequests(t *testing.T) {
	for _, body := range []string{
		reserveBase + "    reserve: {}\n",
		reserveBase + "    reserve:\n      api_requests: 0.4\n      scratch: 1\n",
	} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("accepted:\n%s", body)
		}
	}
}
