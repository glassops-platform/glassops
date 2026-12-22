package ci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const agentsToken = "ghs_syntheticAgentsToken"

func agentsServer(t *testing.T, h http.HandlerFunc) *GitHubAPI {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewGitHubAPI(srv.URL, agentsToken, nil)
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPullsForCommit(t *testing.T) {
	body := ""
	link := ""
	status := http.StatusOK
	api := agentsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/commits/"+mergeSHA+"/pulls" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("asked for %s", r.URL)
		}
		if link != "" {
			w.Header().Set("Link", link)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	get := func() ([]PullAuthor, bool) {
		t.Helper()
		pulls, more, err := api.PullsForCommit(context.Background(), "o/r", mergeSHA)
		if err != nil {
			t.Fatal(err)
		}
		return pulls, more
	}
	body = `[{"number":1,"merged_at":null,"user":{"login":"a","type":"User"}},{"number":2,"merged_at":"2026-12-01T00:00:00Z","user":{"login":"Copilot","type":"Bot"}}]`
	if pulls, more := get(); more || !reflect.DeepEqual(pulls, []PullAuthor{{2, Account{"Copilot", "Bot"}}}) {
		t.Fatalf("an open pull request that also holds the commit was kept: %+v, more %v", pulls, more)
	}
	body = `[{"number":1,"merged_at":null,"user":{"login":"a","type":"User"}},{"number":3,"merged_at":null,"user":null}]`
	link = `<https://example.org/x>; rel="next"`
	if pulls, more := get(); !more || !reflect.DeepEqual(pulls, []PullAuthor{{1, Account{"a", "User"}}, {3, Account{}}}) {
		t.Fatalf("%+v, more %v", pulls, more)
	}
	body, link, status = `{"message":"No commit found for SHA"}`, "", http.StatusUnprocessableEntity
	if pulls, more := get(); more || len(pulls) != 0 {
		t.Fatalf("%+v, more %v", pulls, more)
	}
	for _, bad := range [][2]string{{"o", mergeSHA}, {"../r", mergeSHA}, {"o/r", "main"}, {"o/r", mergeSHA + "/../x"}} {
		if _, _, err := api.PullsForCommit(context.Background(), bad[0], bad[1]); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func commitPage(from, to int) []map[string]any {
	out := []map[string]any{}
	for i := from; i < to; i++ {
		out = append(out, map[string]any{
			"sha":       fmt.Sprintf("%040X", i),
			"commit":    map[string]any{"message": fmt.Sprintf("commit %d", i)},
			"author":    map[string]any{"login": "alice", "type": "User"},
			"committer": nil,
		})
	}
	return out
}

func TestPullCommitsFollowsPages(t *testing.T) {
	var asked []string
	var api *GitHubAPI
	api = agentsServer(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(jsonText(t, commitPage(100, 103))))
			return
		}
		// GitHub's own next link names the repository by its number.
		w.Header().Set("Link", `<`+api.baseURL+`/repositories/1/pulls/7/commits?per_page=100&page=2>; rel="next"`)
		_, _ = w.Write([]byte(jsonText(t, commitPage(0, 100))))
	})
	got, err := api.PullCommits(context.Background(), "o/r", 7)
	if err != nil || len(got) != 103 || len(asked) != 2 {
		t.Fatalf("%d commits, %v, asked %v", len(got), err, asked)
	}
	want := CommitAuthors{SHA: strings.ToLower(fmt.Sprintf("%040X", 102)), Message: "commit 102", Author: Account{"alice", "User"}}
	if got[102] != want {
		t.Fatalf("%+v", got[102])
	}
	for _, n := range []int{0, -1} {
		if _, err := api.PullCommits(context.Background(), "o/r", n); err == nil {
			t.Errorf("accepted pull request %d", n)
		}
	}
}

