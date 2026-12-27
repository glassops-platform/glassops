package permit

import (
	"fmt"
	"slices"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
)

// KindOf returns the PERMIT's kind, with an empty kind read as KindDeploy.
func (p Permit) KindOf() string {
	if p.Kind == "" {
		return KindDeploy
	}
	return p.Kind
}

// refuseKind returns an ErrKind error unless p is of the wanted kind. The message names what the
// PERMIT is, so a refusal says why. It does not look at the signature, because refusing an
// unverified PERMIT is always safe.
func refuseKind(p Permit, want string) error {
	got := p.KindOf()
	if got == want {
		return nil
	}
	switch {
	case got == KindPolicy && want != KindPolicy:
		return fmt.Errorf("%w: this is a policy PERMIT, made by gate for a change that moves no metadata, and it can authorize only moving the deployed tag. It can never authorize a deploy of metadata, an operation or a read", ErrKind)
	case want == KindPolicy:
		return fmt.Errorf("%w: this is a %s PERMIT, and only a policy PERMIT, made by gate for a change that moves no metadata, can move the deployed tag", ErrKind, got)
	case got == KindOperations && want == KindDeploy:
		return fmt.Errorf("%w: this is an operations PERMIT, made by gate --ops, and it can never authorize a deploy or an exec step that carries its own run. Run gate for the deploy", ErrKind)
	case got == KindRead && want == KindDeploy:
		return fmt.Errorf("%w: this is a read PERMIT, made by gate --read, and it can never authorize a deploy or an exec step that carries its own run. Run gate for the deploy", ErrKind)
	case got == KindDeploy && want == KindOperations:
		return fmt.Errorf("%w: this is a deploy PERMIT, and it cannot authorize an operation. Run gate --ops for the operation", ErrKind)
	case got == KindRead && want == KindOperations:
		return fmt.Errorf("%w: this is a read PERMIT, made by gate --read, and it can authorize only a read operation. Run gate --ops for this operation", ErrKind)
	case got == KindDeploy && want == KindRead:
		return fmt.Errorf("%w: this is a deploy PERMIT, and it cannot authorize a read operation. Run gate --read for the operation", ErrKind)
	case got == KindOperations && want == KindRead:
		return fmt.Errorf("%w: this is an operations PERMIT, and it cannot authorize a read operation. Run gate --read for the operation", ErrKind)
	}
	return fmt.Errorf("%w: kind %q is not one this version knows", ErrKind, p.Kind)
}

// ForKind returns the config to sign or verify a PERMIT of the given kind with. For
// KindOperations it is a copy whose policy.permit takes the signing method, identity and issuer
// from policy.operations where those are set (see config.Policy.OperationsPermit). Operations
// can then require Sigstore while deploys keep HMAC, or the reverse, and a scheduled
// operations workflow can carry its own identity. For any other kind, or when
// policy.operations sets none of them, it returns cfg itself.
func ForKind(cfg *config.Config, kind string) *config.Config {
	if cfg == nil {
		return cfg
	}
	switch {
	case kind == KindOperations && cfg.Policy.OperationsSigningOverride():
		c := *cfg
		c.Policy.Permit = cfg.Policy.OperationsPermit()
		return &c
	case kind == KindRead && cfg.Policy.ReadsSigningOverride():
		// The identity and issuer come from policy.reads. The method stays policy.permit's,
		// and gate --read refuses any method but sigstore.
		c := *cfg
		c.Policy.Permit = cfg.Policy.ReadsPermit()
		return &c
	}
	return cfg
}

// ExpectOps is what an operations PERMIT must match to be honoured by an exec step.
type ExpectOps struct {
	// TargetName and TargetID name the target, with TargetID in the provider's canonical form
	// and CanonicalID applied to the PERMIT's Id, as for Expect.
	TargetName, TargetID string
	CanonicalID          func(string) string
	// Commit and ConfigSHA256 are the commit and config hash the step runs at.
	Commit, ConfigSHA256 string
	// Operation is the operation's name. The PERMIT must list it.
	Operation string
	// ExecCommandSHA256 is the digest of the operation's command: ExecCommandDigest of a string
	// run, or ArgvDigest of a list run resolved with the values the PERMIT records (see
	// ResolveOperation). The PERMIT must list it.
	ExecCommandSHA256 string
	// OperationConfig, when set, is the operation as the config declares it. The digest is then
	// worked out from it and the values the PERMIT records for the operation (see
	// ResolveOperation), and ExecCommandSHA256 is not used. Values that do not fit the
	// operation's params refuse the PERMIT.
	OperationConfig *config.Operation
	Now             time.Time
	// MaxTTL is the longest lifetime the PERMIT may have, which is policy.operations.ttl. Zero
	// means config.MaxOpsTTL.
	MaxTTL time.Duration
	// Run is the run the check happens in, or nil outside a GitHub Actions run. Unless AnyRun is
	// set, the PERMIT's run must be this one: a PERMIT bound to a run is refused in another run
	// or outside one, and a PERMIT bound to none is refused inside one.
	Run *Run
	// AnyRun skips the run check, for a check made after the fact outside the run, such as
	// permit verify on a laptop. An op step never sets it.
	AnyRun bool
}

