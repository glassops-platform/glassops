package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// The gaps between signing tries when policy.permit.sign_wait is set. The first gap is
// signFirstGap, each next one is twice the last, and no gap is longer than signMaxGap.
const (
	signFirstGap = 15 * time.Second
	signMaxGap   = 5 * time.Minute
	// signExpiryMargin is how close to the PERMIT's expiry a try may come. A PERMIT signed
	// later would leave too little time to use it.
	signExpiryMargin = 5 * time.Minute
)

// gateSleep waits d, or until ctx ends. Tests replace it.
var gateSleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// signFailure is one failed signing try, as gate.json records it in gate.sign_failures.
type signFailure struct {
	Try   int                `json:"try"`
	At    string             `json:"at"`
	Error string             `json:"error"`
	Probe *permit.RekorProbe `json:"probe,omitempty"`
}

// retryableSign reports whether a signing error may pass on a later try: cosign sign-blob
// failed or did not finish, for example because Fulcio, Rekor or the OIDC token request did
// not answer. A certificate for the wrong identity or a bundle GlassOps cannot read fails the
// same way every time, so neither is tried again.
func retryableSign(err error) bool {
	if errors.Is(err, permit.ErrIdentityMismatch) {
		return false
	}
	var ce *permit.CosignError
	return errors.As(err, &ce) && ce.Subcommand == "sign-blob"
}

// signPermit signs p. With wait 0, or a failure that cannot pass on a later try, it signs once
// and records cosign's output as recordSignOutput does. Otherwise it tries again after 15s,
// 30s, 1m and so on up to 5m apart, until a try passes, wait has gone by, or the next try
// would come within signExpiryMargin of the PERMIT's expiry. The PERMIT's times stay as gate
// computed them, so the wait never moves its expiry past a blackout start or its lifetime.
// Every failed try goes into gate.sign_failures with a read of the Rekor log.
func (app *App) signPermit(ctx context.Context, res *run.Result, p *permit.Permit, signer permit.Signer, wait time.Duration) error {
	err := gateSign(p, signer)
	if err == nil {
		return nil
	}
	if wait <= 0 || !retryableSign(err) {
		recordSignOutput(ctx, res, err)
		return err
	}
	start := app.Now()
	deadline := start.Add(wait)
	latest := p.ExpiresAt.Add(-signExpiryMargin)
	gap := signFirstGap
	var failures []signFailure
	for try := 1; ; try++ {
		f := signFailure{Try: try, At: app.Now().UTC().Format(time.RFC3339), Error: err.Error()}
		retryable := retryableSign(err)
		if retryable {
			probe := gateRekorProbe(ctx)
			f.Probe = &probe
		}
		failures = append(failures, f)
		res.Facts["gate.sign_tries"] = try
		res.Facts["gate.sign_failures"] = failures

		next := app.Now().Add(gap)
		var stop string
		switch {
		case !retryable:
			stop = "this failure would repeat on every try"
		case next.After(deadline):
			stop = fmt.Sprintf("policy.permit.sign_wait %s has gone by", wait)
		case next.After(latest):
			stop = fmt.Sprintf("the next try would come within %s of the PERMIT's expiry at %s", signExpiryMargin, p.ExpiresAt.UTC().Format(time.RFC3339))
		}
		if stop != "" {
			if out, ok := permit.CosignOutput(err); ok {
				res.Facts["gate.sign_output"] = out
			}
			if f.Probe != nil {
				res.Facts["gate.sign_probe"] = *f.Probe
			}
			return fmt.Errorf("%w. Gave up after %d tries over %s, because %s", err, try, app.Now().Sub(start).Round(time.Second), stop)
		}

		fmt.Fprintf(app.Stderr, "glassops: signing try %d failed: %s. Trying again in %s\n", try, oneLine(err.Error()), gap)
		if serr := gateSleep(ctx, gap); serr != nil {
			if out, ok := permit.CosignOutput(err); ok {
				res.Facts["gate.sign_output"] = out
			}
			return fmt.Errorf("%w. Stopped waiting to sign after %d tries: %v", err, try, serr)
		}
		gap = min(gap*2, signMaxGap)
		if err = gateSign(p, signer); err == nil {
			res.Facts["gate.sign_tries"] = try + 1
			res.Facts["gate.sign_lifetime_left"] = p.ExpiresAt.Sub(app.Now()).Round(time.Second).String()
			fmt.Fprintf(app.Stderr, "glassops: signing try %d passed. The PERMIT has %s left\n", try+1, res.Facts["gate.sign_lifetime_left"])
			return nil
		}
	}
}
