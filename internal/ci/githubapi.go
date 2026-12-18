package ci

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/core/facts"
)

// DefaultGitHubAPIURL is the REST API root used when GITHUB_API_URL is not set.
const DefaultGitHubAPIURL = "https://api.github.com"

// maxAPIBody caps how much of a response is read, so a broken proxy cannot exhaust memory.
const maxAPIBody = 10 << 20

var (
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	shaPattern   = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
	runIDPattern = regexp.MustCompile(`^[0-9]+$`)
)

// GitHubAPI reads approval evidence from the GitHub REST API. It sends the token only in the
// Authorization header, and no error it returns contains the token.
type GitHubAPI struct {
	baseURL string
	http    *http.Client
	token   string
}

// NewGitHubAPI returns a client for the REST API at baseURL, authenticated by token. An empty
// baseURL means DefaultGitHubAPIURL. A nil client means one with a 30 second timeout.
func NewGitHubAPI(baseURL, token string, hc *http.Client) *GitHubAPI {
	if baseURL == "" {
		baseURL = DefaultGitHubAPIURL
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &GitHubAPI{baseURL: strings.TrimRight(baseURL, "/"), http: hc, token: token}
}

// apiPull is the part of a pull request the client reads.
type apiPull struct {
	Number         int     `json:"number"`
	MergeCommitSHA string  `json:"merge_commit_sha"`
	MergedAt       *string `json:"merged_at"`
	User           struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	State string `json:"state"`
	Head  struct {
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// PullInfo is what a read PERMIT needs to know about a pull request.
type PullInfo struct {
	// State is open or closed.
	State   string
	HeadSHA string
	// Fork is true when the head repository is not the base repository. A pull request whose
	// head repository is gone counts as a fork.
	Fork   bool
	Labels []string
	// HeadRepo is the full name of the head repository, or "" when it is gone.
	HeadRepo string
}

// PullInfo reads a pull request from GET /repos/{repo}/pulls/{number}: its state, head commit,
// whether it comes from a fork and its labels.
func (a *GitHubAPI) PullInfo(ctx context.Context, repo string, number int) (PullInfo, error) {
	if !validRepo(repo) {
		return PullInfo{}, fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	if number <= 0 {
		return PullInfo{}, fmt.Errorf("github api: pull request number %d is not valid", number)
	}
	var p apiPull
	if _, err := a.get(ctx, "/repos/"+repo+"/pulls/"+strconv.Itoa(number), &p); err != nil {
		return PullInfo{}, err
	}
	info := PullInfo{State: p.State, HeadSHA: p.Head.SHA, Fork: true}
	if p.Head.Repo != nil && p.Base.Repo != nil && p.Head.Repo.FullName != "" &&
		strings.EqualFold(p.Head.Repo.FullName, p.Base.Repo.FullName) {
		info.Fork = false
	}
	if p.Head.Repo != nil {
		info.HeadRepo = p.Head.Repo.FullName
	}
	for _, l := range p.Labels {
		info.Labels = append(info.Labels, l.Name)
	}
	return info, nil
}

// PullForCommit returns the pull request a commit came from, from
// GET /repos/{repo}/commits/{sha}/pulls. It picks the merged pull request whose merge commit is
// sha, else the first one listed. A commit with no pull request, or one GitHub does not know
// (HTTP 422), gives number 0 and no error.
func (a *GitHubAPI) PullForCommit(ctx context.Context, repo, sha string) (number int, author string, labels []string, err error) {
	if !validRepo(repo) {
		return 0, "", nil, fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	if !shaPattern.MatchString(sha) {
		return 0, "", nil, fmt.Errorf("github api: commit %q is not a SHA", sha)
	}
	var pulls []apiPull
	status, err := a.get(ctx, "/repos/"+repo+"/commits/"+sha+"/pulls", &pulls)
	if status == http.StatusUnprocessableEntity {
		// GitHub answers 422 "No commit found for SHA" for a commit it does not have.
		return 0, "", nil, nil
	}
	if err != nil {
		return 0, "", nil, err
	}
	if len(pulls) == 0 {
		return 0, "", nil, nil
	}
	pick := pulls[0]
	for _, p := range pulls {
		if p.MergedAt != nil && p.MergeCommitSHA != "" && strings.EqualFold(p.MergeCommitSHA, sha) {
			pick = p
			break
		}
	}
	labels = make([]string, 0, len(pick.Labels))
	for _, l := range pick.Labels {
		labels = append(labels, l.Name)
	}
	return pick.Number, pick.User.Login, labels, nil
}

// Pull returns the author and labels of pull request number, from
// GET /repos/{repo}/pulls/{number}.
func (a *GitHubAPI) Pull(ctx context.Context, repo string, number int) (author string, labels []string, err error) {
	if !validRepo(repo) {
		return "", nil, fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	if number <= 0 {
		return "", nil, fmt.Errorf("github api: pull request number %d is not valid", number)
	}
	var p apiPull
	if _, err := a.get(ctx, "/repos/"+repo+"/pulls/"+strconv.Itoa(number), &p); err != nil {
		return "", nil, err
	}
	labels = make([]string, 0, len(p.Labels))
	for _, l := range p.Labels {
		labels = append(labels, l.Name)
	}
	return p.User.Login, labels, nil
}

// maxEventPages caps how many pages of issue events LabelAdder reads.
const maxEventPages = 20

// apiEvent is one entry from the issue events endpoint.
type apiEvent struct {
	ID        int64     `json:"id"`
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
	Actor     struct {
		Login string `json:"login"`
	} `json:"actor"`
	Label struct {
		Name string `json:"name"`
	} `json:"label"`
}

// LabelAdder returns who added label to issue or pull request number, from
// GET /repos/{repo}/issues/{number}/events. It is the actor of the most recent "labeled" event
// for the label, as long as no later "unlabeled" event removed it. It returns "" when the
// events do not show the label as added. Reading the events needs the issues: read permission.
func (a *GitHubAPI) LabelAdder(ctx context.Context, repo string, number int, label string) (string, error) {
	e, err := a.lastLabelEvent(ctx, repo, number, label)
	return e.Actor.Login, err
}

// LabelAddedAt returns when label was last added to issue or pull request number, and false when
// the events do not show it as added (never added, or removed since). A label removed and added
// again counts from the later time. Reading the events needs the issues: read permission.
func (a *GitHubAPI) LabelAddedAt(ctx context.Context, repo string, number int, label string) (time.Time, bool, error) {
	e, err := a.lastLabelEvent(ctx, repo, number, label)
	if err != nil || e.ID == 0 {
		return time.Time{}, false, err
	}
	return e.CreatedAt, true, nil
}

// LabelAddedBy returns who last added label to issue or pull request number and when, from one
// read of the issue events, and false when the events do not show it as added (never added, or
// removed since). Reading the events needs the issues: read permission.
func (a *GitHubAPI) LabelAddedBy(ctx context.Context, repo string, number int, label string) (login string, at time.Time, found bool, err error) {
	e, err := a.lastLabelEvent(ctx, repo, number, label)
	if err != nil || e.ID == 0 {
		return "", time.Time{}, false, err
	}
	return e.Actor.Login, e.CreatedAt, true, nil
}

// lastLabelEvent returns the most recent "labeled" event for label that no later "unlabeled"
// event undid, or the zero event.
func (a *GitHubAPI) lastLabelEvent(ctx context.Context, repo string, number int, label string) (apiEvent, error) {
	if !validRepo(repo) {
		return apiEvent{}, fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	if number <= 0 {
		return apiEvent{}, fmt.Errorf("github api: issue number %d is not valid", number)
	}
	path := "/repos/" + repo + "/issues/" + strconv.Itoa(number) + "/events"
	url := a.baseURL + path + "?per_page=100"
	var all []apiEvent
	for page := 0; url != ""; page++ {
		if page == maxEventPages {
			return apiEvent{}, fmt.Errorf("github api: GET %s: more than %d pages of events", path, maxEventPages)
		}
		// The token goes only to the API root it was configured for.
		if !strings.HasPrefix(url, a.baseURL+"/") {
			return apiEvent{}, fmt.Errorf("github api: GET %s: the next page is outside the API root", path)
		}
		var events []apiEvent
		status, next, err := a.fetch(ctx, url, path, &events)
		if err != nil {
			if status == http.StatusForbidden {
				// GitHub also answers 403 for a rate limit, so the hint says "if".
				return apiEvent{}, fmt.Errorf("%w. If the token lacks the permission, grant issues: read to the job (permissions: issues: read), because reading who added a label needs it", err)
			}
			return apiEvent{}, err
		}
		all = append(all, events...)
		url = next
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].CreatedAt.Before(all[j].CreatedAt)
		}
		return all[i].ID < all[j].ID
	})
	var last apiEvent
	for _, e := range all {
		if e.Label.Name != label {
			continue
		}
		switch e.Event {
		case "labeled":
			last = e
		case "unlabeled":
			last = apiEvent{}
		}
	}
	return last, nil
}

// maxRunPages caps how many pages of workflow runs FirstPullRequestRun reads.
const maxRunPages = 10

// FirstPullRequestRun returns when GitHub first created a pull_request workflow run of this
// repository for commit headSHA, from GET /repos/{repo}/actions/runs, and false when there is
// none. The time is set by GitHub, not by the commit's author. Reading runs needs the
// actions: read permission.
func (a *GitHubAPI) FirstPullRequestRun(ctx context.Context, repo, headSHA string) (time.Time, bool, error) {
	if !validRepo(repo) {
		return time.Time{}, false, fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	if !shaPattern.MatchString(headSHA) {
		return time.Time{}, false, fmt.Errorf("github api: commit %q is not a SHA", headSHA)
	}
	path := "/repos/" + repo + "/actions/runs"
	url := a.baseURL + path + "?event=pull_request&per_page=100&head_sha=" + strings.ToLower(headSHA)
	var first time.Time
	found := false
	for page := 0; url != ""; page++ {
		if page == maxRunPages {
			return time.Time{}, false, fmt.Errorf("github api: GET %s: more than %d pages of runs", path, maxRunPages)
		}
		if !strings.HasPrefix(url, a.baseURL+"/") {
			return time.Time{}, false, fmt.Errorf("github api: GET %s: the next page is outside the API root", path)
		}
		var body struct {
			Runs []struct {
				CreatedAt time.Time `json:"created_at"`
				HeadSHA   string    `json:"head_sha"`
				Event     string    `json:"event"`
			} `json:"workflow_runs"`
		}
		status, next, err := a.fetch(ctx, url, path, &body)
		if err != nil {
			if status == http.StatusForbidden {
				return time.Time{}, false, fmt.Errorf("%w. If the token lacks the permission, grant actions: read to the job (permissions: actions: read), because ordering a label against a push needs it", err)
			}
			return time.Time{}, false, err
		}
		for _, r := range body.Runs {
			if !strings.EqualFold(r.HeadSHA, headSHA) || r.Event != "pull_request" || r.CreatedAt.IsZero() {
				continue
			}
			if !found || r.CreatedAt.Before(first) {
				first, found = r.CreatedAt, true
			}
		}
		url = next
	}
	return first, found, nil
}

// apiApproval is one entry from the run approvals endpoint.
type apiApproval struct {
	State   string `json:"state"`
	Comment string `json:"comment"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Environments []struct {
		Name string `json:"name"`
	} `json:"environments"`
}

// RunApprovals returns the environment reviews of a workflow run, from
// GET /repos/{repo}/actions/runs/{run_id}/approvals. A review that covered several
// environments gives one approval per environment.
func (a *GitHubAPI) RunApprovals(ctx context.Context, repo, runID string) ([]facts.Approval, error) {
	if !validRepo(repo) {
		return nil, fmt.Errorf("github api: repository %q is not owner/name", repo)
	}
	if !runIDPattern.MatchString(runID) {
		return nil, fmt.Errorf("github api: run Id %q is not a number", runID)
	}
	var raw []apiApproval
	if _, err := a.get(ctx, "/repos/"+repo+"/actions/runs/"+runID+"/approvals", &raw); err != nil {
		return nil, err
	}
	out := []facts.Approval{}
	for _, r := range raw {
		base := facts.Approval{
			Mechanism: "environment",
			Approver:  r.User.Login,
			State:     r.State,
			Comment:   r.Comment,
		}
		if len(r.Environments) == 0 {
			out = append(out, base)
			continue
		}
		for _, e := range r.Environments {
			ap := base
			ap.Environment = e.Name
			out = append(out, ap)
		}
	}
	return out, nil
}

// validRepo reports whether repo is owner/name with no path segments such as "..".
func validRepo(repo string) bool {
	if !repoPattern.MatchString(repo) {
		return false
	}
	for _, part := range strings.Split(repo, "/") {
		if strings.Trim(part, ".") == "" {
			return false
		}
	}
	return true
}

// apiError is the body GitHub sends with an error status.
type apiError struct {
	Message string `json:"message"`
}

// get fetches path and decodes a 200 body into v. It returns the HTTP status whenever a
// response arrived, so callers can tell a 422 apart from other failures.
func (a *GitHubAPI) get(ctx context.Context, path string, v any) (int, error) {
	status, _, err := a.fetch(ctx, a.baseURL+path, path, v)
	return status, err
}

// fetch GETs url and decodes a 200 body into v. It returns the status and the URL of the next
// page from the Link header, or "" when there is none. label names the request in errors.
func (a *GitHubAPI) fetch(ctx context.Context, url, label string, v any) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", fmt.Errorf("github api: GET %s: %w", label, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "glassops")
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		// url.Error carries the URL, which holds no token, and the transport error.
		return 0, "", fmt.Errorf("github api: GET %s: %w", label, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBody))
	if err != nil {
		return resp.StatusCode, "", fmt.Errorf("github api: GET %s: read body: %w", label, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e apiError
		_ = json.Unmarshal(body, &e)
		msg := e.Message
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return resp.StatusCode, "", fmt.Errorf("github api: GET %s: HTTP %d: %s", label, resp.StatusCode, msg)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return resp.StatusCode, "", fmt.Errorf("github api: GET %s: parse body: %w", label, err)
	}
	return resp.StatusCode, nextLink(resp.Header.Get("Link")), nil
}

// nextLink returns the rel="next" URL from a Link header, or "".
func nextLink(h string) string {
	for _, part := range strings.Split(h, ",") {
		url, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if !ok {
			continue
		}
		for _, p := range strings.Split(params, ";") {
			if strings.TrimSpace(p) == `rel="next"` {
				return strings.Trim(strings.TrimSpace(url), "<>")
			}
		}
	}
	return ""
}
