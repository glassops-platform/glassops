package salesforce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/providers"
)

// The reserve check reads the Dev Hub's limits with "sf org list limits", through the same
// sf runner and session as every other call, so it needs no token handling and no REST
// code of its own. It is one read of the limits resource, which Salesforce counts as one
// API request.

// limitRefused matches the words Salesforce uses when it refuses a call because the daily
// API cap is spent.
var limitRefused = regexp.MustCompile(`(?i)REQUEST_LIMIT_EXCEEDED|TotalRequests Limit exceeded`)

// limitRow is one entry of the "sf org list limits" result.
type limitRow struct {
	Name      string   `json:"name"`
	Max       *float64 `json:"max"`
	Remaining *float64 `json:"remaining"`
}

// limit is a figure with both its parts present.
type limit struct{ max, remaining int }

func pickLimit(rows []limitRow, name string) (limit, bool) {
	for _, r := range rows {
		if r.Name != name {
			continue
		}
		if r.Max == nil || r.Remaining == nil || *r.Max < 0 || *r.Remaining < 0 ||
			math.IsNaN(*r.Max) || math.IsNaN(*r.Remaining) {
			return limit{}, false
		}
		return limit{max: int(*r.Max), remaining: int(*r.Remaining)}, true
	}
	return limit{}, false
}

// readLimits runs "sf org list limits" for the session and decodes the rows. refused is true
// when Salesforce refused the read because the daily API cap is spent. what names the org in
// an error, such as "the Dev Hub".
func (p *Provider) readLimits(ctx context.Context, sess *session, what string) (rows []limitRow, refused bool, err error) {
	env, err := p.sf(ctx, sess, "", "org", "list", "limits", "--target-org", sess.alias)
	if err != nil {
		var se *SFError
		text := err.Error()
		if errors.As(err, &se) {
			text += " " + se.Name + " " + se.Message + " " + string(se.Data)
		}
		if limitRefused.MatchString(text) {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("salesforce: could not read %s limits: %s", what, scrub(err.Error(), nil))
	}
	if err := json.Unmarshal(env.Result, &rows); err != nil {
		return nil, false, fmt.Errorf("salesforce: could not read %s limits answer", what)
	}
	return rows, false, nil
}

// CheckAPIReserve reads the target's daily API limit once, as the session's user, and says
// whether fewer requests are left than the reserve. It reads DailyApiRequests only, because
// a production org has no scratch org limits. It reports the reserve reached when the target
// refuses the read because its daily cap is spent. A read that fails for any other reason, or
// that lacks DailyApiRequests, is an error and never a pass.
func (p *Provider) CheckAPIReserve(ctx context.Context, s providers.Session, req providers.ReserveRequest) (providers.ReserveResult, error) {
	sess, ok := asSession(s)
	if !ok {
		return providers.ReserveResult{}, errors.New("salesforce: the reserve check needs a session from this provider")
	}
	cr := config.Reserve{APIRequests: req.APIRequests}
	if msg := cr.Problem(); msg != "" {
		return providers.ReserveResult{}, fmt.Errorf("salesforce: the API reserve is not valid: %s", msg)
	}
	rows, refused, err := p.readLimits(ctx, sess, "the target's")
	if err != nil {
		return providers.ReserveResult{}, err
	}
	if refused {
		return providers.ReserveResult{
			Reached: true,
			Detail:  "the target refused the limits read because its daily API cap is spent",
			Facts:   map[string]any{"reserve.api_reserve_requested": req.APIRequests, "reserve.read_refused": true},
		}, nil
	}
	api, ok := pickLimit(rows, "DailyApiRequests")
	if !ok {
		return providers.ReserveResult{}, errors.New("salesforce: the limits answer lacks DailyApiRequests")
	}
	floor := cr.Count(api.max)
	res := providers.ReserveResult{
		Remaining: api.remaining, Max: api.max, Floor: floor,
		Facts: map[string]any{
			"reserve.api_remaining": api.remaining,
			"reserve.api_max":       api.max,
			"reserve.api_reserve":   floor,
		},
	}
	if api.remaining < floor {
		res.Reached = true
		res.Detail = fmt.Sprintf("API reserve reached: %d of %d daily requests left, reserve %d", api.remaining, api.max, floor)
		return res, nil
	}
	res.Detail = fmt.Sprintf("%d of %d daily requests left, reserve %d", api.remaining, api.max, floor)
	return res, nil
}

// CheckReserve reads the hub's limits once and says whether env create may go on. It
// reports the reserve reached when DailyApiRequests remaining is below the reserve, when
// DailyScratchOrgs or ActiveScratchOrgs has none left, or when the hub refuses the read
// because its daily cap is spent. A read that fails for any other reason, or that lacks one
// of the three figures, is an error and never a pass.
func (p *Provider) CheckReserve(ctx context.Context, hub providers.Session, req providers.ReserveRequest) (providers.ReserveResult, error) {
	sess, ok := asSession(hub)
	if !ok {
		return providers.ReserveResult{}, errors.New("salesforce: the reserve check needs a session from this provider")
	}
	cr := config.Reserve{APIRequests: req.APIRequests}
	if msg := cr.Problem(); msg != "" {
		return providers.ReserveResult{}, fmt.Errorf("salesforce: the API reserve is not valid: %s", msg)
	}
	v := req.APIRequests

	rows, refused, err := p.readLimits(ctx, sess, "the Dev Hub")
	if err != nil {
		return providers.ReserveResult{}, err
	}
	if refused {
		return providers.ReserveResult{
			Reached: true,
			Detail:  "the Dev Hub refused the limits read because its daily API cap is spent",
			Facts:   map[string]any{"env.reserve.api_reserve_requested": v, "env.reserve.read_refused": true},
		}, nil
	}
	api, ok1 := pickLimit(rows, "DailyApiRequests")
	daily, ok2 := pickLimit(rows, "DailyScratchOrgs")
	active, ok3 := pickLimit(rows, "ActiveScratchOrgs")
	if !ok1 || !ok2 || !ok3 {
		return providers.ReserveResult{}, errors.New("salesforce: the Dev Hub limits answer lacks DailyApiRequests, DailyScratchOrgs or ActiveScratchOrgs")
	}

	reserve := cr.Count(api.max)
	res := providers.ReserveResult{Facts: map[string]any{
		"env.reserve.api_remaining":            api.remaining,
		"env.reserve.api_max":                  api.max,
		"env.reserve.api_reserve":              reserve,
		"env.reserve.scratch_daily_remaining":  daily.remaining,
		"env.reserve.scratch_daily_max":        daily.max,
		"env.reserve.scratch_active_remaining": active.remaining,
		"env.reserve.scratch_active_max":       active.max,
	}}
	switch {
	case api.remaining < reserve:
		res.Reached = true
		res.Detail = fmt.Sprintf("API reserve reached: %d of %d daily requests left, reserve %d", api.remaining, api.max, reserve)
	case daily.remaining < 1 || active.remaining < 1:
		res.Reached = true
		res.Detail = fmt.Sprintf("scratch org limit reached: %d of %d daily and %d of %d active scratch orgs left", daily.remaining, daily.max, active.remaining, active.max)
	default:
		res.Detail = fmt.Sprintf("%d of %d daily requests left, reserve %d. Scratch orgs left: %d daily, %d active", api.remaining, api.max, reserve, daily.remaining, active.remaining)
	}
	return res, nil
}
