package permit

import (
	"fmt"
	"slices"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
)

// PullRequest is the pull request a read PERMIT was made for. gate --read reads it from the
// CI's API: the pull request is open, its head is HeadSHA, and when it comes from a fork it
// carries the label a maintainer puts on it.
type PullRequest struct {
	Number  int    `json:"number"`
	HeadSHA string `json:"head_sha"`
	// Fork is true when the head repository is not the base repository.
	Fork bool `json:"fork"`
	// Label is the fork label found on the pull request. It is empty when the pull request is
	// not from a fork.
	Label string `json:"label,omitempty"`
	// RunID is the id of the workflow run that triggered the trusted job, from the
	// workflow_run event.
	RunID string `json:"run_id,omitempty"`
}

// DefaultBranch is the build of the default branch a read PERMIT was made for, in place of a
// pull request. The PERMIT's Run is the run that asked, and no other run can use it.
type DefaultBranch struct {
	// Name is the default branch the run was on.
	Name string `json:"name"`
	// Event is the event that started the run, one of DefaultBranchReadEvents.
	Event string `json:"event"`
}

// DefaultBranchReadEvents are the events whose runs may ask for a read for the default branch.
// GitHub also runs a job on the default branch for events someone outside the repository can
// cause, such as workflow_run after a fork's pull request, pull_request_target and
// issue_comment. So being on the default branch is not enough, and any event not listed here is
// refused.
var DefaultBranchReadEvents = []string{"push", "schedule", "workflow_dispatch"}

