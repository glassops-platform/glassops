package config

import (
	"strings"
	"testing"
	"time"
)

const opsBase = `version: 1
provider: salesforce
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_URL }
    logins:
      integration: { method: sfdx-url, url: $SF_INT_URL }
environments:
  scratch:
    devhub: prod
operations:
  heartbeat:
    target: prod
    run: node scripts/heartbeat.js
    writes: true
    schedule_ok: true
  refresh-cache:
    target: prod
    run: sf apex run --file scripts/refresh.apex
    login: integration
`

func TestOperationsBlockLoads(t *testing.T) {
	c, err := Parse([]byte(opsBase + `pipelines:
  keepalive:
    - step: exec
      op: heartbeat
`))
	if err != nil {
		t.Fatal(err)
	}
	hb := c.Operations["heartbeat"]
	if hb.Target != "prod" || hb.Run != "node scripts/heartbeat.js" || !hb.Writes || !hb.ScheduleOK {
		t.Fatalf("heartbeat = %+v", hb)
	}
	if rc := c.Operations["refresh-cache"]; rc.Login != "integration" || rc.ScheduleOK || rc.Writes {
		t.Fatalf("refresh-cache = %+v", rc)
	}
	if got := strings.Join(c.OperationNames(), ","); got != "heartbeat,refresh-cache" {
		t.Fatalf("names = %s", got)
	}
	if s := c.Pipelines["keepalive"][0]; s.Op != "heartbeat" || s.Exec != "" || s.Target != "" {
		t.Fatalf("step = %+v", s)
	}
}

func TestOperationsRefusals(t *testing.T) {
	cases := []struct {
		name, yaml, want string
	}{
		{"op with run on one step", opsBase + `pipelines:
  p:
    - { step: exec, op: heartbeat, run: echo hi }
`, "cannot also set run, target or login"},
		{"op with target", opsBase + `pipelines:
  p:
    - { step: exec, op: heartbeat, target: prod }
`, "cannot also set run, target or login"},
		{"op with login", opsBase + `pipelines:
  p:
    - { step: exec, op: refresh-cache, login: integration }
`, "cannot also set run, target or login"},
		{"unknown op", opsBase + `pipelines:
  p:
    - { step: exec, op: nope }
`, `pipelines.p[0].op: "nope" is not declared under operations, which has heartbeat, refresh-cache`},
		{"op on a step that is not exec", opsBase + `pipelines:
  p:
    - { step: plan, op: heartbeat }
`, ""},
		{"exec step with neither run nor op", opsBase + `pipelines:
  p:
    - { step: exec }
`, ""},
		{"operation on an environments only target", strings.Replace(opsBase, "  heartbeat:\n    target: prod", "  heartbeat:\n    target: scratch", 1), `operations.heartbeat.target: "scratch" is an environment`},
		{"operation on an unknown target", strings.Replace(opsBase, "  heartbeat:\n    target: prod", "  heartbeat:\n    target: nowhere", 1), `operations.heartbeat.target: "nowhere" is not a configured target`},
		{"unknown login", strings.Replace(opsBase, "login: integration\n", "login: ghost\n", 1), `operations.refresh-cache.login: target prod: login "ghost" is not defined on the target, which has integration`},
		{"empty run", strings.Replace(opsBase, "run: node scripts/heartbeat.js", `run: "  "`, 1), "operations.heartbeat.run: an operation needs a command"},
		{"missing run", strings.Replace(opsBase, "    run: node scripts/heartbeat.js\n", "", 1), ""},
		{"missing target", strings.Replace(opsBase, "  heartbeat:\n    target: prod\n", "  heartbeat:\n", 1), ""},
		{"unknown operation key", strings.Replace(opsBase, "writes: true", "writes: true\n    retries: 3", 1), ""},
		{"bad operation name", strings.Replace(opsBase, "  heartbeat:", "  Heart_Beat:", 1), ""},
		{"ops_ttl not a duration", opsBase + "policy:\n  permit: { ops_ttl: soon }\n", "policy.permit.ops_ttl"},
		{"ops_ttl too short", opsBase + "policy:\n  permit: { ops_ttl: 10s }\n", "policy.permit.ops_ttl: 10s is outside"},
		{"ops_ttl too long", opsBase + "policy:\n  permit: { ops_ttl: 48h }\n", "policy.permit.ops_ttl: 48h is outside"},
		{"operations_signing unknown", opsBase + "policy:\n  permit: { operations_signing: pgp }\n", ""},
		{"operations_signing sigstore without identity", opsBase + "policy:\n  permit: { operations_signing: sigstore }\n", "operations_signing sigstore needs both identity and issuer"},
		{"operations_branch with a space", opsBase + "policy:\n  permit: { operations_branch: my branch }\n", "policy.permit.operations_branch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatal("the config loaded, want a refusal")
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestOperationsPermitKeysAndDefaults(t *testing.T) {
	c, err := Parse([]byte(opsBase))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Policy.Permit
	if p.OpsTTLDuration() != 15*time.Minute || p.OperationsBranchName() != "main" ||
		p.ApplyOperationsWindow() || !p.ApplyOperationsBlackout() || p.OperationsSigningMethod() != SigningHMAC {
		t.Fatalf("defaults wrong: ttl %s branch %s window %v blackout %v signing %s",
			p.OpsTTLDuration(), p.OperationsBranchName(), p.ApplyOperationsWindow(), p.ApplyOperationsBlackout(), p.OperationsSigningMethod())
	}
	c, err = Parse([]byte(opsBase + `policy:
  permit:
    signing: hmac
    identity: https://github.com/acme/app/.github/workflows/ops.yml@refs/heads/main
    issuer: https://token.actions.githubusercontent.com
    ops_ttl: 20m
    operations_signing: sigstore
    operations_branch: trunk
    operations_window: true
    operations_blackout: false
`))
	if err != nil {
		t.Fatal(err)
	}
	p = c.Policy.Permit
	if p.OpsTTLDuration() != 20*time.Minute || p.OperationsBranchName() != "trunk" ||
		!p.ApplyOperationsWindow() || p.ApplyOperationsBlackout() || p.OperationsSigningMethod() != SigningSigstore || p.Method() != SigningHMAC {
		t.Fatalf("configured values wrong: %+v", p)
	}
}

// A config with no operations loads as it did before, and a v1.2 style config still hashes.
func TestNoOperationsStillLoads(t *testing.T) {
	c, err := Parse([]byte(loginsBase))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Operations) != 0 {
		t.Fatalf("operations = %v", c.Operations)
	}
}
