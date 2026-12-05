package config

import (
	"strings"
	"testing"
	"time"
)

const readsBase = `version: 1
provider: salesforce
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_URL }
    reserve: { api_requests: 0.4 }
    logins:
      site-build:
        method: sfdx-url
        url: $SF_SITE_URL
        read_only:
          inspector: inspector
          apex: [SiteExportResource]
          allow_write: [Audit_Log__c]
      inspector: { method: sfdx-url, url: $SF_INSPECT_URL }
operations:
  site-export:
    target: prod
    login: site-build
    read: true
    run: [node, read.mjs, "{reads}"]
    params:
      reads: { data: true, max_bytes: 1024, format: json }
`

func TestReadsConfigLoads(t *testing.T) {
	c, err := Parse([]byte(readsBase))
	if err != nil {
		t.Fatal(err)
	}
	if !c.HasReadOperations() {
		t.Fatal("no read operation found")
	}
	prod := c.Targets["prod"]
	if ro, ok := prod.LoginReadOnly("site-build"); !ok || ro.Inspector != "inspector" {
		t.Fatalf("read_only %+v %v", ro, ok)
	}
	if _, ok := prod.LoginReadOnly("inspector"); ok {
		t.Fatal("the inspector is read only")
	}
	if r := prod.ReserveFor("site-build"); r == nil || r.APIRequests != 0.4 {
		t.Fatalf("reserve %+v", r)
	}
	if got := c.Policy.Reads.TTLDuration(); got != 10*time.Minute {
		t.Fatalf("default ttl %s", got)
	}
	if got := c.Policy.Reads.Label(); got != "glassops:read" {
		t.Fatalf("default label %q", got)
	}
}

func TestReadsConfigRefusals(t *testing.T) {
	cases := []struct{ name, from, to, want string }{
		{"no inspector", "          inspector: inspector\n", "", "invalid config"},
		{"itself as inspector", "inspector: inspector\n", "inspector: site-build\n", "cannot inspect itself"},
		{"an unknown inspector", "inspector: inspector\n", "inspector: ghost\n", "not a login on target"},
		{"a read-only inspector", "      inspector: { method: sfdx-url, url: $SF_INSPECT_URL }", "      inspector: { method: sfdx-url, url: $SF_INSPECT_URL, read_only: { inspector: site-build } }", "itself read_only"},
		{"an operation as the inspector", "    login: site-build\n", "    login: inspector\n", "no read_only block"},
		{"no login", "    login: site-build\n", "", "needs a login"},
		{"a shell string", "    run: [node, read.mjs, \"{reads}\"]\n", "    run: node read.mjs\n", "invalid config"},
		{"writes", "    read: true\n", "    read: true\n    writes: true\n", "cannot write"},
		{"a bad class name", "[SiteExportResource]", "[\"bad name\"]", "invalid config"},
		{"a bad reserve", "reserve: { api_requests: 0.4 }", "reserve: { api_requests: 1.5 }", "reserve"},
		{"data without a limit", ", max_bytes: 1024", "", "max_bytes"},
		{"read_only on the default login", "    auth: { method: sfdx-url, url: $SF_PROD_URL }\n", "    auth: { method: sfdx-url, url: $SF_PROD_URL, read_only: { inspector: inspector } }\n", "default login"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(readsBase, tc.from, tc.to, 1)
			if src == readsBase {
				t.Fatal("the edit changed nothing")
			}
			_, err := Parse([]byte(src))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestReadsInspectorCannotRunAStepOrOperation(t *testing.T) {
	src := readsBase + `  heartbeat:
    target: prod
    login: inspector
    run: node heartbeat.js
    schedule_ok: true
`
	if _, err := Parse([]byte(src)); err == nil || !strings.Contains(err.Error(), "inspector login") {
		t.Fatalf("operation: %v", err)
	}
	src = readsBase + `pipelines:
  p:
    - step: exec
      target: prod
      login: inspector
      run: node x.js
`
	if _, err := Parse([]byte(src)); err == nil || !strings.Contains(err.Error(), "inspector login") {
		t.Fatalf("step: %v", err)
	}
}

func TestReadsPolicy(t *testing.T) {
	sig := "policy:\n  permit:\n    signing: sigstore\n    identity: https://example.org/wf@refs/heads/main\n    issuer: https://token.actions.githubusercontent.com\n"
	cases := []struct{ name, tail, want string }{
		{"ttl too long", sig + "  reads:\n    ttl: 48h\n", "policy.reads.ttl"},
		{"ttl too short", sig + "  reads:\n    ttl: 10s\n", "policy.reads.ttl"},
		{"ttl not a duration", sig + "  reads:\n    ttl: soon\n", "not a duration"},
		{"identity without sigstore", "policy:\n  reads:\n    identity: x\n", "apply only to sigstore"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(readsBase + tc.tail)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
	c, err := Parse([]byte(readsBase + sig + "  reads:\n    ttl: 30m\n    fork_label: ok\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Policy.Reads.TTLDuration() != 30*time.Minute || c.Policy.Reads.Label() != "ok" {
		t.Fatalf("%+v", c.Policy.Reads)
	}
}

func TestDataParamRules(t *testing.T) {
	for name, from := range map[string]string{
		"file and data": "reads: { data: true, max_bytes: 1024, format: json }",
	} {
		src := strings.Replace(readsBase, from, "reads: { data: true, file: true, max_bytes: 1024, format: json }", 1)
		if _, err := Parse([]byte(src)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	src := strings.Replace(readsBase, "format: json", "format: yaml", 1)
	if _, err := Parse([]byte(src)); err == nil {
		t.Fatal("an unknown format was accepted")
	}
}
