package cli

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
)

// opsPermitsRule is the check a deploy gate adds when it is given --ops-permit.
const opsPermitsRule = "ops_permits"

// linkOpsPermits reads and verifies each operations PERMIT given to a deploy gate with
// --ops-permit, and returns the references the deploy PERMIT lists. Each must be an allowing
// operations PERMIT for this commit and config, signed the way policy.operations says, not
// expired and not expiring before the deploy PERMIT, binding each operation it names, and, in a
// GitHub Actions run, made in this run. Any
// problem, a missing file included, fails the check, so the deploy PERMIT denies and nothing
// changes in production. That is the point: a run signs every PERMIT it needs before it changes
// anything, or it stops.
func (gr *gateRun) linkOpsPermits(c ci.CI, paths []string, commit, configSHA string, deployExpires time.Time) ([]permit.OpsPermitRef, policy.Result) {
	fail := func(format string, a ...any) ([]permit.OpsPermitRef, policy.Result) {
		return nil, policy.Result{Rule: opsPermitsRule, Outcome: policy.Fail, Detail: fmt.Sprintf(format, a...)}
	}
	verifier, err := permit.VerifierFor(permit.ForKind(gr.cfg, permit.KindOperations), permit.Keys{
		HMACKey: func() ([]byte, error) { return gateHMACKey(gr.app.Getenv(permit.KeyEnv)) },
		NewHMAC: gateSigner,
	})
	if err != nil {
		return fail("cannot verify operations PERMITs: %v", err)
	}
	here := currentRun(c)
	var refs []permit.OpsPermitRef
	for _, path := range paths {
		p, err := permit.Read(path)
		if err != nil {
			return fail("operations PERMIT %s: %s. Run gate --ops for it before this gate", path, strings.TrimSuffix(err.Error(), "."))
		}
		if p.KindOf() != permit.KindOperations {
			return fail("%s is a %s PERMIT, not an operations PERMIT", path, p.KindOf())
		}
		if len(p.Operations) == 0 {
			return fail("operations PERMIT %s lists no operation", path)
		}
		// The deploy may start at any time until its own PERMIT expires, and the operation runs
		// after it, so an operations PERMIT that expires first could leave the run half done.
		if p.ExpiresAt.Before(deployExpires) {
			return fail("operations PERMIT %s expires at %s, before the deploy PERMIT at %s, so the operation could not run after the deploy. Set policy.operations.ttl longer than policy.permit_ttl plus the deploy's length",
				p.ID, p.ExpiresAt.UTC().Format(time.RFC3339), deployExpires.UTC().Format(time.RFC3339))
		}
		if slices.ContainsFunc(refs, func(r permit.OpsPermitRef) bool { return r.ID == p.ID }) {
			return fail("operations PERMIT %s is given twice", p.ID)
		}
		for _, name := range p.Operations {
			op, ok := gr.cfg.Operations[name]
			if !ok {
				return fail("operations PERMIT %s names operation %s, which is not declared in glassops.yaml", p.ID, name)
			}
			t, err := gr.app.target(gr.cfg, op.Target)
			if err != nil {
				return fail("operations PERMIT %s: operation %s: %v", p.ID, name, err)
			}
			if err := permit.VerifyOperations(p, verifier, permit.ExpectOps{
				TargetName:      op.Target,
				TargetID:        gr.proj.provider.CanonicalID(t.ID),
				CanonicalID:     gr.proj.provider.CanonicalID,
				Commit:          commit,
				ConfigSHA256:    configSHA,
				Operation:       name,
				OperationConfig: &op,
				Now:             gr.app.Now(),
				MaxTTL:          gr.cfg.Policy.Operations.TTLDuration(),
				Run:             here,
				AnyRun:          here == nil,
			}); err != nil {
				return fail("operations PERMIT %s (%s): %v", p.ID, path, err)
			}
		}
		digest, err := permit.Digest(p)
		if err != nil {
			return fail("operations PERMIT %s: %v", p.ID, err)
		}
		refs = append(refs, permit.OpsPermitRef{ID: p.ID, Operations: p.Operations, SHA256: digest})
	}
	names := make([]string, 0, len(refs))
	for _, r := range refs {
		names = append(names, fmt.Sprintf("%s (%s)", r.ID, strings.Join(r.Operations, ", ")))
	}
	where := "in this run"
	if here == nil {
		where = "outside a GitHub Actions run, so the run was not checked"
	}
	return refs, policy.Result{Rule: opsPermitsRule, Outcome: policy.Pass,
		Detail: fmt.Sprintf("verified operations PERMITs %s for this commit and config, %s", strings.Join(names, ", "), where)}
}
