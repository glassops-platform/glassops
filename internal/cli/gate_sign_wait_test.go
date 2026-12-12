package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// fakeClock is a clock that gateSleep moves forward, so a wait of an hour takes no time.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

// stubSleep replaces gateSleep with one that moves clock forward and records each gap.
func stubSleep(t *testing.T, clock *fakeClock) *[]time.Duration {
	t.Helper()
	gaps := &[]time.Duration{}
	old := gateSleep
	t.Cleanup(func() { gateSleep = old })
	gateSleep = func(ctx context.Context, d time.Duration) error {
		*gaps = append(*gaps, d)
		clock.now = clock.now.Add(d)
		return ctx.Err()
	}
	return gaps
}

// signFailsTimes makes gateSign fail with a cosign sign-blob error n times, then pass. n < 0
// fails every time. It returns the count of calls.
func signFailsTimes(t *testing.T, n int) *int {
	t.Helper()
	calls := new(int)
	old := gateSign
	t.Cleanup(func() { gateSign = old })
	gateSign = func(p *permit.Permit, _ permit.Signer) error {
		*calls++
		if n < 0 || *calls <= n {
			return fmt.Errorf("permit: sign: %w", &permit.CosignError{
				Subcommand: "sign-blob",
				Message:    fmt.Sprintf("cosign sign-blob failed: giving up after 4 attempt(s) (call %d)", *calls),
				Output:     fmt.Sprintf("503 synthetic outage %d", *calls),
			})
		}
		p.Signature.Value = "signed"
		return nil
	}
	return calls
}

func signWaitFixture(t *testing.T, lifetime time.Duration) (*App, *fakeClock, *run.Result, *permit.Permit, *bytes.Buffer) {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}
	out := &bytes.Buffer{}
	app := &App{Stdout: out, Stderr: out, Now: clock.Now}
	res := run.New("gate", app.Now)
	p := &permit.Permit{IssuedAt: clock.now, ExpiresAt: clock.now.Add(lifetime)}
	return app, clock, res, p, out
}

// With no sign_wait, a failed sign is tried once, as before B-032.
func TestSignPermitNoWaitTriesOnce(t *testing.T) {
	probes := stubRekorProbe(t)
	calls := signFailsTimes(t, 1)
	app, clock, res, p, _ := signWaitFixture(t, 2*time.Hour)
	gaps := stubSleep(t, clock)
	if err := app.signPermit(context.Background(), res, p, nil, 0); err == nil {
		t.Fatal("want an error")
	}
	if *calls != 1 || len(*gaps) != 0 || *probes != 1 {
		t.Fatalf("calls %d, gaps %v, probes %d", *calls, *gaps, *probes)
	}
	if res.Facts["gate.sign_tries"] != nil || res.Facts["gate.sign_failures"] != nil {
		t.Fatalf("facts %v", res.Facts)
	}
	if res.Facts["gate.sign_output"] != "503 synthetic outage 1" || res.Facts["gate.sign_probe"] == nil {
		t.Fatalf("B-031 facts missing: %v", res.Facts)
	}
}

// A sign that passes on the third try records the two failures, the gaps double from 15s, and
// the PERMIT keeps the times gate gave it.
func TestSignPermitRetriesUntilPass(t *testing.T) {
	probes := stubRekorProbe(t)
	calls := signFailsTimes(t, 2)
	app, clock, res, p, out := signWaitFixture(t, 2*time.Hour)
	issued, expires := p.IssuedAt, p.ExpiresAt
	gaps := stubSleep(t, clock)
	if err := app.signPermit(context.Background(), res, p, nil, 45*time.Minute); err != nil {
		t.Fatal(err)
	}
	if *calls != 3 || *probes != 2 {
		t.Fatalf("calls %d, probes %d", *calls, *probes)
	}
	if want := []time.Duration{15 * time.Second, 30 * time.Second}; fmt.Sprint(*gaps) != fmt.Sprint(want) {
		t.Fatalf("gaps %v, want %v", *gaps, want)
	}
	if !p.IssuedAt.Equal(issued) || !p.ExpiresAt.Equal(expires) || p.Signature.Value != "signed" {
		t.Fatalf("permit times moved or not signed: %+v", p)
	}
	if res.Facts["gate.sign_tries"] != 3 {
		t.Fatalf("gate.sign_tries = %v", res.Facts["gate.sign_tries"])
	}
	fails, _ := res.Facts["gate.sign_failures"].([]signFailure)
	if len(fails) != 2 || fails[0].Try != 1 || fails[1].Try != 2 || fails[0].Probe == nil || !strings.Contains(fails[1].Error, "call 2") {
		t.Fatalf("gate.sign_failures = %+v", fails)
	}
	if fails[1].At != "2026-12-14T10:00:15Z" {
		t.Fatalf("second failure at %s", fails[1].At)
	}
	if res.Facts["gate.sign_lifetime_left"] != "1h59m15s" {
		t.Fatalf("gate.sign_lifetime_left = %v", res.Facts["gate.sign_lifetime_left"])
	}
	// A passing retry leaves no failure output behind.
	if res.Facts["gate.sign_output"] != nil || res.Facts["gate.sign_probe"] != nil {
		t.Fatalf("facts %v", res.Facts)
	}
	if !strings.Contains(out.String(), "signing try 1 failed") || !strings.Contains(out.String(), "Trying again in 15s") || !strings.Contains(out.String(), "signing try 3 passed") {
		t.Fatalf("output:\n%s", out)
	}
}

