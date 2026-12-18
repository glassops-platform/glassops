package cli

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/facts"
)

// labelTiming is what the GitHub API shows about when a label was added to a pull request,
// compared with when GitHub first saw the pull request's head.
type labelTiming struct {
	// Found is true when the issue events show the label as added and not removed since.
	Found   bool
	AddedAt time.Time
	// By is the login that last added the label.
	By string
	// Seen is true when GitHub made a pull_request workflow run of this repository for the head.
	Seen   bool
	HeadAt time.Time
	Head   string
}

// After reports whether the label was last added after GitHub first saw the head. A label added
// for an earlier head does not count, because a push after it made a later head.
func (t labelTiming) After() bool {
	return t.Found && t.Seen && t.AddedAt.After(t.HeadAt)
}

// Why says, for a label that does not count, why not. It is "" when the label counts.
func (t labelTiming) Why(label string) string {
	switch {
	case !t.Found:
		return fmt.Sprintf("the events do not show the %q label as added", label)
	case !t.Seen:
		return fmt.Sprintf("no pull_request workflow run of this repository is known for head %s, so the %q label cannot be shown to come after it", short(t.Head), label)
	case !t.After():
		return fmt.Sprintf("the %q label was added at %s, and GitHub first saw head %s at %s. The label was for an earlier head", label, stamp(t.AddedAt), short(t.Head), stamp(t.HeadAt))
	}
	return ""
}

// readLabelTiming reads when label was last added to pull request n and when GitHub first made
// a pull_request workflow run for head. Both times are set by GitHub. A commit's own dates are
// set by whoever makes the commit, so they are never used. The label time needs issues: read and
// the run time needs actions: read.
func readLabelTiming(ctx context.Context, api *ci.GitHubAPI, repo string, n int, head, label string) (labelTiming, error) {
	t := labelTiming{Head: head}
	var err error
	if t.By, t.AddedAt, t.Found, err = api.LabelAddedBy(ctx, repo, n, label); err != nil || !t.Found {
		return t, err
	}
	t.HeadAt, t.Seen, err = api.FirstPullRequestRun(ctx, repo, head)
	return t, err
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// labelEvidence checks the labels a rule counts that the pull request has: the separation of
// duties approval label and the destructive change label. A label counts only when it was last
// added after GitHub first saw the pull request's final head, so a label never approves a push
// made after it. It sets ci.labels_after_head to the labels that count, and returns the
// separation of duties label approval: state "approved" when its label counts, "stale" when it
// was added for an earlier head, "unverified" when GitHub's answers do not show both times or
// could not be read. Only an
// "approved" one satisfies the rule. A read that fails is also an evidence failure, so gate
// denies.
func (r *gateRun) labelEvidence(ctx context.Context, api *ci.GitHubAPI, repo, prNumber string, labels []string) []facts.Approval {
	// The labels of the policy at the deployed tag count too, when it is evaluated.
	sodLabels, destructiveLabels := r.approvalLabels()
	var check []string
	for _, l := range append(slices.Clone(sodLabels), destructiveLabels...) {
		if slices.Contains(labels, l) && !slices.Contains(check, l) {
			check = append(check, l)
		}
	}
	if len(check) == 0 {
		return nil
	}
	after := []string{}
	defer func() {
		slices.Sort(after)
		r.doc.Set(facts.CILabelsAfterHead, after)
	}()

	timing := map[string]labelTiming{}
	var unread string
	n, err := strconv.Atoi(prNumber)
	switch {
	case api == nil:
		unread = "the GitHub API was not read, so when the label was added is unknown"
	case err != nil:
		unread = fmt.Sprintf("pull request number %q is not a number", prNumber)
	default:
		info, err := api.PullInfo(ctx, repo, n)
		if err != nil {
			r.evidenceFail("ci.pull_request_head", err.Error())
			unread = "the pull request's head could not be read: " + err.Error()
			break
		}
		for _, l := range check {
			t, err := readLabelTiming(ctx, api, repo, n, info.HeadSHA, l)
			if err != nil {
				r.evidenceFail("ci.label_timing", err.Error())
				unread = "when the label was added could not be read: " + err.Error()
				continue
			}
			timing[l] = t
			if t.After() {
				after = append(after, l)
			}
		}
	}

	var out []facts.Approval
	for _, sodLabel := range sodLabels {
		if !slices.Contains(check, sodLabel) {
			continue
		}
		ap := facts.Approval{Mechanism: "label", Label: sodLabel}
		t, ok := timing[sodLabel]
		switch {
		case !ok:
			ap.State, ap.Comment = "unverified", unread
		case t.After():
			ap.State, ap.Approver, ap.At = "approved", t.By, t.AddedAt
		case !t.Found || !t.Seen:
			ap.State, ap.Approver, ap.At, ap.Comment = "unverified", t.By, t.AddedAt, t.Why(sodLabel)
		default:
			ap.State, ap.Approver, ap.At, ap.Comment = "stale", t.By, t.AddedAt, t.Why(sodLabel)
		}
		out = append(out, ap)
	}
	return out
}

func destructiveLabel(rule *config.DestructiveLabelRule) string {
	if rule == nil {
		return ""
	}
	return rule.Label
}