// CodeItem is one piece of executable code the read login can run, with the SHA-256 of its body
// as the target holds it.
type CodeItem struct {
	// Type is apex, flow or page.
	Type   string `json:"type"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// ReadOnly is what gate --read found about the login a read PERMIT runs as. A PERMIT that
// allows has no writable object outside allow_write, no system permission finding and no code
// outside the lists in the config.
type ReadOnly struct {
	// Login is the name of the login under targets.<name>.logins.
	Login string `json:"login"`
	// WritableObjects are the objects the login can create, edit or delete, sorted. An allowed
	// PERMIT lists only the ones read_only.allow_write names.
	WritableObjects []string `json:"writable_objects"`
	// SystemPermissions are the system permissions the login holds that let it change data,
	// metadata or users, sorted. An allowed PERMIT has none.
	SystemPermissions []string `json:"system_permissions"`
	// Code is the executable code the login can run, with each body's SHA-256, sorted by type
	// and name.
	Code []CodeItem `json:"code"`
}

// ReserveReading is the API requests left on the target when gate --read read them.
type ReserveReading struct {
	Remaining int `json:"remaining"`
	Max       int `json:"max"`
	// Floor is the number of requests that had to stay left.
	Floor int `json:"floor"`
}

// ExpectRead is what a read PERMIT must match to be honoured by glassops op and permit verify.
type ExpectRead struct {
	// TargetName and TargetID name the target, with TargetID in the provider's canonical form
	// and CanonicalID applied to the PERMIT's Id, as for Expect.
	TargetName, TargetID string
	CanonicalID          func(string) string
	// Commit and ConfigSHA256 are the commit and config hash the step runs at.
	Commit, ConfigSHA256 string
	// Operation is the operation's name. The PERMIT must list it.
	Operation string
	// OperationConfig is the operation as the config declares it. It must be a read operation.
	// The command digest is worked out from it and the values the PERMIT records.
	OperationConfig *config.Operation
	// PRNumber, when not zero, is the pull request number the PERMIT must be for.
	PRNumber int
	// DefaultBranch, when true, requires a PERMIT made for the default branch.
	DefaultBranch bool
	// Run is the run the check happens in, or nil outside a GitHub Actions run. A PERMIT made for
	// the default branch must have been made in it, unless AnyRun is set. A PERMIT for a pull
	// request records the pull request's run instead, and this is not used for it.
	Run *Run
	// AnyRun skips the run check, for a check made after the fact outside the run, such as
	// permit verify on a laptop. An op step never sets it.
	AnyRun bool
	Now    time.Time
	// MaxTTL is the longest lifetime the PERMIT may have, which is policy.reads.ttl. Zero means
	// config.MaxReadsTTL.
	MaxTTL time.Duration
}

// VerifyRead checks p's signature with s and that p, a read PERMIT, allows the read operation
// in want. It refuses a PERMIT of another kind first, then runs the checks every PERMIT shares
// (signature, allow, expiry, lifetime, target), then requires that the PERMIT binds no plan,
// and that its commit, config hash, operation, command (with the digest of each data file),
// login and pull request, or default branch run, match. The error wraps the matching sentinel, never any key material.
func VerifyRead(p Permit, s Signer, want ExpectRead) error {
	if err := refuseKind(p, KindRead); err != nil {
		return err
	}
	if p.Signature.Value == "" {
		return fmt.Errorf("%w: the permit is not signed", ErrSignature)
	}
	maxTTL := want.MaxTTL
	if maxTTL <= 0 {
		maxTTL = config.MaxReadsTTL
	}
	if err := verifyEnvelope(p, s, Expect{
		TargetName: want.TargetName, TargetID: want.TargetID, CanonicalID: want.CanonicalID,
		Now: want.Now, MaxTTL: maxTTL,
	}); err != nil {
		return err
	}
	if p.PlanSHA256 != "" || p.ChangeSetSHA256 != "" {
		return fmt.Errorf("%w: a read permit binds no plan, and this one does", ErrMismatch)
	}
	for _, c := range []struct{ name, got, want string }{
		{"commit", p.Commit, want.Commit},
		{"config hash", p.ConfigSHA256, want.ConfigSHA256},
	} {
		if c.want == "" || c.got != c.want {
			return fmt.Errorf("%w: the %s differs", ErrMismatch, c.name)
		}
	}
	if err := checkOperationParams(p); err != nil {
		return err
	}
	if want.OperationConfig == nil || !want.OperationConfig.Read {
		return fmt.Errorf("%w: operation %q is not a read operation, which is all a read PERMIT can authorize", ErrKind, want.Operation)
	}
	if err := checkReadSubject(p, want); err != nil {
		return err
	}
	if p.Login != "" {
		return fmt.Errorf("%w: a read permit records its login under read_only, and this one has a login of its own", ErrMismatch)
	}
	ro := p.ReadOnly
	if ro == nil {
		return fmt.Errorf("%w: a read permit records the read-only proof, and this one does not", ErrMismatch)
	}
	if ro.Login == "" || ro.Login != want.OperationConfig.Login {
		return fmt.Errorf("%w: the permit is for login %q, and operation %q runs as login %q", ErrMismatch, ro.Login, want.Operation, want.OperationConfig.Login)
	}
	if want.Operation == "" || !slices.Contains(p.Operations, want.Operation) {
		return fmt.Errorf("%w: the permit was not issued for operation %q. Run gate --read with it", ErrMismatch, want.Operation)
	}
	cmd, err := ResolveOperation(*want.OperationConfig, p.OperationParams[want.Operation])
	if err != nil {
		return fmt.Errorf("%w: the values the permit records for operation %q do not fit it: %v. Run gate --read again", ErrMismatch, want.Operation, err)
	}
	if cmd.Digest == "" || !slices.Contains(p.ExecCommandsSHA256, cmd.Digest) {
		return fmt.Errorf("%w: the permit does not bind this operation's command. Run gate --read again", ErrMismatch)
	}
	return nil
}

// checkReadSubject checks what a read PERMIT was made for: exactly one of a pull request and the
// default branch, the one want asks for, and for the default branch an operation that may run
// with nobody approving, an event on the list and the run the check happens in.
func checkReadSubject(p Permit, want ExpectRead) error {
	pr, db := p.PullRequest, p.DefaultBranch
	switch {
	case pr != nil && db != nil:
		return fmt.Errorf("%w: a read permit serves a pull request or the default branch, and this one names both", ErrMismatch)
	case pr == nil && db == nil:
		return fmt.Errorf("%w: a read permit names the pull request it serves, or the default branch, and this one names neither", ErrMismatch)
	case pr != nil:
		switch {
		case pr.Number <= 0 || pr.HeadSHA == "":
			return fmt.Errorf("%w: a read permit names the pull request it serves, and this one does not", ErrMismatch)
		case p.Run != nil:
			return fmt.Errorf("%w: a read permit for a pull request records that pull request's run, and this one has a run of its own", ErrMismatch)
		case want.DefaultBranch:
			return fmt.Errorf("%w: the permit is for pull request %d, not for the default branch", ErrMismatch, pr.Number)
		case want.PRNumber != 0 && pr.Number != want.PRNumber:
			return fmt.Errorf("%w: the permit is for pull request %d, not %d", ErrMismatch, pr.Number, want.PRNumber)
		}
		return nil
	}
	switch {
	case want.PRNumber != 0:
		return fmt.Errorf("%w: the permit is for the default branch %s, not for pull request %d", ErrMismatch, db.Name, want.PRNumber)
	case db.Name == "":
		return fmt.Errorf("%w: a read permit for the default branch names the branch, and this one does not", ErrMismatch)
	case !slices.Contains(DefaultBranchReadEvents, db.Event):
		return fmt.Errorf("%w: a run started by %q cannot ask for a read for the default branch", ErrMismatch, db.Event)
	case p.Run == nil:
		return fmt.Errorf("%w: a read permit for the default branch records the run it was made in, and this one does not", ErrMismatch)
	case !want.OperationConfig.ScheduleOK:
		return fmt.Errorf("%w: operation %q has no schedule_ok: true, so it can be read only for a pull request", ErrMismatch, want.Operation)
	}
	if want.AnyRun {
		return nil
	}
	return checkRun(p.Run, want.Run, "gate --read")
}