// The gaps grow to 5m at most and the wait stops before the next try would pass sign_wait.
func TestSignPermitStopsAtSignWait(t *testing.T) {
	stubRekorProbe(t)
	calls := signFailsTimes(t, -1)
	app, clock, res, p, _ := signWaitFixture(t, 24*time.Hour)
	gaps := stubSleep(t, clock)
	err := app.signPermit(context.Background(), res, p, nil, 30*time.Minute)
	if err == nil {
		t.Fatal("want an error")
	}
	// 15s, 30s, 1m, 2m, 4m and four gaps of 5m end at 27m45s. One more 5m gap would end at
	// 32m45s, past 30m.
	want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	if fmt.Sprint(*gaps) != fmt.Sprint(want) {
		t.Fatalf("gaps %v, want %v", *gaps, want)
	}
	if *calls != len(want)+1 || res.Facts["gate.sign_tries"] != len(want)+1 {
		t.Fatalf("calls %d, tries %v", *calls, res.Facts["gate.sign_tries"])
	}
	for _, s := range []string{"Gave up after 10 tries over 27m45s", "policy.permit.sign_wait 30m0s has gone by", "giving up after 4 attempt(s)"} {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("error %q lacks %q", err, s)
		}
	}
	if res.Facts["gate.sign_output"] != "503 synthetic outage 10" || res.Facts["gate.sign_probe"] == nil {
		t.Fatalf("facts %v", res.Facts)
	}
	var ce *permit.CosignError
	if !errors.As(err, &ce) {
		t.Fatal("the cosign error is no longer in the chain")
	}
}

// The wait stops before a try would come within 5 minutes of the PERMIT's expiry, even with
// sign_wait left.
func TestSignPermitStopsBeforeExpiry(t *testing.T) {
	stubRekorProbe(t)
	signFailsTimes(t, -1)
	app, clock, res, p, _ := signWaitFixture(t, 15*time.Minute)
	gaps := stubSleep(t, clock)
	err := app.signPermit(context.Background(), res, p, nil, 2*time.Hour)
	if err == nil {
		t.Fatal("want an error")
	}
	// The last try may come at 10m. 15s 30s 1m 2m 4m end at 7m45s, and a 5m gap would end at 12m45s.
	if want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}; fmt.Sprint(*gaps) != fmt.Sprint(want) {
		t.Fatalf("gaps %v, want %v", *gaps, want)
	}
	if !strings.Contains(err.Error(), "within 5m0s of the PERMIT's expiry at 2026-12-14T10:15:00Z") {
		t.Fatalf("error %q", err)
	}
}

// An identity mismatch fails the same way every time, so it is not tried again and gets no probe.
func TestSignPermitIdentityMismatchNotRetried(t *testing.T) {
	probes := stubRekorProbe(t)
	calls := new(int)
	old := gateSign
	t.Cleanup(func() { gateSign = old })
	gateSign = func(*permit.Permit, permit.Signer) error {
		*calls++
		return fmt.Errorf("permit: sign: %w: %w", permit.ErrIdentityMismatch, &permit.CosignError{Subcommand: "verify-blob", Message: "cosign verify-blob failed: synthetic"})
	}
	app, clock, res, p, _ := signWaitFixture(t, 2*time.Hour)
	gaps := stubSleep(t, clock)
	if err := app.signPermit(context.Background(), res, p, nil, time.Hour); err == nil {
		t.Fatal("want an error")
	}
	if *calls != 1 || len(*gaps) != 0 || *probes != 0 || res.Facts["gate.sign_tries"] != nil {
		t.Fatalf("calls %d, gaps %v, probes %d, facts %v", *calls, *gaps, *probes, res.Facts)
	}
}

// A sign-blob that did not finish within cosign's timeout is tried again too.
func TestSignPermitRetriesTimeout(t *testing.T) {
	stubRekorProbe(t)
	calls := new(int)
	old := gateSign
	t.Cleanup(func() { gateSign = old })
	gateSign = func(p *permit.Permit, _ permit.Signer) error {
		if *calls++; *calls == 1 {
			return fmt.Errorf("permit: sign: %w", &permit.CosignError{Subcommand: "sign-blob", Message: "cosign sign-blob did not finish within 3m0s"})
		}
		return nil
	}
	app, clock, res, p, _ := signWaitFixture(t, 2*time.Hour)
	stubSleep(t, clock)
	if err := app.signPermit(context.Background(), res, p, nil, time.Hour); err != nil || *calls != 2 {
		t.Fatalf("err %v, calls %d", err, *calls)
	}
}

