package cli

import (
	"strings"
	"testing"
	"time"
)

func TestLabelTimingAfterAndWhy(t *testing.T) {
	head := "d78a36cf7ec8ef386fff018d76e83a0b0a6e2aa9"
	seen := time.Date(2026, 11, 21, 17, 13, 50, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		t     labelTiming
		after bool
		why   string
	}{
		{"added after the head", labelTiming{Found: true, AddedAt: seen.Add(17 * time.Second), Seen: true, HeadAt: seen, Head: head}, true, ""},
		{"added at the same second as the head", labelTiming{Found: true, AddedAt: seen, Seen: true, HeadAt: seen, Head: head}, false, "earlier head"},
		{"added before the head", labelTiming{Found: true, AddedAt: seen.Add(-3 * time.Second), Seen: true, HeadAt: seen, Head: head}, false, "2026-11-21T17:13:47Z"},
		{"no run for the head", labelTiming{Found: true, AddedAt: seen, Head: head}, false, "no pull_request workflow run"},
		{"label not added", labelTiming{Head: head}, false, "do not show"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.t.After(); got != tc.after {
				t.Fatalf("After() = %v", got)
			}
			why := tc.t.Why("ok")
			if (tc.why == "") != (why == "") || !strings.Contains(why, tc.why) {
				t.Fatalf("Why() = %q, want it to contain %q", why, tc.why)
			}
		})
	}
}
