package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/agentevidence"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/gitref"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
)

// agentEvidenceCheck is the check gate adds when policy.agents.evidence is on. It is always
// skipped, so it never denies.
const agentEvidenceCheck = "agent.evidence"

// Caps on one read of a change. Past any of them the evidence is incomplete.
const (
	maxAgentCommits     = 500
	maxAgentPulls       = 100
	maxAgentCommitPages = 5
)

// maxAgentErrorText is how much of an error the check repeats. The text may come from the API.
const maxAgentErrorText = 300

// Permissions a refused read most likely lacks.
const (
	readPullsPermission   = "Reading pull requests needs the pull-requests: read permission"
	readCommitsPermission = "Reading commits needs the contents: read permission"
)

// agentReadBudget is the longest gate spends reading a change for agents. Tests shorten it.
var agentReadBudget = 60 * time.Second

// agentInput is what agentFacts needs from the gate run.
type agentInput struct {
	dir  string
	ci   ci.Context
	hist policyHistory
}

// agentFacts reads the change for signs of coding agents, when policy.agents.evidence is on, and
// returns what the PERMIT records. It sets the change.agent_* facts and adds one skipped check.
// It is evidence only: it never calls evidenceFail, so nothing it meets can change the verdict or
// the exit code, and a read that fails or panics only makes the evidence incomplete.
func (r *gateRun) agentFacts(ctx context.Context, in agentInput) *permit.Provenance {
	cfg := r.cfg.Policy.Agents
	if !cfg.Evidence {
		return nil
	}
	rules, err := agentevidence.NewRules(cfg.Identities, cfg.Ignore, cfg.Trailers)
	read := &agentReader{run: r, in: in, col: agentevidence.NewCollector(rules)}
	if err != nil {
		// config.Load compiles the patterns, so this is a defect and not a user error.
		read.stop(agentevidence.ReasonInternal, err)
	}
	func() {
		defer func() {
			if p := recover(); p != nil {
				read.stop(agentevidence.ReasonInternal, fmt.Errorf("%v", p))
			}
		}()
		ctx, cancel := context.WithTimeout(ctx, agentReadBudget)
		defer cancel()
		read.change(ctx)
	}()

	res := read.col.Result()
	r.doc.Set(facts.ChangeAgentAuthored, res.Authored)
	r.doc.Set(facts.ChangeAgentCommits, res.Commits)
	r.doc.Set(facts.ChangeAgentCommitsScanned, res.Scanned)
	r.doc.Set(facts.ChangeAgentIdentities, res.Identities)
	r.doc.Set(facts.ChangeAgentSources, res.Sources)
	r.doc.Set(facts.ChangeAgentPullRequests, res.PullRequests)
	r.doc.Set(facts.ChangeAgentReasons, res.Reasons)
	// Last, so a document without it never claims anything about agents.
	r.doc.Set(facts.ChangeAgentEvidence, res.Evidence)

	detail := fmt.Sprintf("agent_authored=%t evidence=%s commits=%d/%d", res.Authored, res.Evidence, res.Commits, res.Scanned)
	if len(res.Sources) > 0 {
		detail += " sources=" + strings.Join(res.Sources, ",")
	}
	if len(res.Reasons) > 0 {
		detail += " reasons=" + strings.Join(res.Reasons, ",")
	}
	if len(read.why) > 0 {
		detail += ". " + strings.Join(read.why, ". ")
	}
	r.notes = append(r.notes, policy.Result{Rule: agentEvidenceCheck, Outcome: policy.Skipped, Detail: detail})
	return &permit.Provenance{
		AgentAuthored: res.Authored, Evidence: res.Evidence, Reasons: res.Reasons,
		Commits: res.Commits, CommitsScanned: res.Scanned, PullRequests: res.PullRequests,
		Identities: res.Identities, Sources: res.Sources,
	}
}

// agentReader reads one change into a collector.
type agentReader struct {
	run *gateRun
	in  agentInput
	col *agentevidence.Collector
	// why holds the error behind each reason that has one.
	why []string
}

// stop records a reason and the error behind it.
func (a *agentReader) stop(reason string, err error) {
	a.col.Reason(reason)
	if err != nil {
		a.why = append(a.why, agentevidence.CleanText(err.Error(), maxAgentErrorText))
	}
}

// api records an API error, with the permission to name when GitHub refused the read. The caller reads no more from the API after one, because the next
// request would most likely fail the same way and the evidence is incomplete already.
func (a *agentReader) api(err error, permission string) {
	switch {
	case ci.RateLimited(err):
		a.stop(agentevidence.ReasonRateLimited, err)
	case ci.Forbidden(err):
		a.stop(agentevidence.ReasonForbidden, err)
		a.why = append(a.why, permission)
	default:
		a.stop(agentevidence.ReasonAPI, err)
	}
}

