package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

const checkPullRequest = "pull_request"

// workflowRun is the part of a workflow_run event the trusted job relies on. GitHub wrote it,
// so unlike --pr and --pr-head, which usually come from an artifact the pull request's own
// workflow made, a pull request cannot choose it.
type workflowRun struct {
	ID       int64
	Event    string
	HeadSHA  string
	HeadRepo string
	// PullRequests are the numbers GitHub lists. They are empty for a pull request from a fork.
	PullRequests []int
	// RunAttempt is the attempt of the pull request's run, or 0 when the payload has none.
	RunAttempt int64
}

// readWorkflowRun reads the workflow_run event of this job. It returns a reason when the job is
// not a workflow_run job, or the payload cannot be read or lacks a field.
func readWorkflowRun(eventName, path string) (workflowRun, string) {
	if eventName != "workflow_run" {
		return workflowRun{}, fmt.Sprintf("a read PERMIT is made only in a job that a workflow_run event started, and this one is %q. The pull request number and head cannot be tied to the run that GitHub says built them", eventName)
	}
	if path == "" {
		return workflowRun{}, "the CI gave no event payload (GITHUB_EVENT_PATH), so the workflow_run that started this job cannot be read"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return workflowRun{}, "the event payload cannot be read: " + err.Error()
	}
	var ev struct {
		WorkflowRun struct {
			ID             int64  `json:"id"`
			RunAttempt     int64  `json:"run_attempt"`
			Event          string `json:"event"`
			HeadSHA        string `json:"head_sha"`
			HeadRepository *struct {
				FullName string `json:"full_name"`
			} `json:"head_repository"`
			PullRequests []struct {
				Number int `json:"number"`
			} `json:"pull_requests"`
		} `json:"workflow_run"`
	}
	if err := json.Unmarshal(data, &ev); err != nil {
		return workflowRun{}, "the event payload is not valid JSON: " + err.Error()
	}
	w := ev.WorkflowRun
	if w.ID == 0 || w.Event == "" || w.HeadSHA == "" || w.HeadRepository == nil || w.HeadRepository.FullName == "" {
		return workflowRun{}, "the workflow_run event lacks its id, event, head_sha or head_repository"
	}
	out := workflowRun{ID: w.ID, Event: w.Event, HeadSHA: w.HeadSHA, HeadRepo: w.HeadRepository.FullName, RunAttempt: w.RunAttempt}
	for _, p := range w.PullRequests {
		out.PullRequests = append(out.PullRequests, p.Number)
	}
	return out, ""
}

// pullRequestState checks a pull request against the CI's API: it is open, its head is head,
// and a fork's pull request carries the fork label, added after GitHub first saw this head.
// wr is the workflow_run event, or nil when no event is checked. It returns the record a PERMIT
// stores, a deny detail when the pull request does not fit, and an error when a fact could not
// be read.
func pullRequestState(ctx context.Context, api *ci.GitHubAPI, repo string, n int, head, label string, wr *workflowRun) (pr *permit.PullRequest, deny string, err error) {
	info, err := api.PullInfo(ctx, repo, n)
	if err != nil {
		return nil, "", err
	}
	pr = &permit.PullRequest{Number: n, HeadSHA: strings.ToLower(info.HeadSHA), Fork: info.Fork}
	if wr != nil {
		pr.RunID = strconv.FormatInt(wr.ID, 10)
		switch {
		case wr.Event != "pull_request":
			return pr, fmt.Sprintf("the workflow run that started this job was a %q run, and a read serves a pull_request run", wr.Event), nil
		case !strings.EqualFold(wr.HeadSHA, head):
			return pr, fmt.Sprintf("the workflow run built %s, not the %s the read was asked for. The head did not come from the run that GitHub says built it", short(wr.HeadSHA), short(head)), nil
		case !strings.EqualFold(wr.HeadRepo, info.HeadRepo):
			return pr, fmt.Sprintf("the workflow run built a head in %s, and pull request %d has its head in %s, so the number does not belong to that run", wr.HeadRepo, n, info.HeadRepo), nil
		case len(wr.PullRequests) > 0 && !slices.Contains(wr.PullRequests, n):
			return pr, fmt.Sprintf("the workflow run lists pull requests %v, and not %d", wr.PullRequests, n), nil
		}
	}
	switch {
	case info.State != "open":
		return pr, fmt.Sprintf("pull request %d is %s, and a read is made only for an open pull request", n, info.State), nil
	case !strings.EqualFold(info.HeadSHA, head):
		return pr, fmt.Sprintf("pull request %d is at %s, not the %s the read was asked for, so it moved", n, short(info.HeadSHA), short(head)), nil
	}
	if !info.Fork {
		return pr, "", nil
	}
	labelAt, found, err := api.LabelAddedAt(ctx, repo, n, label)
	if err != nil {
		return pr, "", err
	}
	if !found {
		return pr, fmt.Sprintf("pull request %d comes from a fork and has no %q label. A maintainer reads the change and adds it, then runs the job again", n, label), nil
	}
	headAt, seen, err := api.FirstPullRequestRun(ctx, repo, info.HeadSHA)
	if err != nil {
		return pr, "", err
	}
	if !seen {
		return pr, fmt.Sprintf("no pull_request workflow run of this repository is known for head %s, so the %q label cannot be shown to come after it", short(info.HeadSHA), label), nil
	}
	if !labelAt.After(headAt) {
		return pr, fmt.Sprintf("the %q label was added at %s, and GitHub first saw head %s at %s. The label was for an earlier head. A maintainer reads this head and adds the label again", label, labelAt.UTC().Format("2006-01-02T15:04:05Z"), short(info.HeadSHA), headAt.UTC().Format("2006-01-02T15:04:05Z")), nil
	}
	pr.Label = label
	return pr, "", nil
}

