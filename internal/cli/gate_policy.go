package cli

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/gitref"
	"github.com/glassops-platform/glassops/internal/core/policy"
)

// historyCheck is the check gate adds when it could not read the change history and nothing
// needs it. It never denies.
const historyCheck = "policy.history"

// alwaysProtected are the paths, from the repository root, that count as policy whatever the
// config says. A workflow can change what a job runs, and CODEOWNERS decides who reviews.
var alwaysProtected = []string{".github/workflows", "CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"}

// gateRemoteTag asks the remote whether it holds the target's deployed tag. Tests replace it.
var gateRemoteTag = gitref.RemoteHasDeployedTag

// policyInput is what policyFacts needs from the gate run.
type policyInput struct {
	dir    string
	target string
	// commit is the commit the PERMIT binds, from the CI context.
	commit string
	// configRel is the config file's path from the project dir, or "" when it is outside it.
	configRel string
	ci        ci.CI
}

// policyHistory is what policyFacts learned from git, for the prior policy evaluation.
type policyHistory struct {
	// ok is true when the history was read and the change.policy_* facts were set.
	ok bool
	// tagged is true when the target has a deployed tag, and base is the commit it points at.
	tagged bool
	base   string
	// touched is the value of change.policy_touched.
	touched bool
	// prefix is the project dir below the repository root, with a trailing slash, or "".
	prefix string
	// configChanged is true when the config file is among the changed files.
	configChanged bool
	// tag is the config at the tag when policyFacts read it, with its file content.
	tag     *config.Config
	tagData string
	tagRead bool
	// tagUnparsed is true when the config at the tag does not parse and policy.prior_policy may
	// be on, so the prior evaluation reports it as evidence.policy.prior.
	tagUnparsed bool
}

// errTagConfigParse marks a config at the deployed tag that does not parse.
var errTagConfigParse = errors.New("the config at the deployed tag does not parse")

// policyNeedsHistory is true when the config needs the git history: policy.protected_paths or
// policy.prior_policy is set. Without it an unreadable history is a note, not a denial.
func policyNeedsHistory(cfg *config.Config) bool {
	return len(cfg.Policy.ProtectedPaths) > 0 || cfg.Policy.PriorPolicy
}

