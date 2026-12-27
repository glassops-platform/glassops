package permit

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var branchRun = Run{CI: "github", Repository: "acme/app", ID: "99"}

// branchPermitFor is readPermitFor for a build of the default branch.
func branchPermitFor(t *testing.T, edit func(*Permit)) Permit {
	t.Helper()
	return readPermitFor(t, func(p *Permit) {
		r := branchRun
		p.PullRequest, p.DefaultBranch, p.Run = nil, &DefaultBranch{Name: "main", Event: "schedule"}, &r
		if edit != nil {
			edit(p)
		}
	})
}

func branchWant() ExpectRead {
	w := readWant()
	op := readOp()
	op.ScheduleOK = true
	r := branchRun
	w.PRNumber, w.DefaultBranch, w.OperationConfig, w.Run = 0, true, &op, &r
	return w
}

func TestVerifyReadAcceptsTheDefaultBranch(t *testing.T) {
	for _, event := range []string{"push", "schedule", "workflow_dispatch"} {
		p := branchPermitFor(t, func(p *Permit) { p.DefaultBranch.Event = event })
		if err := VerifyRead(p, opsSigner(), branchWant()); err != nil {
			t.Errorf("%s: %v", event, err)
		}
	}
	// An op step does not say which kind it wants. The PERMIT does.
	w := branchWant()
	w.DefaultBranch = false
	if err := VerifyRead(branchPermitFor(t, nil), opsSigner(), w); err != nil {
		t.Errorf("no kind asked for: %v", err)
	}
	// Outside a run the run is not checked, and only when the caller says so.
	w = branchWant()
	w.Run, w.AnyRun = nil, true
	if err := VerifyRead(branchPermitFor(t, nil), opsSigner(), w); err != nil {
		t.Errorf("any run: %v", err)
	}
}

func TestVerifyReadRefusesABadDefaultBranch(t *testing.T) {
	other := branchRun
	other.ID = "100"
	cases := []struct {
		name string
		edit func(*Permit)
		want func(*ExpectRead)
		text string
	}{
		{"both kinds", func(p *Permit) { p.PullRequest = &PullRequest{Number: 7, HeadSHA: "abc"} }, nil, "names both"},
		{"neither kind", func(p *Permit) { p.DefaultBranch = nil }, nil, "names neither"},
		{"no run", func(p *Permit) { p.Run = nil }, nil, "records the run"},
		{"no branch name", func(p *Permit) { p.DefaultBranch.Name = "" }, nil, "names the branch"},
		{"a workflow_run event", func(p *Permit) { p.DefaultBranch.Event = "workflow_run" }, nil, `started by "workflow_run"`},
		{"a pull_request_target event", func(p *Permit) { p.DefaultBranch.Event = "pull_request_target" }, nil, "cannot ask"},
		{"no event", func(p *Permit) { p.DefaultBranch.Event = "" }, nil, "cannot ask"},
		{"another run", nil, func(w *ExpectRead) { w.Run = &other }, "Run gate --read in this run"},
		{"outside a run", nil, func(w *ExpectRead) { w.Run = nil }, "outside a GitHub Actions run"},
		{"a pull request asked for", nil, func(w *ExpectRead) { w.DefaultBranch, w.PRNumber = false, 7 }, "not for pull request 7"},
		{"an operation nobody let run alone", nil, func(w *ExpectRead) { w.OperationConfig.ScheduleOK = false }, "schedule_ok"},
		{"another login", func(p *Permit) { p.ReadOnly.Login = "other" }, nil, "login"},
		{"no proof", func(p *Permit) { p.ReadOnly = nil }, nil, "read-only proof"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := branchWant()
			if tc.want != nil {
				tc.want(&w)
			}
			err := VerifyRead(branchPermitFor(t, tc.edit), opsSigner(), w)
			if !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("err %v, want a mismatch with %q", err, tc.text)
			}
		})
	}
	w := branchWant()
	w.Now = opsNow.Add(time.Hour)
	if err := VerifyRead(branchPermitFor(t, nil), opsSigner(), w); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
	// The block is inside the signature.
	p := branchPermitFor(t, nil)
	p.DefaultBranch.Event = "push"
	if err := VerifyRead(p, opsSigner(), branchWant()); !errors.Is(err, ErrSignature) {
		t.Fatalf("an edited event: %v", err)
	}
}

func TestVerifyReadRefusesAPullRequestReadForTheDefaultBranch(t *testing.T) {
	w := readWant()
	w.PRNumber, w.DefaultBranch = 0, true
	if err := VerifyRead(readPermitFor(t, nil), opsSigner(), w); !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "not for the default branch") {
		t.Fatalf("err %v", err)
	}
	r := branchRun
	p := readPermitFor(t, func(p *Permit) { p.Run = &r })
	if err := VerifyRead(p, opsSigner(), readWant()); !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "a run of its own") {
		t.Fatalf("a pull request read with a run: %v", err)
	}
}
