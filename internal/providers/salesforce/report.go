package salesforce

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// reportRetry controls how a deploy report is read again when the connection drops. It waits
// longer than a login does, about 30 seconds over the 5 tries, because giving up here costs
// a whole validate or leaves the outcome of a real deploy unknown.
var reportRetry = retryPolicy{Attempts: 5, Backoff: 2 * time.Second, Sleep: sleepCtx}

// reportNow is the clock deployReport measures its wait with. Tests replace it.
var reportNow = time.Now

// deployReport runs deploy report for a deploy or a validate. With wait, in minutes, sf waits
// until it finishes. The report changes nothing in the org, so a read that dropped is safe to
// repeat. deploy start, quick and validate do change something and never go through here.
//
// Only a failure that can heal and that brought no answer is repeated. A report that holds a
// deploy body is the org's answer, whatever words it uses. With wait, the tries
// share one limit: a later one waits only for the whole minutes that are left, and there is no
// later one with less than a minute left.
func (p *Provider) deployReport(ctx context.Context, sess *session, dir, id, wait string) (envelope, error) {
	var limit time.Duration
	if wait != "" {
		m, err := strconv.Atoi(wait)
		if err != nil || m < 1 {
			return envelope{}, fmt.Errorf("salesforce: deploy report wait %q is not a number of minutes", wait)
		}
		limit = time.Duration(m) * time.Minute
	}
	start := reportNow()
	left := func() time.Duration { return limit - reportNow().Sub(start) }
	var env envelope
	var last error
	spent := false
	err := reportRetry.do(ctx, func(err error) bool {
		var sfErr *SFError
		if spent || (limit > 0 && left() < time.Minute) || !errors.As(err, &sfErr) {
			return false
		}
		if _, ok := parseDeployBody(env.Result); ok {
			return false
		}
		if _, ok := bodyFromFailure(err); ok {
			return false
		}
		return isTransient(sfErr.Name + " " + sfErr.Message)
	}, func() error {
		args := []string{"project", "deploy", "report", "--job-id", id}
		if limit > 0 {
			minutes := wait
			if last != nil {
				// Whole minutes that are left, rounded down, so the tries never pass the limit.
				m := int(left() / time.Minute)
				if m < 1 {
					spent = true
					return last
				}
				minutes = strconv.Itoa(m)
			}
			args = append(args, "--wait", minutes)
		}
		args = append(args, "--target-org", sess.alias)
		env, last = p.sf(ctx, sess, dir, args...)
		return last
	})
	return env, err
}
