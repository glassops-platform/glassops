package cli

import (
	"fmt"

	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

// policyNoMetadata is the reason recorded for each rule a policy PERMIT does not run.
const policyNoMetadata = "a policy PERMIT carries no metadata"

// policyMoveCheck is the check gate adds to a policy PERMIT. It passes when the deployed tag's
// commit is an ancestor of the PERMIT's commit, and denies otherwise.
const policyMoveCheck = "policy.move"

// policyMoveSkipped names the rules that need a plan with metadata, and that a policy PERMIT
// records as skipped.
var policyMoveSkipped = []string{"plan_not_empty", "coverage_min", "destructive_needs_label", "analyzer_max_severity"}

// policyMoveApplies decides whether gate issues a policy PERMIT instead of a deploy PERMIT. All
// of it comes from the change set gate read and from git, never from the plan file's
// policy_only hint: the plan is empty with nothing destructive and no agent releases, the
// target is not ephemeral and has a deployed tag, the change touches policy files, and the
// policy at that tag judges it (policy.prior_policy is on). Anything else stays a deploy PERMIT,
// which plan_not_empty denies for an empty plan, as before.
func policyMoveApplies(cs providers.ChangeSet, ephemeral bool, hist policyHistory, prior *priorState) bool {
	return !ephemeral &&
		cs.Empty && len(cs.Destructive) == 0 && len(cs.Agents) == 0 &&
		hist.ok && hist.tagged && hist.touched &&
		prior != nil && prior.mode == priorEvaluated
}

// policyMoveRules is the rule list of a policy PERMIT: the rules that need a plan with
// metadata become skipped results, and every other rule runs as it does for a deploy.
func policyMoveRules(all []policy.Rule) []policy.Rule {
	out := make([]policy.Rule, 0, len(all))
	for _, r := range all {
		skip := false
		for _, n := range policyMoveSkipped {
			if r.Name() == n {
				skip = true
			}
		}
		if skip {
			out = append(out, opsSkip{r.Name(), policyNoMetadata})
			continue
		}
		out = append(out, r)
	}
	return out
}

// rules is the rule list gate runs for this PERMIT, in the current policy and in the prior view.
func (r *gateRun) rules() []policy.Rule {
	all := gateRules()
	if r.policyMove {
		return policyMoveRules(all)
	}
	return all
}

// policyMoveResult checks that the deployed tag's commit is an ancestor of the PERMIT's commit,
// so the move only goes forward in history. It denies when it is not, or when git cannot tell.
func (r *gateRun) policyMoveResult(dir, base, commit string) policy.Result {
	if ok, why := r.tagIsAncestor(dir, base, commit); !ok {
		return policy.Result{Rule: policyMoveCheck, Outcome: policy.Fail,
			Detail: fmt.Sprintf("the deployed tag's commit %s cannot move to %s%s", short(base), short(commit), why)}
	}
	return policy.Result{Rule: policyMoveCheck, Outcome: policy.Pass,
		Detail: fmt.Sprintf("the plan is empty and the change touches policy files, so deploy moves the tag from %s to %s and sends no metadata", short(base), short(commit))}
}

// permitKind is the kind of PERMIT gate makes for this run.
func (r *gateRun) permitKind() string {
	if r.policyMove {
		return permit.KindPolicy
	}
	return ""
}
