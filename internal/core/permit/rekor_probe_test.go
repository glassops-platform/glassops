package permit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProbeRekorRecordsStatusAndReply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Errorf("method %s, auth %q", r.Method, r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"message":"synthetic outage for user@example.com"}` + strings.Repeat("x", 1000)))
	}))
	defer srv.Close()
	pr := probeRekor(context.Background(), srv.URL)
	if pr.Status != 503 || pr.Error != "" || pr.URL != srv.URL || pr.ElapsedMS < 0 {
		t.Fatalf("probe %+v", pr)
	}
	if len(pr.Reply) > rekorReplyMax || !strings.Contains(pr.Reply, "synthetic outage for u***@example.com") {
		t.Fatalf("reply %q", pr.Reply)
	}
}

// A value the cut would split is masked before the cut.
func TestProbeRekorMasksBeforeTheCut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", rekorReplyMax-10) + " ghs_syntheticTokenValueForTests01"))
	}))
	defer srv.Close()
	pr := probeRekor(context.Background(), srv.URL)
	if strings.Contains(pr.Reply, "ghs_") || len(pr.Reply) > rekorReplyMax {
		t.Fatalf("reply %q", pr.Reply)
	}
}

func TestProbeRekorNoReply(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	pr := probeRekor(context.Background(), url)
	if pr.Status != 0 || pr.Error == "" || strings.Contains(pr.Error, url) {
		t.Fatalf("probe %+v", pr)
	}
}

func TestRekorLogInfoURL(t *testing.T) {
	if RekorLogInfoURL != "https://rekor.sigstore.dev/api/v1/log" {
		t.Fatal(RekorLogInfoURL)
	}
}