// readPullRequest is the pull_request check of gate --read. It requires a workflow_run event
// and ties --pr and --pr-head to it, then checks the pull request with pullRequestState. A pull
// request that does not fit is a failed check, so the PERMIT denies. A fact that cannot be read
// is evidence that could not be gathered.
func (app *App) readPullRequest(ctx context.Context, gr *gateRun, cfg *config.Config, c ci.Context, o *gateOptions) (policy.Result, *permit.PullRequest) {
	deny := func(format string, args ...any) policy.Result {
		return policy.Result{Rule: checkPullRequest, Outcome: policy.Fail, Detail: fmt.Sprintf(format, args...)}
	}
	wr, why := readWorkflowRun(c.Event, app.Getenv("GITHUB_EVENT_PATH"))
	if why != "" {
		return deny("%s", why), nil
	}
	if c.Token == "" || c.Repo == "" {
		gr.evidenceFail(checkPullRequest, "the CI gave no repository or token, so the pull request cannot be read. Give the job GITHUB_TOKEN with actions: read, issues: read and pull-requests: read")
		return policy.Result{Rule: checkPullRequest, Outcome: policy.Fail, Detail: "the pull request was not read"}, nil
	}
	api := ci.NewGitHubAPI(app.Getenv("GITHUB_API_URL"), c.Token, nil)
	label := cfg.Policy.Reads.Label()
	pr, why, err := pullRequestState(ctx, api, c.Repo, o.prNumber, o.prHead, label, &wr)
	if err != nil {
		gr.evidenceFail(checkPullRequest, err.Error())
		return policy.Result{Rule: checkPullRequest, Outcome: policy.Fail, Detail: "the pull request was not read"}, nil
	}
	if why != "" {
		return deny("%s", why), pr
	}
	if pr.Fork {
		return policy.Result{Rule: checkPullRequest, Outcome: policy.Pass, Detail: fmt.Sprintf("pull request %d is open at %s, from a fork, built by run %s, and carries the %q label added after that head first appeared", o.prNumber, short(o.prHead), pr.RunID, label)}, pr
	}
	return policy.Result{Rule: checkPullRequest, Outcome: policy.Pass, Detail: fmt.Sprintf("pull request %d is open at %s, from this repository, built by run %s", o.prNumber, short(o.prHead), pr.RunID)}, pr
}

// recheckPullRequest checks again, right before a read operation runs, that the pull request the
// PERMIT was made for is still open and still at the same head, and for a fork that its label is
// still there and still came after the head. It adds a pull_request check to res.
func (app *App) recheckPullRequest(ctx context.Context, c ci.CI, cfg *config.Config, pm permit.Permit, res *run.Result) error {
	fail := func(err error) error {
		res.AddCheck(checkPullRequest, run.StatusError, err.Error())
		return err
	}
	if pm.PullRequest == nil {
		return fail(errors.New("the PERMIT records no pull request"))
	}
	cc := c.Context()
	if cc.Token == "" || cc.Repo == "" {
		return fail(errors.New("the CI gave no repository or token, so the pull request cannot be read again. Give the job GITHUB_TOKEN with actions: read, issues: read and pull-requests: read"))
	}
	api := ci.NewGitHubAPI(app.Getenv("GITHUB_API_URL"), cc.Token, nil)
	pr, why, err := pullRequestState(ctx, api, cc.Repo, pm.PullRequest.Number, pm.PullRequest.HeadSHA, cfg.Policy.Reads.Label(), nil)
	if err != nil {
		return fail(err)
	}
	if why != "" {
		return fail(errors.New(why))
	}
	res.AddCheck(checkPullRequest, run.StatusPass, fmt.Sprintf("pull request %d is still open at %s", pr.Number, short(pr.HeadSHA)))
	return nil
}
