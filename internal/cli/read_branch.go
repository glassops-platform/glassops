package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/opresults"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// checkReadEvent is the check of the event that started a run that reads for the default branch.
const checkReadEvent = "read_event"

// Values of the fact read.for.
const (
	readForPullRequest   = "pull_request"
	readForDefaultBranch = "default_branch"
)

// errDefaultBranchNoRun is the refusal of --default-branch on the two verify commands where the
// GitHub Actions run is not known.
var errDefaultBranchNoRun = errors.New("--default-branch checks that the read is from this GitHub Actions run, and this run is not known. In a container, pass GITHUB_ACTIONS, GITHUB_REPOSITORY and GITHUB_RUN_ID. Outside a run, leave the flag out, and the output says what the read was for")

// checkPermitRun is the check permit verify adds for the run of a default branch read PERMIT.
const checkPermitRun = "permit.run"

// readSubject says what a read PERMIT is for, in a message.
func readSubject(p permit.Permit) string {
	switch {
	case p.PullRequest != nil:
		return fmt.Sprintf("pull request %d", p.PullRequest.Number)
	case p.DefaultBranch != nil:
		return fmt.Sprintf("the default branch %s, asked for by a %s event in %s", p.DefaultBranch.Name, p.DefaultBranch.Event, p.Run)
	}
	return "nothing it names"
}

// readEventCheck decides whether this run may ask for a read for the default branch. Its ref
// says too little: GitHub also reports the default branch for a workflow_run job that a fork's
// pull request started, for pull_request_target and for a comment. So the event must be one of
// permit.DefaultBranchReadEvents, and each operation must be schedule_ok, because nobody
// approves the read when it runs. A called workflow has the event of the run that called it.
func readEventCheck(cfg *config.Config, names []string, c ci.CI) policy.Result {
	deny := func(format string, args ...any) policy.Result {
		return policy.Result{Rule: checkReadEvent, Outcome: policy.Fail, Detail: fmt.Sprintf(format, args...)}
	}
	allowed := strings.Join(permit.DefaultBranchReadEvents, ", ")
	var notOK []string
	for _, n := range names {
		if !cfg.Operations[n].ScheduleOK {
			notOK = append(notOK, n)
		}
	}
	event, here := c.Context().Event, currentRun(c)
	switch {
	case c.Name() != "github":
		return deny("a read for the default branch is made only in a GitHub Actions run, where the event and the run are known")
	case here == nil:
		return deny("GitHub gave no run Id or repository (GITHUB_RUN_ID, GITHUB_REPOSITORY), so the PERMIT cannot be bound to this run")
	case event == "workflow_run":
		return deny("a workflow_run event started this job, and a pull request may be behind it. Use --pr and --pr-head for a read for a pull request. A read for the default branch needs one of %s", allowed)
	case !slices.Contains(permit.DefaultBranchReadEvents, event):
		return deny("a %q event started this job, and a read for the default branch needs one of %s, because someone outside the repository can cause others", event, allowed)
	case len(notOK) > 0:
		return deny("read operation %s has no schedule_ok: true, so it can be read only for a pull request", strings.Join(notOK, ", "))
	}
	return policy.Result{Rule: checkReadEvent, Outcome: policy.Pass, Detail: fmt.Sprintf("a %s event started %s, and every operation is schedule_ok", event, here)}
}

// recheckReadEvent checks again, right before a read for the default branch runs, that this job
// was started by the event the PERMIT records. The run itself was checked with the PERMIT. It
// adds a read_event check to res.
func recheckReadEvent(c ci.CI, pm permit.Permit, res *run.Result) error {
	if got := c.Context().Event; got != pm.DefaultBranch.Event {
		err := fmt.Errorf("the PERMIT was made in a run started by %q, and this job says %q", pm.DefaultBranch.Event, got)
		res.AddCheck(checkReadEvent, run.StatusError, err.Error())
		return err
	}
	res.AddCheck(checkReadEvent, run.StatusPass, fmt.Sprintf("this is %s, started by a %s event, as the PERMIT records", pm.Run, pm.DefaultBranch.Event))
	return nil
}

// checkBranchStatement checks a results statement of a read for the default branch, and returns
// a problem when it does not hold. When required, the statement must be from the run the check
// happens in. Where that run is not known it is an error, never a check left out: a container
// that was not given GITHUB_ACTIONS looks like a laptop from inside.
func (app *App) checkBranchStatement(g *globals, st opresults.Statement, required bool) (problem string, err error) {
	about := fmt.Sprintf("%s at %s, a %s run", st.DefaultBranch.Name, short(st.DefaultBranch.Commit), st.DefaultBranch.Event)
	if !required {
		fmt.Fprintf(app.Stdout, "info     default_branch %s, not checked without --default-branch\n", about)
		return "", nil
	}
	c, err := app.detectCI(g)
	if err != nil {
		return "", err
	}
	here := currentRun(c)
	if here == nil {
		return "", errDefaultBranchNoRun
	}
	from := permit.Run{CI: st.Run.CI, Repository: st.Run.Repository, ID: st.Run.ID}
	if from != *here {
		return fmt.Sprintf("default_branch: the statement is from %s, and this is %s", &from, here), nil
	}
	fmt.Fprintf(app.Stdout, "pass     default_branch %s, and it is this run\n", about)
	return "", nil
}
