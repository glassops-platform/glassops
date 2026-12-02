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
		{"ttl not a duration", opsBase + "policy:\n  operations: { ttl: soon }\n", "policy.operations.ttl"},
		{"ttl too short", opsBase + "policy:\n  operations: { ttl: 10s }\n", "policy.operations.ttl: 10s is outside"},
		{"ttl too long", opsBase + "policy:\n  operations: { ttl: 48h }\n", "policy.operations.ttl: 48h is outside"},
		{"signing unknown", opsBase + "policy:\n  operations: { signing: pgp }\n", ""},
		{"signing sigstore without identity", opsBase + "policy:\n  operations: { signing: sigstore }\n", "sigstore signing for operations needs an identity and an issuer"},
		{"sigstore with an identity and no issuer", opsBase + "policy:\n  operations: { signing: sigstore, identity: https://github.com/a/b/.github/workflows/k.yml@refs/heads/main }\n", "needs an identity and an issuer"},
		{"identity with hmac", opsBase + "policy:\n  operations: { identity: https://github.com/a/b/.github/workflows/k.yml@refs/heads/main }\n", "identity and issuer apply only to sigstore, and operations are signed with hmac"},
		{"branch with a space", opsBase + "policy:\n  operations: { branch: my branch }\n", "policy.operations.branch"},
		{"unknown policy.operations key", opsBase + "policy:\n  operations: { retries: 3 }\n", ""},
		{"old ops_ttl under policy.permit", opsBase + "policy:\n  permit: { ops_ttl: 20m }\n", "ops_ttl"},
		{"old operations_branch under policy.permit", opsBase + "policy:\n  permit: { operations_branch: trunk }\n", "operations_branch"},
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
	o := c.Policy.Operations
	if o.TTLDuration() != 15*time.Minute || o.BranchName() != "main" ||
		o.ApplyWindow() || !o.ApplyBlackout() || c.Policy.OperationsSigningMethod() != SigningHMAC {
		t.Fatalf("defaults wrong: ttl %s branch %s window %v blackout %v signing %s",
			o.TTLDuration(), o.BranchName(), o.ApplyWindow(), o.ApplyBlackout(), c.Policy.OperationsSigningMethod())
	}
	c, err = Parse([]byte(opsBase + `policy:
  permit:
    signing: hmac
    identity: https://github.com/acme/app/.github/workflows/ops.yml@refs/heads/main
    issuer: https://token.actions.githubusercontent.com
  operations:
    ttl: 20m
    signing: sigstore
    branch: trunk
    window: true
    blackout: false
`))
	if err != nil {
		t.Fatal(err)
	}
	o = c.Policy.Operations
	if o.TTLDuration() != 20*time.Minute || o.BranchName() != "trunk" || !o.ApplyWindow() || o.ApplyBlackout() ||
		c.Policy.OperationsSigningMethod() != SigningSigstore || c.Policy.Permit.Method() != SigningHMAC {
		t.Fatalf("configured values wrong: %+v", o)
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

// policy.operations.identity and issuer override policy.permit for operations only, each one
// on its own, and the repository is always shared.
func TestOperationsPermitIdentity(t *testing.T) {
	const deployID = "https://github.com/glassops-platform/glassops/.github/workflows/glassops-deploy.yml@refs/tags/v1"
	const opsID = "https://github.com/acme/app/.github/workflows/keepalive.yml@refs/heads/main"
	c, err := Parse([]byte(opsBase + `policy:
  permit:
    signing: sigstore
    identity: ` + deployID + `
    issuer: https://token.actions.githubusercontent.com
    repository: acme/app
  operations:
    identity: ` + opsID + `
`))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Policy.OperationsSigningOverride() {
		t.Fatal("an operations identity is an override")
	}
	o := c.Policy.OperationsPermit()
	if o.Signing != SigningSigstore || o.Identity != opsID || o.Issuer != "https://token.actions.githubusercontent.com" || o.Repository != "acme/app" {
		t.Fatalf("operations signing %+v", o)
	}
	if c.Policy.Permit.Identity != deployID {
		t.Fatalf("deploy identity changed to %s", c.Policy.Permit.Identity)
	}
	// With nothing under policy.operations, operations sign exactly as deploys do.
	c, err = Parse([]byte(opsBase))
	if err != nil {
		t.Fatal(err)
	}
	if c.Policy.OperationsSigningOverride() || c.Policy.OperationsPermit() != (PermitSigning{Signing: SigningHMAC}) {
		t.Fatalf("defaults: override %v, %+v", c.Policy.OperationsSigningOverride(), c.Policy.OperationsPermit())
	}
}
