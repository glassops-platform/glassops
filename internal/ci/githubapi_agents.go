package ci

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Account is a GitHub account as the REST API returns it. Type is "User", "Bot" or
// "Organization". Both are empty when GitHub links the commit or pull request to no account.
type Account struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// PullAuthor is a pull request and who opened it.
type PullAuthor struct {
	Number int
	Author Account
}

// CommitAuthors is a commit with the accounts GitHub links it to.
type CommitAuthors struct {
	SHA       string
	Message   string
	Author    Account
	Committer Account
}

// MaxPullCommits is the most commits GitHub lists for one pull request. A pull request with this
// many may have more.
const MaxPullCommits = 250

// apiAuthored is the part of a pull request PullsForCommit and PullAuthor read.
type apiAuthored struct {
	Number   int      `json:"number"`
	MergedAt *string  `json:"merged_at"`
	User     *Account `json:"user"`
}

// apiCommit is one entry of a commit list.
type apiCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
	Author    *Account `json:"author"`
	Committer *Account `json:"committer"`
}

func (c apiCommit) authors() CommitAuthors {
	return CommitAuthors{SHA: strings.ToLower(c.SHA), Message: c.Commit.Message, Author: account(c.Author), Committer: account(c.Committer)}
}

func account(a *Account) Account {
	if a == nil {
		return Account{}
	}
	return *a
}

// PullsForCommit returns every pull request a commit came from, from
// GET /repos/{repo}/commits/{sha}/pulls: the merged ones, or every one listed when none is
// merged. A commit with no pull request, or one GitHub does not know (HTTP 422), gives none.
// more is true when GitHub has further pages.
func (a *GitHubAPI) PullsForCommit(ctx context.Context, repo, sha string) (pulls []PullAuthor, more bool, err error) {
	if !validRepo(repo) {
		return nil, false, fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	if !shaPattern.MatchString(sha) {
		return nil, false, fmt.Errorf("github api: commit %q is not a SHA", sha)
	}
	path := "/repos/" + repo + "/commits/" + sha + "/pulls"
	var raw []apiAuthored
	status, next, err := a.fetch(ctx, a.baseURL+path+"?per_page=100", path, &raw)
	if status == http.StatusUnprocessableEntity {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var merged, all []PullAuthor
	for _, p := range raw {
		got := PullAuthor{Number: p.Number, Author: account(p.User)}
		all = append(all, got)
		if p.MergedAt != nil {
			merged = append(merged, got)
		}
	}
	if len(merged) > 0 {
		all = merged
	}
	return all, next != "", nil
}

// PullAuthor returns who opened pull request number, from GET /repos/{repo}/pulls/{number}.
func (a *GitHubAPI) PullAuthor(ctx context.Context, repo string, number int) (PullAuthor, error) {
	if !validRepo(repo) {
		return PullAuthor{}, fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	if number <= 0 {
		return PullAuthor{}, fmt.Errorf("github api: pull request number %d is not valid", number)
	}
	var p apiAuthored
	if _, err := a.get(ctx, "/repos/"+repo+"/pulls/"+strconv.Itoa(number), &p); err != nil {
		return PullAuthor{}, err
	}
	return PullAuthor{Number: number, Author: account(p.User)}, nil
}

// PullCommits returns the commits of pull request number, from
// GET /repos/{repo}/pulls/{number}/commits. GitHub lists at most MaxPullCommits.
func (a *GitHubAPI) PullCommits(ctx context.Context, repo string, number int) ([]CommitAuthors, error) {
	if number <= 0 {
		return nil, fmt.Errorf("github api: pull request number %d is not valid", number)
	}
	var out []CommitAuthors
	rel := "/pulls/" + strconv.Itoa(number) + "/commits"
	err := a.commitPages(ctx, repo, rel, "?per_page=100", MaxPullCommits/100+1, func(c CommitAuthors) bool {
		out = append(out, c)
		return true
	})
	return out, err
}

// CommitsFrom reads the history of commit sha, newest first, from GET /repos/{repo}/commits, and
// gives each commit to visit until visit returns false or maxPages pages are read. It is the
// light way to resolve the accounts of many commits: unlike the compare endpoint it returns no
// changed files.
func (a *GitHubAPI) CommitsFrom(ctx context.Context, repo, sha string, maxPages int, visit func(CommitAuthors) bool) error {
	if !shaPattern.MatchString(sha) {
		return fmt.Errorf("github api: commit %q is not a SHA", sha)
	}
	return a.commitPages(ctx, repo, "/commits", "?per_page=100&sha="+sha, maxPages, visit)
}

func (a *GitHubAPI) commitPages(ctx context.Context, repo, rel, query string, maxPages int, visit func(CommitAuthors) bool) error {
	if !validRepo(repo) {
		return fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	path := "/repos/" + repo + rel
	url := a.baseURL + path + query
	for page := 0; url != "" && page < maxPages; page++ {
		// The token goes only to the API root it was configured for.
		if !strings.HasPrefix(url, a.baseURL+"/") {
			return fmt.Errorf("github api: GET %s: the next page is outside the API root", path)
		}
		var raw []apiCommit
		_, next, err := a.fetch(ctx, url, path, &raw)
		if err != nil {
			return err
		}
		for _, c := range raw {
			if !shaPattern.MatchString(c.SHA) {
				return fmt.Errorf("github api: GET %s: a commit in the answer has no valid SHA", path)
			}
			if !visit(c.authors()) {
				return nil
			}
		}
		url = next
	}
	return nil
}

// statusError is an answer other than 200. Its text never holds the token.
type statusError struct {
	text    string
	status  int
	limited bool
}

func (e *statusError) Error() string { return e.text }

// RateLimited reports whether GitHub refused a request because of a rate limit. The primary limit
// answers 403 or 429 with no requests remaining. A secondary limit answers 403 or 429 with
// requests remaining, and a Retry-After header or only a message.
func RateLimited(err error) bool {
	var e *statusError
	return errors.As(err, &e) && e.limited
}

// Forbidden reports whether GitHub refused a request with 403 for another reason than a rate
// limit, which is most often a permission the token lacks.
func Forbidden(err error) bool {
	var e *statusError
	return errors.As(err, &e) && e.status == http.StatusForbidden && !e.limited
}

func newStatusError(label string, resp *http.Response, msg string) *statusError {
	limited := resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" ||
			resp.Header.Get("Retry-After") != "" || strings.Contains(strings.ToLower(msg), "rate limit"))
	return &statusError{
		text:   fmt.Sprintf("github api: GET %s: HTTP %d: %s", label, resp.StatusCode, msg),
		status: resp.StatusCode, limited: limited,
	}
}