// change reads the change: the pull request on a pull request event, else the commits from the
// target's deployed tag to this commit and every pull request they came from.
func (a *agentReader) change(ctx context.Context) {
	c := a.in.ci
	var api *ci.GitHubAPI
	switch {
	case c.CI != "github":
		a.stop(agentevidence.ReasonCI, nil)
	case c.Token == "" || c.Repo == "":
		a.stop(agentevidence.ReasonNoToken, nil)
	default:
		api = ci.NewGitHubAPI(a.run.app.Getenv("GITHUB_API_URL"), c.Token, nil)
	}
	if n, err := strconv.Atoi(c.PRNumber); api != nil && err == nil {
		pull, err := api.PullAuthor(ctx, c.Repo, n)
		if err != nil {
			a.api(err, readPullsPermission)
			return
		}
		a.pull(ctx, api, pull)
		return
	}

	log := a.log()
	for _, commit := range log {
		a.col.Message(commit.SHA, commit.Message)
		if api != nil {
			a.col.Want(commit.SHA)
		}
	}
	if api == nil {
		return
	}
	landed := gitref.FirstParents(log, c.SHA)
	if len(landed) > maxAgentPulls {
		a.stop(agentevidence.ReasonManyPulls, nil)
		landed = landed[:maxAgentPulls]
	}
	read := 0
	for _, sha := range landed {
		pulls, more, err := api.PullsForCommit(ctx, c.Repo, sha)
		if err != nil {
			a.api(err, readPullsPermission)
			return
		}
		if more {
			a.stop(agentevidence.ReasonManyPulls, nil)
		}
		for _, p := range pulls {
			if a.col.HasPull(p.Number) {
				continue
			}
			if read == maxAgentPulls {
				a.stop(agentevidence.ReasonManyPulls, nil)
				break
			}
			read++
			if !a.pull(ctx, api, p) {
				return
			}
		}
	}
	// What is left landed without a pull request, or as a squash, a merge or a rebase of one.
	if a.col.Unresolved() > 0 {
		err := api.CommitsFrom(ctx, c.Repo, c.SHA, maxAgentCommitPages, func(got ci.CommitAuthors) bool {
			if a.col.Wants(got.SHA) {
				a.col.Accounts(got.SHA, agentAccount(got.Author), agentAccount(got.Committer))
			}
			return a.col.Unresolved() > 0
		})
		if err != nil {
			a.api(err, readCommitsPermission)
			return
		}
	}
	a.col.NameUnresolved()
}

// pull reads a pull request's author and its commits. It returns false after an API error.
func (a *agentReader) pull(ctx context.Context, api *ci.GitHubAPI, p ci.PullAuthor) bool {
	a.col.Pull(p.Number, agentAccount(p.Author))
	commits, err := api.PullCommits(ctx, a.in.ci.Repo, p.Number)
	if err != nil {
		a.api(err, readPullsPermission)
		return false
	}
	if len(commits) >= ci.MaxPullCommits {
		a.stop(agentevidence.ReasonManyCommits, nil)
	}
	for _, c := range commits {
		a.col.Message(c.SHA, c.Message)
		a.col.Accounts(c.SHA, agentAccount(c.Author), agentAccount(c.Committer))
	}
	return true
}

// log reads the change's commits from git: the range from the deployed tag, or only this commit
// when there is no range to read.
func (a *agentReader) log() []gitref.LoggedCommit {
	dir, commit, base := a.in.dir, a.in.ci.SHA, a.in.hist.base
	git := func(dir string, args ...string) (string, error) {
		out, err := a.run.app.Run(dir, "git", args...)
		return string(out), err
	}
	shallow, err := gitref.IsShallow(git, dir)
	switch {
	case err != nil:
		a.stop(agentevidence.ReasonRange, err)
	case shallow:
		a.stop(agentevidence.ReasonShallow, nil)
	}
	switch {
	case base != "":
		log, err := gitref.RangeLog(git, dir, base, commit, maxAgentCommits+1)
		if err != nil {
			a.stop(agentevidence.ReasonRange, err)
			break
		}
		if !shallow {
			// A deploy of a commit the tag did not come from undoes commits this range does not
			// list.
			if ok, _ := a.run.tagIsAncestor(dir, base, commit); !ok {
				a.stop(agentevidence.ReasonTagNotAncestor, nil)
			}
		}
		if len(log) > maxAgentCommits {
			a.stop(agentevidence.ReasonManyCommits, nil)
			log = log[:maxAgentCommits]
		}
		return log
	case a.in.hist.ok:
		a.stop(agentevidence.ReasonNoTag, nil)
	default:
		// policyFacts could not read the history, and has said why.
		a.stop(agentevidence.ReasonRange, nil)
	}
	log, err := gitref.CommitLog(git, dir, commit)
	if err != nil {
		a.stop(agentevidence.ReasonRange, err)
	}
	return log
}

func agentAccount(a ci.Account) agentevidence.Account {
	return agentevidence.Account{Login: a.Login, Type: a.Type}
}
