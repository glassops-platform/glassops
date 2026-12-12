package config

import (
	"strings"
	"testing"
)

const loginsBase = `version: 1
provider: salesforce
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_URL }
    logins:
      site-build:
        method: jwt
        username: $SF_SITE_USER
        client_id: $SF_SITE_CLIENT
        key: $SF_SITE_KEY
      integration: { method: sfdx-url, url: $SF_INT_URL }
`

func parseLogins(t *testing.T, yaml string) (*Config, error) {
	t.Helper()
	return Parse([]byte(yaml))
}

func TestLoginsBlockLoads(t *testing.T) {
	c, err := parseLogins(t, loginsBase+`pipelines:
  site:
    - step: exec
      run: node build.js
      target: prod
      login: site-build
`)
	if err != nil {
		t.Fatal(err)
	}
	tg := c.Targets["prod"]
	if got := strings.Join(tg.LoginNames(), ","); got != "integration,site-build" {
		t.Fatalf("login names = %s", got)
	}
	if c.Pipelines["site"][0].Login != "site-build" {
		t.Fatalf("step login = %q", c.Pipelines["site"][0].Login)
	}
}

func TestLoginAuth(t *testing.T) {
	c, err := parseLogins(t, loginsBase)
	if err != nil {
		t.Fatal(err)
	}
	tg := c.Targets["prod"]
	def, err := tg.LoginAuth("")
	if err != nil || def.URL != "$SF_PROD_URL" {
		t.Fatalf("default = %+v, %v", def, err)
	}
	a, err := tg.LoginAuth("site-build")
	if err != nil || a.Method != "jwt" || a.Username != "$SF_SITE_USER" {
		t.Fatalf("site-build = %+v, %v", a, err)
	}
	if _, err := tg.LoginAuth("nope"); err == nil || !strings.Contains(err.Error(), "integration, site-build") {
		t.Fatalf("unknown login error = %v", err)
	}
	if _, err := (Target{}).LoginAuth("x"); err == nil || !strings.Contains(err.Error(), "defines no logins") {
		t.Fatalf("no logins error = %v", err)
	}
}

func TestLoginsEnvRefsAreListed(t *testing.T) {
	c, err := parseLogins(t, loginsBase)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(EnvRefs(c), ",")
	for _, want := range []string{"SF_SITE_USER", "SF_SITE_CLIENT", "SF_SITE_KEY", "SF_INT_URL"} {
		if !strings.Contains(got, want) {
			t.Errorf("EnvRefs %s lacks %s", got, want)
		}
	}
}

func TestLoginsRefusals(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"unknown login on a step", loginsBase + "pipelines:\n  p:\n    - { step: exec, run: x, target: prod, login: ghost }\n",
			`pipelines.p[0].login: target prod: login "ghost" is not defined on the target, which has integration, site-build`},
		{"login without target", loginsBase + "pipelines:\n  p:\n    - { step: exec, run: x, login: site-build }\n",
			"pipelines.p[0].login: a login needs target"},
		{"login on an environments only target", loginsBase + `environments:
  e1: { devhub: prod, shape: $SHAPE }
pipelines:
  p:
    - { step: exec, run: x, target: e1, login: site-build }
`, `pipelines.p[0].login: "e1" is an environment`},
		{"login on a target with no logins", `version: 1
provider: salesforce
targets:
  qa: { id: 00D000000000002AAA, tier: qa, auth: { method: sfdx-url, url: $U } }
pipelines:
  p:
    - { step: exec, run: x, target: qa, login: other }
`, "the target defines no logins"},
		{"login on a glassops step", loginsBase + "pipelines:\n  p:\n    - { step: plan, login: site-build }\n", ""},
		{"bad login name upper case", strings.Replace(loginsBase, "site-build:", "Site-Build:", 1), ""},
		{"bad login name leading digit", strings.Replace(loginsBase, "integration:", "1int:", 1), ""},
		{"unknown field in a login", strings.Replace(loginsBase, "integration: { method: sfdx-url,", "integration: { method: sfdx-url, bogus: 1,", 1), ""},
		{"login method missing", strings.Replace(loginsBase, "integration: { method: sfdx-url, url: $SF_INT_URL }", "integration: { url: $SF_INT_URL }", 1), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseLogins(t, tc.yaml)
			if err == nil {
				t.Fatal("config loaded, want a refusal")
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q lacks %q", err, tc.want)
			}
		})
	}
}

// A logins block is accepted by the embedded schema, not only by the Go types.
func TestLoginsSchemaAcceptsLoginsAndStepLogin(t *testing.T) {
	if _, err := parseLogins(t, loginsBase); err != nil {
		t.Fatalf("schema refused logins: %v", err)
	}
}

func TestLoginsDoNotChangeTheOrgIDRule(t *testing.T) {
	c := loginsBase + `  other:
    id: 00D000000000001
    tier: qa
    auth: { method: sfdx-url, url: $U }
`
	if _, err := parseLogins(t, c); err == nil || !strings.Contains(err.Error(), "same org Id") {
		t.Fatalf("two targets with one org Id: %v", err)
	}
}

// The schema takes permit on an op step and refuses it on any other step.
func TestStepPermitSchema(t *testing.T) {
	base := loginsBase + `operations:
  heartbeat:
    target: prod
    run: node heartbeat.js
pipelines:
  keepalive:
`
	if _, err := Parse([]byte(base + "    - step: exec\n      op: heartbeat\n      permit: .glassops/ops/heartbeat.json\n")); err != nil {
		t.Fatalf("op step with permit: %v", err)
	}
	for name, step := range map[string]string{
		"run step":      "    - step: exec\n      run: node x.js\n      permit: p.json\n",
		"glassops step": "    - step: plan\n      permit: p.json\n",
		"absolute":      "    - step: exec\n      op: heartbeat\n      permit: /etc/p.json\n",
		"parent":        "    - step: exec\n      op: heartbeat\n      permit: ../p.json\n",
		"drive":         "    - step: exec\n      op: heartbeat\n      permit: 'C:\\p.json'\n",
	} {
		if _, err := Parse([]byte(base + step)); err == nil {
			t.Fatalf("%s with permit was accepted", name)
		}
	}
}