func TestCommitPagesNeverSendTheTokenElsewhere(t *testing.T) {
	hits := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer other.Close()
	api := agentsServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<`+other.URL+`/x>; rel="next"`)
		_, _ = w.Write([]byte(jsonText(t, commitPage(0, 1))))
	})
	_, err := api.PullCommits(context.Background(), "o/r", 7)
	if err == nil || !strings.Contains(err.Error(), "outside the API root") || hits != 0 {
		t.Fatalf("err %v, %d requests to the other host", err, hits)
	}
}

func TestCommitPagesRefuseABadSHA(t *testing.T) {
	for _, bad := range []string{"", "\x1b[31mabcdef", "main"} {
		api := agentsServer(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(jsonText(t, []map[string]any{{"sha": bad}})))
		})
		if got, err := api.PullCommits(context.Background(), "o/r", 7); err == nil || len(got) != 0 || strings.Contains(err.Error(), "\x1b") {
			t.Errorf("%q gave %+v, %v", bad, got, err)
		}
	}
}

func TestCommitsFromStops(t *testing.T) {
	pages := 0
	var api *GitHubAPI
	api = agentsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if pages == 0 && (r.URL.Path != "/repos/o/r/commits" || r.URL.Query().Get("sha") != mergeSHA) {
			t.Errorf("asked for %s", r.URL)
		}
		pages++
		w.Header().Set("Link", `<`+api.baseURL+`/repositories/1/commits?page=2>; rel="next"`)
		_, _ = w.Write([]byte(jsonText(t, commitPage(0, 3))))
	})
	seen := 0
	if err := api.CommitsFrom(context.Background(), "o/r", mergeSHA, 5, func(CommitAuthors) bool { seen++; return seen < 2 }); err != nil || seen != 2 || pages != 1 {
		t.Fatalf("err %v, saw %d in %d pages", err, seen, pages)
	}
	pages, seen = 0, 0
	if err := api.CommitsFrom(context.Background(), "o/r", mergeSHA, 4, func(CommitAuthors) bool { seen++; return true }); err != nil || seen != 12 || pages != 4 {
		t.Fatalf("err %v, saw %d in %d pages", err, seen, pages)
	}
	if err := api.CommitsFrom(context.Background(), "o/r", "main&x=1", 1, nil); err == nil {
		t.Fatal("accepted a ref that is not a SHA")
	}
}

func TestRateLimitedAndForbidden(t *testing.T) {
	for name, tc := range map[string]struct {
		status             int
		header             map[string]string
		message            string
		limited, forbidden bool
	}{
		"primary limit":                         {403, map[string]string{"X-RateLimit-Remaining": "0"}, "API rate limit exceeded", true, false},
		"secondary limit, message only":         {403, map[string]string{"X-RateLimit-Remaining": "4989"}, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.", true, false},
		"secondary limit, retry after":          {403, map[string]string{"Retry-After": "60"}, "slow down", true, false},
		"429":                                   {429, nil, "", true, false},
		"missing permission":                    {403, map[string]string{"X-RateLimit-Remaining": "4989"}, "Resource not accessible by integration", false, true},
		"server error with a rate limit header": {500, map[string]string{"X-RateLimit-Remaining": "0"}, "", false, false},
		"not found":                             {404, nil, "Not Found", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			api := agentsServer(t, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(jsonText(t, map[string]string{"message": tc.message})))
			})
			_, err := api.PullAuthor(context.Background(), "o/r", 7)
			if err == nil {
				t.Fatal("no error")
			}
			err = fmt.Errorf("wrapped: %w", err)
			if RateLimited(err) != tc.limited || Forbidden(err) != tc.forbidden {
				t.Fatalf("limited %v, forbidden %v: %v", RateLimited(err), Forbidden(err), err)
			}
			if strings.Contains(err.Error(), agentsToken) || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", tc.status)) {
				t.Fatalf("error text: %v", err)
			}
		})
	}
	if RateLimited(errors.New("rate limit")) || Forbidden(nil) || RateLimited(nil) {
		t.Fatal("an error that is not GitHub's answer was classified")
	}
}