// A failure that stops being retryable mid wait ends it.
func TestSignPermitStopsOnLaterIdentityMismatch(t *testing.T) {
	stubRekorProbe(t)
	calls := new(int)
	old := gateSign
	t.Cleanup(func() { gateSign = old })
	gateSign = func(*permit.Permit, permit.Signer) error {
		if *calls++; *calls == 1 {
			return &permit.CosignError{Subcommand: "sign-blob", Message: "cosign sign-blob failed: synthetic"}
		}
		return fmt.Errorf("permit: sign: %w", permit.ErrIdentityMismatch)
	}
	app, clock, res, p, _ := signWaitFixture(t, 2*time.Hour)
	stubSleep(t, clock)
	err := app.signPermit(context.Background(), res, p, nil, time.Hour)
	if err == nil || !errors.Is(err, permit.ErrIdentityMismatch) || !strings.Contains(err.Error(), "would repeat on every try") || *calls != 2 {
		t.Fatalf("err %v, calls %d", err, *calls)
	}
	if fails, _ := res.Facts["gate.sign_failures"].([]signFailure); len(fails) != 2 || fails[1].Probe != nil {
		t.Fatalf("failures %+v", fails)
	}
}

// A cancelled run stops waiting.
func TestSignPermitStopsWhenCancelled(t *testing.T) {
	stubRekorProbe(t)
	calls := signFailsTimes(t, -1)
	app, clock, res, p, _ := signWaitFixture(t, 2*time.Hour)
	stubSleep(t, clock)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := app.signPermit(ctx, res, p, nil, time.Hour)
	if err == nil || !strings.Contains(err.Error(), "Stopped waiting to sign after 1 tries") || *calls != 1 {
		t.Fatalf("err %v, calls %d", err, *calls)
	}
}

// End to end: an operations gate with sign_wait signs on its second try and writes the PERMIT.
func TestGateOpsSignWaitPassesOnRetry(t *testing.T) {
	h, _ := opsHarness(t, "policy:\n  permit:\n    sign_wait: 10m\n")
	stubRekorProbe(t)
	clock := &fakeClock{now: h.app.Now()}
	h.app.Now = clock.Now
	stubSleep(t, clock)
	failed := false
	old := gateSign
	gateSign = func(p *permit.Permit, s permit.Signer) error {
		if !failed {
			failed = true
			return fmt.Errorf("permit: sign: %w", &permit.CosignError{Subcommand: "sign-blob", Message: "cosign sign-blob failed: synthetic"})
		}
		return old(p, s)
	}
	t.Cleanup(func() { gateSign = old })
	if code := h.ops("heartbeat"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	readPermit(t, h)
	facts, _ := gateResult(t, h)
	if facts["gate.sign_tries"] != float64(2) {
		t.Fatalf("gate.sign_tries = %v", facts["gate.sign_tries"])
	}
	if fails, _ := facts["gate.sign_failures"].([]any); len(fails) != 1 {
		t.Fatalf("gate.sign_failures = %v", facts["gate.sign_failures"])
	}
}

// End to end: a deploy gate with sign_wait that never signs writes no PERMIT and records every try.
func TestGateSignWaitGivesUp(t *testing.T) {
	installGateFakes(t)
	h, _ := gateHarness(t, strings.Replace(gateConfig, "  permit_ttl: 90m\n", "  permit_ttl: 90m\n  permit:\n    sign_wait: 1m\n", 1))
	stubRekorProbe(t)
	clock := &fakeClock{now: h.app.Now()}
	h.app.Now = clock.Now
	stubSleep(t, clock)
	signFailsTimes(t, -1)
	if code := h.gate("--target", "prod"); code != exitcode.Error {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	facts, checks := gateResult(t, h)
	// 15s and 30s fit in 1m, a 1m gap would not.
	if facts["gate.sign_tries"] != float64(3) {
		t.Fatalf("gate.sign_tries = %v, output:\n%s", facts["gate.sign_tries"], h.out)
	}
	for _, c := range checks {
		if c["name"] == "permit" && !strings.Contains(fmt.Sprint(c["detail"]), "Gave up after 3 tries") {
			t.Fatalf("permit detail = %v", c["detail"])
		}
	}
}

// The config refuses a sign_wait that is not a duration or is longer than 2h.
func TestSignWaitConfigBounds(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want string
	}{
		{"45m", ""},
		{"0", ""},
		{"2h", ""},
		{"2h1m", "outside 0 to 2h0m0s"},
		{"-1m", "outside 0 to 2h0m0s"},
		{"soon", "is not a duration"},
	} {
		cfg := &config.Config{Version: 1}
		cfg.Policy.Permit.SignWait = tc.v
		got := strings.Join(config.Check(cfg), "\n")
		if (tc.want == "") != !strings.Contains(got, "sign_wait") || (tc.want != "" && !strings.Contains(got, tc.want)) {
			t.Fatalf("%s: %s", tc.v, got)
		}
	}
}
