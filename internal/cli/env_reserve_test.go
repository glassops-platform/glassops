package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
)

// reserveProvider adds the optional reserve check to the shared fake provider.
type reserveProvider struct {
	*fakeProvider
	check func(providers.ReserveRequest) (providers.ReserveResult, error)
	calls []providers.ReserveRequest
}

func (r *reserveProvider) CheckReserve(_ context.Context, _ providers.Session, req providers.ReserveRequest) (providers.ReserveResult, error) {
	r.calls = append(r.calls, req)
	return r.check(req)
}

const reserveEnvConfig = envConfig + "    reserve:\n      api_requests: 0.4\n"

func reserveHarness(t *testing.T, cfg string) (*harness, *reserveProvider, *int) {
	t.Helper()
	h, fp := envHarness(t)
	h.write(t, "glassops.yaml", cfg)
	creates := new(int)
	fp.createEnv = func(providers.Session, providers.EnvRequest) (providers.Env, error) {
		*creates++
		return synthEnv(), nil
	}
	rp := &reserveProvider{fakeProvider: fp}
	h.app.Providers = providers.Registry{rp}
	return h, rp, creates
}

func TestEnvCreateWithoutReserveMakesNoLimitsCall(t *testing.T) {
	h, rp, creates := reserveHarness(t, envConfig)
	rp.check = func(providers.ReserveRequest) (providers.ReserveResult, error) {
		t.Fatal("limits were read without a reserve")
		return providers.ReserveResult{}, nil
	}
	if code := h.exec("env", "create"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(rp.calls) != 0 || *creates != 1 {
		t.Fatalf("limits calls %d, creates %d", len(rp.calls), *creates)
	}
	for _, c := range h.result(t, "env-create").Checks {
		if c.Name == "reserve" {
			t.Fatal("a reserve check appears without a reserve")
		}
	}
}

func TestEnvCreateReserveKeptCreates(t *testing.T) {
	h, rp, creates := reserveHarness(t, reserveEnvConfig)
	rp.check = func(providers.ReserveRequest) (providers.ReserveResult, error) {
		return providers.ReserveResult{Detail: "9000 of 15000 left", Facts: map[string]any{"env.reserve.api_remaining": 9000}}, nil
	}
	if code := h.exec("env", "create"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if len(rp.calls) != 1 || rp.calls[0].APIRequests != 0.4 || *creates != 1 {
		t.Fatalf("limits calls %v, creates %d", rp.calls, *creates)
	}
	r := h.result(t, "env-create")
	if r.Facts["env.reserve.api_remaining"] != float64(9000) {
		t.Fatalf("facts %v", r.Facts)
	}
}

func TestEnvCreateReserveReachedRefusesAndCreatesNothing(t *testing.T) {
	h, rp, creates := reserveHarness(t, reserveEnvConfig)
	rp.check = func(providers.ReserveRequest) (providers.ReserveResult, error) {
		return providers.ReserveResult{Reached: true, Detail: "API reserve reached: 10 of 15000 daily requests left, reserve 6000",
			Facts: map[string]any{"env.reserve.api_remaining": 10, "env.reserve.api_max": 15000, "env.reserve.api_reserve": 6000}}, nil
	}
	if code := h.exec("env", "create"); code != exitcode.Fail {
		t.Fatalf("exit %d, want %d, output:\n%s", code, exitcode.Fail, h.out)
	}
	if *creates != 0 {
		t.Fatal("an environment was created after a refusal")
	}
	r := h.result(t, "env-create")
	var found bool
	for _, c := range r.Checks {
		if c.Name == "reserve" {
			found = true
			if c.Status != run.StatusFail || !strings.Contains(c.Detail, "reserve reached") || !strings.Contains(c.Detail, "Nothing was created") {
				t.Fatalf("check %+v", c)
			}
		}
	}
	if !found || r.Facts["env.reserve.api_remaining"] != float64(10) || r.Facts["env.reserve.api_reserve"] != float64(6000) {
		t.Fatalf("result %+v", r)
	}
	if _, err := readEnvState(h.envFile()); err == nil {
		t.Fatal("env.json written after a refusal")
	}
	if !rp.allClosed() {
		t.Fatal("hub session left open")
	}
}

func TestEnvCreateReserveReadErrorIsErrorNotPass(t *testing.T) {
	h, rp, creates := reserveHarness(t, reserveEnvConfig)
	rp.check = func(providers.ReserveRequest) (providers.ReserveResult, error) {
		return providers.ReserveResult{}, errors.New("salesforce: could not read the Dev Hub limits: boom")
	}
	if code := h.exec("env", "create"); code != exitcode.Error {
		t.Fatalf("exit %d, want %d, output:\n%s", code, exitcode.Error, h.out)
	}
	if *creates != 0 {
		t.Fatal("an environment was created after a failed read")
	}
}

func TestEnvCreateReserveWithProviderThatCannotCheckIsError(t *testing.T) {
	h, fp := envHarness(t)
	h.write(t, "glassops.yaml", reserveEnvConfig)
	creates := 0
	fp.createEnv = func(providers.Session, providers.EnvRequest) (providers.Env, error) {
		creates++
		return synthEnv(), nil
	}
	if code := h.exec("env", "create"); code != exitcode.Error {
		t.Fatalf("exit %d, want %d, output:\n%s", code, exitcode.Error, h.out)
	}
	if creates != 0 {
		t.Fatal("an environment was created though the reserve cannot be checked")
	}
}