// CheckRun returns an ErrMismatch error unless got, the run a PERMIT records, is want, the run
// the check happens in.
func CheckRun(got, want *Run) error { return checkRun(got, want, "gate --ops") }

// checkRun is CheckRun with the gate command its message names.
func checkRun(got, want *Run, gate string) error {
	switch {
	case got == nil && want == nil:
		return nil
	case got == nil:
		return fmt.Errorf("%w: the permit is bound to no run, and this step runs in %s. Run %s in this run", ErrMismatch, want, gate)
	case want == nil:
		return fmt.Errorf("%w: the permit was made in %s, and this step runs outside a GitHub Actions run", ErrMismatch, got)
	case *got != *want:
		return fmt.Errorf("%w: the permit was made in %s, and this step runs in %s. Run %s in this run", ErrMismatch, got, want, gate)
	}
	return nil
}

// VerifyOperations checks p's signature with s and that p, an operations PERMIT, allows the
// operation in want. It refuses a PERMIT of another kind first, then runs the checks every PERMIT
// shares (signature, allow, expiry, lifetime, target), then requires that the PERMIT binds no
// plan and no change set, and that its commit and config hash and the operation and its command
// match. The error wraps the matching sentinel, never any key material.
func VerifyOperations(p Permit, s Signer, want ExpectOps) error {
	if err := refuseKind(p, KindOperations); err != nil {
		return err
	}
	if p.Signature.Value == "" {
		return fmt.Errorf("%w: the permit is not signed", ErrSignature)
	}
	maxTTL := want.MaxTTL
	if maxTTL <= 0 {
		maxTTL = config.MaxOpsTTL
	}
	if err := verifyEnvelope(p, s, Expect{
		TargetName: want.TargetName, TargetID: want.TargetID, CanonicalID: want.CanonicalID,
		Now: want.Now, MaxTTL: maxTTL,
	}); err != nil {
		return err
	}
	if p.PlanSHA256 != "" || p.ChangeSetSHA256 != "" {
		return fmt.Errorf("%w: an operations permit binds no plan, and this one does", ErrMismatch)
	}
	if len(p.OpsPermits) > 0 {
		return fmt.Errorf("%w: an operations permit lists no other permits, and this one does", ErrMismatch)
	}
	if !want.AnyRun {
		if err := CheckRun(p.Run, want.Run); err != nil {
			return err
		}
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
	if want.OperationConfig != nil && want.OperationConfig.Read {
		return fmt.Errorf("%w: operation %q is a read operation, which no operations PERMIT can authorize. Run gate --read for it", ErrKind, want.Operation)
	}
	if want.Operation == "" || !slices.Contains(p.Operations, want.Operation) {
		return fmt.Errorf("%w: the permit was not issued for operation %q. Run gate --ops with it", ErrMismatch, want.Operation)
	}
	// The guard at gate logged in as the PERMIT's login, so the operation must run as that one.
	if want.OperationConfig != nil && p.Login != want.OperationConfig.Login {
		return fmt.Errorf("%w: the permit is for %s, and operation %q runs as %s. Run gate --ops again", ErrMismatch, loginName(p.Login), want.Operation, loginName(want.OperationConfig.Login))
	}
	digest := want.ExecCommandSHA256
	if want.OperationConfig != nil {
		cmd, err := ResolveOperation(*want.OperationConfig, p.OperationParams[want.Operation])
		if err != nil {
			return fmt.Errorf("%w: the values the permit records for operation %q do not fit it: %v. Run gate --ops again", ErrMismatch, want.Operation, err)
		}
		digest = cmd.Digest
	}
	if digest == "" || !slices.Contains(p.ExecCommandsSHA256, digest) {
		return fmt.Errorf("%w: the permit does not bind this operation's command. Run gate --ops again", ErrMismatch)
	}
	return nil
}

// loginName names a login for a message: login "x", or the default login.
func loginName(l string) string {
	if l == "" {
		return "the default login"
	}
	return fmt.Sprintf("login %q", l)
}

// RefuseNonDeploy returns an ErrKind error unless p is a deploy PERMIT. deploy and exec steps
// that carry their own run call it before anything else, so an operations PERMIT is refused
// by name before any login.
func RefuseNonDeploy(p Permit) error { return refuseKind(p, KindDeploy) }
