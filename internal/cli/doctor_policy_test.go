package cli

import (
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

const doctorSecretValue = "SYNTHETIC-SECRET-VALUE-DO-NOT-PRINT"

const doctorPolicyConfig = `version: 1
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_AUTH_URL }
    logins:
      reader: { method: jwt, username: reader@example.com, client_id: $READER_CLIENT, key: $READER_KEY }
  scratch:
    id: 00D000000000003AAA
    tier: ephemeral
    auth: { method: sfdx-url, url: $SF_SCRATCH_AUTH_URL }
`

// doctorEvent runs doctor in a CI of the given event with the given variables set.
func doctorEvent(t *testing.T, cfg, event string, env map[string]string) (*harness, int) {
	t.Helper()
	h := newHarness(t)
	h.write(t, "glassops.yaml", cfg)
	h.env["GITHUB_ACTIONS"] = "true"
	h.env["GITHUB_EVENT_NAME"] = event
	h.env["GITHUB_REPOSITORY"] = gateRepo
	h.env["GITHUB_SHA"] = gateSHA
	for k, v := range env {
		h.env[k] = v
	}
	useProviders(h)
	return h, Execute(h.app, []string{"doctor", "--dir", h.dir, "--ci", "github"})
}

func noSecretPrinted(t *testing.T, h *harness) {
	t.Helper()
	if strings.Contains(h.out.String(), doctorSecretValue) {
		t.Fatalf("doctor printed a secret value:\n%s", h.out)
	}
}

func TestDoctorPermitKeyFailsInAPullRequest(t *testing.T) {
	for _, event := range []string{"pull_request", "pull_request_target"} {
		t.Run(event, func(t *testing.T) {
			h, code := doctorEvent(t, doctorPolicyConfig, event, map[string]string{permit.KeyEnv: doctorSecretValue})
			if code != exitcode.Fail {
				t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
			}
			r := h.result(t, "doctor")
			if checkStatus(r, "permit.key") != run.StatusFail || !strings.Contains(checkDetail(r, "permit.key"), permit.KeyEnv) {
				t.Fatalf("permit.key: %+v", r.Checks)
			}
			noSecretPrinted(t, h)
		})
	}
}

func TestDoctorPermitKeyNotCheckedOnAPushOrWhenUnset(t *testing.T) {
	h, _ := doctorEvent(t, doctorPolicyConfig, "push", map[string]string{permit.KeyEnv: doctorSecretValue})
	if got := checkStatus(h.result(t, "doctor"), "permit.key"); got != "" {
		t.Fatalf("permit.key = %q on a push", got)
	}
	noSecretPrinted(t, h)
	h, _ = doctorEvent(t, doctorPolicyConfig, "pull_request", nil)
	if got := checkStatus(h.result(t, "doctor"), "permit.key"); got != "" {
		t.Fatalf("permit.key = %q with no key set", got)
	}
	h, _ = doctorEvent(t, doctorPolicyConfig, "pull_request", map[string]string{permit.KeyEnv: ""})
	if got := checkStatus(h.result(t, "doctor"), "permit.key"); got != "" {
		t.Fatalf("permit.key = %q with an empty key", got)
	}
}

func TestDoctorCredentialsFailForGovernedTargets(t *testing.T) {
	h, code := doctorEvent(t, doctorPolicyConfig, "pull_request_target", map[string]string{
		"SF_PROD_AUTH_URL": doctorSecretValue, "READER_KEY": doctorSecretValue, "SF_SCRATCH_AUTH_URL": doctorSecretValue,
		// Not secrets, so never reported.
		"READER_CLIENT": "client-id-value",
	})
	if code != exitcode.Fail {
		t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
	}
	r := h.result(t, "doctor")
	if checkStatus(r, "credentials.prod") != run.StatusFail {
		t.Fatalf("credentials.prod: %+v", r.Checks)
	}
	d := checkDetail(r, "credentials.prod")
	if !strings.Contains(d, "SF_PROD_AUTH_URL") || !strings.Contains(d, "READER_KEY") || strings.Contains(d, "READER_CLIENT") {
		t.Fatalf("detail names the wrong variables: %s", d)
	}
	if got := checkStatus(r, "credentials.scratch"); got != "" {
		t.Fatalf("an ephemeral target was checked: %q", got)
	}
	noSecretPrinted(t, h)
	if strings.Contains(h.out.String(), "client-id-value") {
		t.Fatalf("doctor printed a variable value:\n%s", h.out)
	}
}

func TestDoctorCredentialsWarnInAPullRequestRun(t *testing.T) {
	// Only the credentials check is asserted. The env check fails here for the unset variables.
	h, _ := doctorEvent(t, doctorPolicyConfig, "pull_request", map[string]string{"SF_PROD_AUTH_URL": doctorSecretValue})
	r := h.result(t, "doctor")
	if checkStatus(r, "credentials.prod") != run.StatusPass || !strings.HasPrefix(checkDetail(r, "credentials.prod"), "warning: ") ||
		!strings.Contains(checkDetail(r, "credentials.prod"), "SF_PROD_AUTH_URL") {
		t.Fatalf("credentials.prod: %+v", r.Checks)
	}
	noSecretPrinted(t, h)
}

func TestDoctorCredentialsQuietOnPushAndWhenUnset(t *testing.T) {
	h, _ := doctorEvent(t, doctorPolicyConfig, "push", map[string]string{"SF_PROD_AUTH_URL": doctorSecretValue})
	if got := checkStatus(h.result(t, "doctor"), "credentials.prod"); got != "" {
		t.Fatalf("credentials.prod = %q on a push", got)
	}
	h, _ = doctorEvent(t, doctorPolicyConfig, "pull_request", map[string]string{"SF_PROD_AUTH_URL": ""})
	if got := checkStatus(h.result(t, "doctor"), "credentials.prod"); got != "" {
		t.Fatalf("credentials.prod = %q with an empty variable", got)
	}
}

const doctorSigstoreConfig = doctorPolicyConfig + `policy:
  permit:
    signing: sigstore
    identity: https://github.com/glassops-platform/glassops/.github/workflows/deploy.yml@refs/heads/main
    issuer: https://token.actions.githubusercontent.com
`

func TestDoctorPermitOIDCFailsInPullRequestTarget(t *testing.T) {
	oidc := map[string]string{permit.OIDCRequestURLEnv: "https://example.test/" + doctorSecretValue, permit.OIDCRequestTokenEnv: doctorSecretValue}
	t.Run("pull_request_target with both variables fails", func(t *testing.T) {
		h, code := doctorEvent(t, doctorSigstoreConfig, "pull_request_target", oidc)
		if code != exitcode.Fail {
			t.Fatalf("exit %d, want 1. output:\n%s", code, h.out)
		}
		if got := checkStatus(h.result(t, "doctor"), "permit.oidc"); got != run.StatusFail {
			t.Fatalf("permit.oidc = %q", got)
		}
		noSecretPrinted(t, h)
	})
	t.Run("plain pull_request does not", func(t *testing.T) {
		h, _ := doctorEvent(t, doctorSigstoreConfig, "pull_request", oidc)
		if got := checkStatus(h.result(t, "doctor"), "permit.oidc"); got != "" {
			t.Fatalf("permit.oidc = %q on pull_request", got)
		}
	})
	t.Run("one variable is not enough", func(t *testing.T) {
		h, _ := doctorEvent(t, doctorSigstoreConfig, "pull_request_target", map[string]string{permit.OIDCRequestURLEnv: "https://example.test"})
		if got := checkStatus(h.result(t, "doctor"), "permit.oidc"); got != "" {
			t.Fatalf("permit.oidc = %q", got)
		}
	})
	t.Run("hmac signing does not", func(t *testing.T) {
		h, _ := doctorEvent(t, doctorPolicyConfig, "pull_request_target", oidc)
		if got := checkStatus(h.result(t, "doctor"), "permit.oidc"); got != "" {
			t.Fatalf("permit.oidc = %q with hmac", got)
		}
	})
}

const doctorPathsConfig = doctorPolicyConfig + `policy:
  protected_paths:
    - scripts
    - scripts/missing
    - "force-app/**/*.xml"
    - "docs/**/*.never"
`

func TestDoctorPolicyPathsWarnsForEntriesThatMatchNothing(t *testing.T) {
	h := newHarness(t)
	h.write(t, "glassops.yaml", doctorPathsConfig)
	h.tools["git ls-files -z"] = "glassops.yaml\x00scripts/run.sh\x00force-app/main/A.xml\x00"
	useProviders(h)
	// The config's variables are unset, so doctor fails on env. The warning itself is a pass.
	Execute(h.app, []string{"doctor", "--dir", h.dir, "--ci", "local"})
	r := h.result(t, "doctor")
	d := checkDetail(r, "policy.paths")
	if checkStatus(r, "policy.paths") != run.StatusPass || !strings.HasPrefix(d, "warning: ") {
		t.Fatalf("policy.paths: %+v", r.Checks)
	}
	for _, want := range []string{`"scripts/missing"`, `"docs/**/*.never"`} {
		if !strings.Contains(d, want) {
			t.Errorf("detail lacks %s: %s", want, d)
		}
	}
	for _, not := range []string{`"scripts" `, `"force-app/**/*.xml"`} {
		if strings.Contains(d, not) {
			t.Errorf("detail names an entry that matches: %s", d)
		}
	}
}

func TestDoctorPolicyPathsWarnsForRegoFiles(t *testing.T) {
	h := newHarness(t)
	h.write(t, "glassops.yaml", doctorPolicyConfig+"policy:\n  rego:\n    files: [policy/missing.rego, ../up.rego, /etc/abs.rego]\n")
	useProviders(h)
	Execute(h.app, []string{"doctor", "--dir", h.dir, "--ci", "local"})
	d := checkDetail(h.result(t, "doctor"), "policy.paths")
	for _, want := range []string{"policy/missing.rego", "../up.rego", "/etc/abs.rego"} {
		if !strings.Contains(d, want) {
			t.Errorf("detail lacks %s: %s", want, d)
		}
	}
}

func TestDoctorPolicyPathsSilentWhenAllMatch(t *testing.T) {
	h := newHarness(t)
	h.write(t, "glassops.yaml", doctorPolicyConfig+"policy:\n  protected_paths: [scripts]\n")
	h.tools["git ls-files -z"] = "scripts/run.sh\x00"
	useProviders(h)
	Execute(h.app, []string{"doctor", "--dir", h.dir, "--ci", "local"})
	if got := checkStatus(h.result(t, "doctor"), "policy.paths"); got != "" {
		t.Fatalf("policy.paths = %q", got)
	}
}

func TestDoctorPolicyHistoryWarnsOnAShallowPush(t *testing.T) {
	cfg := doctorPolicyConfig + "policy:\n  protected_paths: [scripts]\n"
	shallow := func(h *harness) { h.tools["git rev-parse --is-shallow-repository"] = "true\n" }

	run1 := func(event, cfg string, shallowClone bool) run.Result {
		h := newHarness(t)
		h.write(t, "glassops.yaml", cfg)
		h.env["GITHUB_ACTIONS"], h.env["GITHUB_EVENT_NAME"] = "true", event
		h.tools["git ls-files -z"] = "scripts/run.sh\x00"
		if shallowClone {
			shallow(h)
		}
		useProviders(h)
		Execute(h.app, []string{"doctor", "--dir", h.dir, "--ci", "github"})
		return h.result(t, "doctor")
	}
	r := run1("push", cfg, true)
	if checkStatus(r, "policy.history") != run.StatusPass || !strings.HasPrefix(checkDetail(r, "policy.history"), "warning: ") {
		t.Fatalf("policy.history: %+v", r.Checks)
	}
	for name, got := range map[string]run.Result{
		"pull request":      run1("pull_request", cfg, true),
		"full clone":        run1("push", cfg, false),
		"no protected path": run1("push", doctorPolicyConfig, true),
	} {
		if s := checkStatus(got, "policy.history"); s != "" {
			t.Errorf("%s: policy.history = %q", name, s)
		}
	}
}

// useProviders gives doctor the fake provider the other doctor tests use, with no tools of its own.
func useProviders(h *harness) {
	h.app.Providers = providers.Registry{&fakeProvider{detect: true}}
}

func TestDoctorPolicyHistoryWarnsForPriorPolicyToo(t *testing.T) {
	for _, on := range []bool{true, false} {
		h := newHarness(t)
		cfg := doctorPolicyConfig
		if on {
			cfg += "policy:\n  prior_policy: true\n"
		}
		h.write(t, "glassops.yaml", cfg)
		h.env["GITHUB_ACTIONS"], h.env["GITHUB_EVENT_NAME"] = "true", "push"
		h.tools["git rev-parse --is-shallow-repository"] = "true\n"
		useProviders(h)
		Execute(h.app, []string{"doctor", "--dir", h.dir, "--ci", "github"})
		r := h.result(t, "doctor")
		got := checkStatus(r, "policy.history")
		if on && (got != run.StatusPass || !strings.Contains(checkDetail(r, "policy.history"), "prior_policy")) {
			t.Errorf("prior_policy set: policy.history = %q, %+v", got, r.Checks)
		}
		if !on && got != "" {
			t.Errorf("prior_policy unset: policy.history = %q", got)
		}
	}
}