// policyFacts sets the change.policy_* facts for a deploy PERMIT on a non ephemeral target. It
// reads git itself and never the plan file, so a plan cannot hide a policy change. When it
// cannot read the history it sets no fact, and either denies with evidence.policy or notes
// policy.history as skipped, depending on whether the config needs the history.
func (r *gateRun) policyFacts(in policyInput) (hist policyHistory) {
	if in.commit == "" {
		// gate already denies, because the PERMIT cannot be bound to a commit.
		return
	}
	needed := policyNeedsHistory(r.cfg)
	cannot := func(err error) {
		if needed {
			r.evidenceFail("policy", fmt.Sprintf("cannot tell whether the deploy changes policy files: %v. policy.protected_paths or policy.prior_policy needs the git history, so gate denies. On GitHub fetch it with actions/checkout fetch-depth: 0 and fetch-tags: true", err))
			return
		}
		r.notes = append(r.notes, policy.Result{Rule: historyCheck, Outcome: policy.Skipped,
			Detail: fmt.Sprintf("the change.policy_* facts are not set: %v", err)})
	}
	git := func(dir string, args ...string) (string, error) {
		out, err := r.app.Run(dir, "git", args...)
		return strings.TrimSpace(string(out)), err
	}

	prefix, err := gitref.ShowPrefix(git, in.dir)
	if err != nil {
		cannot(err)
		return
	}
	hist.prefix = prefix
	current := protectedEntries(r.cfg, prefix, in.configRel, in.dir)

	base, tagged, err := gitref.LastDeployed(git, in.dir, in.target)
	if err != nil {
		cannot(err)
		return
	}
	hist.tagged, hist.base = tagged, base
	var touched []string
	if !tagged {
		if in.ci.Context().CI == "github" {
			has, err := gateRemoteTag(git, in.dir, gitref.DefaultRemote, in.target)
			switch {
			case err != nil:
				r.notes = append(r.notes, policy.Result{Rule: historyCheck, Outcome: policy.Skipped,
					Detail: fmt.Sprintf("warning: could not ask the remote for the deployed tag of %s: %v", in.target, err)})
			case has:
				tag, _ := gitref.DeployedTag(in.target)
				// This is always a broken checkout, whatever the config needs: plan would plan
				// the whole source, and a change that turns policy.prior_policy off would
				// escape the policy at the tag. So it denies even when nothing needs the history.
				r.evidenceFail("policy", fmt.Sprintf("the remote has the tag %s and this checkout does not, so gate cannot read the deployed state and denies. Fetch tags, with actions/checkout fetch-depth: 0 and fetch-tags: true", tag))
				return hist
			}
		}
		// With no tag there is no earlier policy and nobody has reviewed this one against
		// anything, so the first deploy counts as touched and lists the protected files.
		all, err := gitref.FilesAt(git, in.dir, in.commit)
		if err != nil {
			cannot(err)
			return
		}
		touched = matchProtected(current, all)
	} else {
		changed, err := gitref.ChangedFiles(git, in.dir, base, in.commit)
		if err != nil {
			cannot(err)
			return
		}
		entries := current
		// Removing a Rego file or a protected path from the config is itself a touch, so the
		// config at the tag counts too. It only differs when the config file changed.
		if in.configRel != "" && slices.Contains(changed, path.Join(prefix, in.configRel)) {
			hist.configChanged = true
			prior, data, err := r.tagConfig(git, in.dir, base, prefix, in.configRel)
			switch {
			case errors.Is(err, errTagConfigParse) && (r.cfg.Policy.PriorPolicy || tagTurnsPriorOn(data)):
				// The policy at the tag may judge this deploy, so the prior evaluation reports
				// the config it cannot read and denies. The touched files come from the
				// current config.
				hist.tagUnparsed = true
			case err != nil:
				cannot(err)
				return
			default:
				hist.tag, hist.tagData, hist.tagRead = prior, data, true
				if prior != nil {
					entries = append(slices.Clone(current), protectedEntries(prior, prefix, in.configRel, in.dir)...)
				}
			}
		}
		touched = matchProtected(entries, changed)
		r.doc.Set(facts.ChangePolicyBase, base)
	}

	slices.Sort(touched)
	count := len(touched)
	if len(touched) > facts.PolicyTouchedCap {
		touched = touched[:facts.PolicyTouchedCap]
	}
	if touched == nil {
		touched = []string{}
	}
	hist.ok, hist.touched = true, count > 0 || !tagged
	r.doc.Set(facts.ChangePolicyTouched, hist.touched)
	r.doc.Set(facts.ChangePolicyTouchedFiles, touched)
	r.doc.Set(facts.ChangePolicyTouchedCount, count)
	return hist
}

// tagConfig reads and parses the config file at the commit the deployed tag points at, see
// readTagConfig. It is nil when the tag has no such file.
func (r *gateRun) tagConfig(git func(string, ...string) (string, error), dir, base, prefix, configRel string) (*config.Config, string, error) {
	data, _, found, err := readTagConfig(git, dir, base, prefix, configRel)
	if err != nil {
		return nil, "", err
	}
	if !found {
		return nil, "", nil
	}
	cfg, err := config.Parse([]byte(data))
	if err != nil {
		return nil, data, fmt.Errorf("%w: %w", errTagConfigParse, err)
	}
	return cfg, data, nil
}

// protectedEntries returns the protected path entries of cfg as paths from the repository
// root: the config file, the Rego files, the workflows, the CODEOWNERS files and
// policy.protected_paths. prefix is the project dir below the repository root, with a trailing
// slash, or "". A path that leaves the repository is dropped.
func protectedEntries(cfg *config.Config, prefix, configRel, projectDir string) []string {
	out := slices.Clone(alwaysProtected)
	add := func(rel string) {
		if rel == "" {
			return
		}
		p := path.Clean(path.Join(prefix, rel))
		if p == "." || p == ".." || strings.HasPrefix(p, "../") {
			return
		}
		out = append(out, p)
	}
	add(configRel)
	for _, f := range cfg.Policy.Rego.Files {
		if filepath.IsAbs(f) {
			rel, err := filepath.Rel(projectDir, f)
			if err != nil {
				continue
			}
			f = filepath.ToSlash(rel)
		}
		add(f)
	}
	for _, e := range cfg.Policy.ProtectedPaths {
		add(e)
	}
	return out
}

// matchProtected returns the files that match any entry.
func matchProtected(entries, files []string) []string {
	var out []string
	for _, f := range files {
		for _, e := range entries {
			if policy.MatchProtected(e, f) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// configRelPath returns loaded's config file as a slash path from the project dir, or "" when
// it lies outside that dir. With no file the default name is returned.
func configRelPath(dir, file string) string {
	if file == "" {
		return config.FileName
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return ""
	}
	base, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") {
		return ""
	}
	return filepath.ToSlash(rel)
}
