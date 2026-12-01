package salesforce

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/providers"
)

const limitsCmd = "sf org list limits --target-org"

func limitsJSON(api, apiMax, daily, dailyMax, active, activeMax int) string {
	return fmt.Sprintf(`{"status":0,"result":[
{"name":"DailyApiRequests","max":%d,"remaining":%d},
{"name":"DailyBulkApiBatches","max":10000,"remaining":10000},
{"name":"DailyScratchOrgs","max":%d,"remaining":%d},
{"name":"ActiveScratchOrgs","max":%d,"remaining":%d}]}`, apiMax, api, dailyMax, daily, activeMax, active)
}

func reserveSetup(t *testing.T, reply fakeReply) (*Provider, *fakeExec, providers.Session) {
	t.Helper()
	f := newFakeExec(map[string]fakeReply{limitsCmd: reply})
	p := newTestProvider(t, f, nil)
	return p, f, newTestSession(t, providers.Target{Name: "devhub"})
}

func TestCheckReserveCases(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		reserve float64
		reached bool
		want    string
	}{
		{"share kept", limitsJSON(9000, 15000, 5, 6, 3, 3), 0.4, false, "9000 of 15000"},
		{"share exactly at reserve", limitsJSON(6000, 15000, 5, 6, 3, 3), 0.4, false, "reserve 6000"},
		{"share below reserve", limitsJSON(5999, 15000, 5, 6, 3, 3), 0.4, true, "API reserve reached: 5999 of 15000"},
		{"share rounds up", limitsJSON(6000, 15001, 5, 6, 3, 3), 0.4, true, "reserve 6001"},
		{"count kept", limitsJSON(2500, 15000, 5, 6, 3, 3), 2500, false, "reserve 2500"},
		{"count below", limitsJSON(2499, 15000, 5, 6, 3, 3), 2500, true, "reserve 2500"},
		{"no daily scratch org", limitsJSON(9000, 15000, 0, 6, 3, 3), 0.4, true, "scratch org limit reached: 0 of 6 daily"},
		{"no active scratch org", limitsJSON(9000, 15000, 5, 6, 0, 3), 0.4, true, "0 of 3 active"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, f, sess := reserveSetup(t, fakeReply{Stdout: []byte(tc.body)})
			r, err := p.CheckReserve(context.Background(), sess, providers.ReserveRequest{APIRequests: tc.reserve})
			if err != nil {
				t.Fatal(err)
			}
			if r.Reached != tc.reached || !strings.Contains(r.Detail, tc.want) {
				t.Fatalf("reached %v detail %q", r.Reached, r.Detail)
			}
			if got := len(f.commands()); got != 1 {
				t.Fatalf("%d sf calls, want exactly 1: %v", got, f.commands())
			}
			for _, k := range []string{"env.reserve.api_remaining", "env.reserve.api_max", "env.reserve.api_reserve",
				"env.reserve.scratch_daily_remaining", "env.reserve.scratch_active_remaining"} {
				if _, ok := r.Facts[k]; !ok {
					t.Errorf("fact %s missing: %v", k, r.Facts)
				}
			}
		})
	}
}

func TestCheckReserveParsesFigures(t *testing.T) {
	p, _, sess := reserveSetup(t, fakeReply{Stdout: []byte(limitsJSON(9000, 15000, 5, 6, 3, 4))})
	r, err := p.CheckReserve(context.Background(), sess, providers.ReserveRequest{APIRequests: 0.4})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"env.reserve.api_remaining": 9000, "env.reserve.api_max": 15000, "env.reserve.api_reserve": 6000,
		"env.reserve.scratch_daily_remaining": 5, "env.reserve.scratch_daily_max": 6,
		"env.reserve.scratch_active_remaining": 3, "env.reserve.scratch_active_max": 4,
	}
	for k, v := range want {
		if r.Facts[k] != v {
			t.Errorf("%s = %v, want %d", k, r.Facts[k], v)
		}
	}
}

func TestCheckReserveRequestLimitExceededIsReached(t *testing.T) {
	bodies := []string{
		`{"status":1,"name":"REQUEST_LIMIT_EXCEEDED","message":"TotalRequests Limit exceeded."}`,
		`{"status":1,"name":"GenericError","message":"Request failed: REQUEST_LIMIT_EXCEEDED"}`,
	}
	for _, b := range bodies {
		p, _, sess := reserveSetup(t, fakeReply{Stdout: []byte(b), ExitCode: 1})
		r, err := p.CheckReserve(context.Background(), sess, providers.ReserveRequest{APIRequests: 0.4})
		if err != nil || !r.Reached || !strings.Contains(r.Detail, "daily API cap is spent") {
			t.Fatalf("reached %v, err %v, detail %q for %s", r.Reached, err, r.Detail, b)
		}
	}
}

func TestCheckReserveOtherFailuresAreErrors(t *testing.T) {
	cases := map[string]fakeReply{
		"other sf error":      {Stdout: []byte(`{"status":1,"name":"NoOrgFound","message":"no org"}`), ExitCode: 1},
		"not json":            {Stdout: []byte("sf exploded"), ExitCode: 1},
		"result not an array": {Stdout: []byte(`{"status":0,"result":{"a":1}}`)},
		"no api figure":       {Stdout: []byte(`{"status":0,"result":[{"name":"DailyScratchOrgs","max":6,"remaining":5},{"name":"ActiveScratchOrgs","max":3,"remaining":3}]}`)},
		"no scratch figure":   {Stdout: []byte(`{"status":0,"result":[{"name":"DailyApiRequests","max":100,"remaining":90}]}`)},
		"figure without max":  {Stdout: []byte(`{"status":0,"result":[{"name":"DailyApiRequests","remaining":90},{"name":"DailyScratchOrgs","max":6,"remaining":5},{"name":"ActiveScratchOrgs","max":3,"remaining":3}]}`)},
		"exec error":          {Err: errors.New("sf not found")},
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			p, _, sess := reserveSetup(t, reply)
			r, err := p.CheckReserve(context.Background(), sess, providers.ReserveRequest{APIRequests: 0.4})
			if err == nil {
				t.Fatalf("a failed read passed, result %+v", r)
			}
			if r.Reached {
				t.Fatal("an error must not also claim reached")
			}
		})
	}
}

func TestCheckReserveRefusesInvalidReserveWithoutReading(t *testing.T) {
	for _, v := range []float64{0, -1, 1.5} {
		p, f, sess := reserveSetup(t, fakeReply{Stdout: []byte(limitsJSON(9000, 15000, 5, 6, 3, 3))})
		if _, err := p.CheckReserve(context.Background(), sess, providers.ReserveRequest{APIRequests: v}); err == nil {
			t.Errorf("reserve %v accepted", v)
		}
		if len(f.commands()) != 0 {
			t.Errorf("reserve %v still read the limits", v)
		}
	}
}

func TestCheckReserveNeedsOwnSession(t *testing.T) {
	p, _, _ := reserveSetup(t, fakeReply{})
	if _, err := p.CheckReserve(context.Background(), nil, providers.ReserveRequest{APIRequests: 0.4}); err == nil {
		t.Fatal("a foreign session was accepted")
	}
}
