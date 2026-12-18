package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/gitref"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/internal/providers"
	"gopkg.in/yaml.v3"
)

// The values of the gate.prior_policy fact.
const (
	priorOff         = "off"
	priorNone        = "none"
	priorNotNeeded   = "not_needed"
	priorEvaluated   = "evaluated"
	priorUnavailable = "unavailable"
)

// Fact names gate sets for the prior policy evaluation.
const (
	factPriorPolicy       = "gate.prior_policy"
	factPriorCommit       = "gate.prior_policy_commit"
	factPriorConfigSHA256 = "gate.prior_policy_config_sha256"
)

// priorCheck is the one passing check that folds the prior results that did not deny.
const priorCheck = "policy.prior"

// priorState is what gate knows about the prior policy evaluation of one deploy PERMIT.
type priorState struct {
	mode string
	// commit is the commit the deployed tag pointed at, and configSHA the sha256 of the config
	// file read there. Either is "" when not known.
	commit    string
	configSHA string
	// view is the prior view, set when mode is evaluated.
	view *config.Config
	// dir is the temporary directory that holds the Rego files read at the tag.
	dir        string
	regoDigest string
}

// cleanup removes the temporary directory. It is safe on a nil state.
func (p *priorState) cleanup() {
	if p != nil && p.dir != "" {
		_ = os.RemoveAll(p.dir)
		p.dir = ""
	}
}

// record puts the prior policy facts into the gate result. Nothing is recorded for a nil state.
func (p *priorState) record(res *run.Result) {
	if p == nil {
		return
	}
	res.Facts[factPriorPolicy] = p.mode
	if p.commit != "" {
		res.Facts[factPriorCommit] = p.commit
	}
	if p.configSHA != "" {
		res.Facts[factPriorConfigSHA256] = p.configSHA
	}
}

// publish sets the facts in the facts document, which Rego reads.
func (p *priorState) publish(doc *facts.Document) {
	doc.Set(factPriorPolicy, p.mode)
	if p.commit != "" {
		doc.Set(factPriorCommit, p.commit)
	}
	if p.configSHA != "" {
		doc.Set(factPriorConfigSHA256, p.configSHA)
	}
}

// preparePrior decides whether the policy at the deployed tag judges this deploy, and when it
// does it reads that policy and prepares it, before the facts are written. It sets the
// gate.prior_policy facts and gateRun.priorView, and returns the state. The caller must call
// cleanup on it. It reads files at the tag by the commit recorded in change.policy_base, never
// by tag name.
func (r *gateRun) preparePrior(in policyInput, hist policyHistory) *priorState {
	st := &priorState{mode: priorOff}
	defer func() { st.publish(r.doc) }()
	cur := r.cfg.Policy.PriorPolicy
	if !hist.ok {
		// policyFacts already denied with evidence.policy when the history was needed.
		if cur {
			st.mode = priorUnavailable
			if hist.base != "" {
				st.commit = hist.base
			}
		}
		return st
	}
	if !hist.tagged {
		if cur {
			st.mode = priorNone
		}
		return st
	}
	if !hist.touched {
		if cur {
			st.mode = priorNotNeeded
		}
		return st
	}
	// The change touches the policy. The tag's config only differs from the current one when
	// the config file is among the changed files, so it is read only then or when the current
	// config turns prior_policy on. A tag config that does not parse and may turn it on counts
	// as on, so it is read again below and denies.
	// A config file that the tag does not hold, at its path or as glassops.yaml, was moved, so
	// gate cannot tell which policy the tag was deployed with. That counts as on and denies below.
	tagOn := hist.configChanged && (hist.tagUnparsed || (hist.tagRead && (hist.tag == nil || hist.tag.Policy.PriorPolicy)))
	if !cur && !tagOn {
		return st
	}
	st.mode = priorUnavailable
	st.commit = hist.base
	fail := func(format string, a ...any) *priorState {
		r.evidenceFail("policy.prior", fmt.Sprintf(format, a...))
		return st
	}
	if in.configRel == "" {
		return fail("the config file is outside the project dir, so its copy at the deployed tag %s cannot be read", short(hist.base))
	}
	// A raw runner: the file content must not be trimmed, because its sha256 is recorded.
	git := func(dir string, args ...string) (string, error) {
		out, err := r.app.Run(dir, "git", args...)
		return string(out), err
	}
	data, _, found, err := readTagConfig(git, in.dir, hist.base, hist.prefix, in.configRel)
	if err != nil {
		return fail("cannot read the config at the deployed tag %s: %v", short(hist.base), err)
	}
	var tag *config.Config
	if found {
		// Hashed as the PERMIT's config_sha256 is, so the value matches the PERMIT of the deploy
		// that moved the tag.
		st.configSHA = (&config.Loaded{Raw: []byte(data)}).SHA256()
		tag, err = config.Parse([]byte(data))
		if err != nil {
			return fail("the config at the deployed tag %s does not parse, so its policy cannot judge this deploy: %v", short(hist.base), err)
		}
	} else if hist.configChanged {
		// The change adds the config file at a path the tag does not have, and the tag has no
		// glassops.yaml either, so the config the tag was deployed with is somewhere gate
		// cannot see.
		return fail("the change adds the config file %s, and the deployed tag %s holds neither it nor %s, so gate cannot tell which policy the last deploy ran under. Keep the config file at its path, or have an admin move the tag", path.Join(hist.prefix, in.configRel), short(hist.base), path.Join(hist.prefix, config.FileName))
	} else {
		// A missing file means the defaults, as config.Load treats a missing file.
		tag = config.Default(r.cfg.Provider)
	}
	if !cur && !tag.Policy.PriorPolicy {
		// Neither config turns it on.
		st.mode, st.commit, st.configSHA = priorOff, "", ""
		return st
	}

	// Write the Rego files of the tag's config to a fresh directory with the same layout.
	var regoDir string
	if files := tag.Policy.Rego.Files; len(files) > 0 {
		dir, err := os.MkdirTemp("", "glassops-prior-rego-*")
		if err != nil {
			return fail("cannot make a directory for the Rego files of the deployed tag: %v", err)
		}
		st.dir = dir
		// On a runner whose file system ignores case, two entries that differ only in case
		// would be written to one file, and one file's rules would be lost.
		written := map[string]string{}
		for _, f := range files {
			clean := path.Clean(filepath.ToSlash(f))
			if filepath.IsAbs(f) || path.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
				return failCleanup(st, fail, "policy.rego.files %q at the deployed tag is absolute or leaves the project dir, so it cannot be read from git", f)
			}
			if other, ok := written[strings.ToLower(clean)]; ok && other != clean {
				return failCleanup(st, fail, "policy.rego.files %q and %q at the deployed tag differ only in case, so they cannot both be written on every runner", other, f)
			}
			written[strings.ToLower(clean)] = clean
			body, ok, err := gitref.ReadAt(git, in.dir, hist.base, path.Join(hist.prefix, clean))
			if err != nil {
				return failCleanup(st, fail, "cannot read policy.rego file %q at the deployed tag %s: %v", f, short(hist.base), err)
			}
			if !ok {
				return failCleanup(st, fail, "policy.rego file %q is listed in the config at the deployed tag %s and is missing there", f, short(hist.base))
			}
			dst := filepath.Join(dir, filepath.FromSlash(clean))
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return failCleanup(st, fail, "cannot write policy.rego file %q of the deployed tag: %v", f, err)
			}
			if err := os.WriteFile(dst, []byte(body), 0o600); err != nil {
				return failCleanup(st, fail, "cannot write policy.rego file %q of the deployed tag: %v", f, err)
			}
		}
		regoDir = dir
		digest, err := policy.RegoDigest(dir, files)
		if err != nil {
			return failCleanup(st, fail, "cannot read the Rego files of the deployed tag: %v", err)
		}
		st.regoDigest = digest
	}

	st.view = priorView(tag)
	if regoDir != "" {
		rememberProjectDir(st.view, regoDir)
	}
	st.mode = priorEvaluated
	r.priorView = st.view
	return st
}

// failCleanup records the failure and removes the temporary directory.
func failCleanup(st *priorState, fail func(string, ...any) *priorState, format string, a ...any) *priorState {
	st.cleanup()
	return fail(format, a...)
}

// priorView is the config the prior evaluation reads: the whole policy block of the config at
// the tag, and the two settings outside it that rules read, analyze.max_severity and
// test.coverage.org_min. Targets, tools, pipelines and operations come from the change only.
func priorView(tag *config.Config) *config.Config {
	v := &config.Config{Version: tag.Version, Provider: tag.Provider, Policy: tag.Policy}
	v.Analyze.MaxSeverity = tag.Analyze.MaxSeverity
	v.Test.Coverage.OrgMin = tag.Test.Coverage.OrgMin
	return v
}

// evalPrior runs the rules of the prior view over the facts. A denying result goes into the
// checks as prior.<rule>. Every other result folds into one passing policy.prior check. An
// evaluator error is returned, and the caller denies and exits 2.
func (r *gateRun) evalPrior(ctx context.Context, st *priorState, dir, commit string, t providers.Target, cs providers.ChangeSet, now time.Time) (allow bool, checks []policy.Result, err error) {
	rules := gateRules()
	ok, results, err := policy.EvaluateAll(ctx, policy.Evaluators(rules, st.view), policy.Input{Facts: r.doc, Config: st.view, Now: now})
	allow = ok
	results = append(results, r.validatePassedFor(st.view, t, cs))

	short8 := short(st.commit)
	ran := 0
	for _, res := range results {
		if res.Outcome == policy.Skipped {
			continue
		}
		ran++
		if !res.Outcome.Denies() {
			continue
		}
		allow = false
		res.Rule = "prior." + res.Rule
		res.Detail = fmt.Sprintf("the policy at the deployed tag %s denies this deploy: %s", short8, res.Detail)
		checks = append(checks, res)
	}
	detail := fmt.Sprintf("the policy at the deployed tag %s (config sha256 %s", short8, shortHex(st.configSHA))
	if st.regoDigest != "" {
		detail += ", rego " + st.regoDigest
	}
	detail += fmt.Sprintf("), %d rules ran", ran)
	if ok, ancestor := r.tagIsAncestor(dir, st.commit, commit); !ok {
		detail += ancestor
	}
	checks = append(checks, policy.Result{Rule: priorCheck, Outcome: policy.Pass, Detail: detail})
	return allow, checks, err
}

// shortHex is the first 12 hex characters of a digest, or "none" when there is no digest, which
// is the case for a config file missing at the tag.
func shortHex(s string) string {
	if s == "" {
		return "none, the file is missing at the tag"
	}
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// tagIsAncestor asks git whether the tag's commit is an ancestor of the deploy commit. It
// returns true, "" when it is, and false with a sentence for the check detail when it is not or
// git could not tell.
func (r *gateRun) tagIsAncestor(dir, base, commit string) (bool, string) {
	_, err := r.app.Run(dir, "git", "merge-base", "--is-ancestor", base, commit)
	if err == nil {
		return true, ""
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, ". The tag's commit is not an ancestor of this commit"
	}
	return false, fmt.Sprintf(". git could not tell whether the tag's commit is an ancestor of this commit: %v", err)
}

// priorExpiry caps expires at the prior view's PERMIT TTL, window end and next blackout, as the
// current config's are. capped and blackout say which cap is in force after the call.
func priorExpiry(view *config.Config, tier string, now, expires time.Time, capped, blackout bool) (time.Time, bool, bool) {
	if ttl := now.Add(view.Policy.TTL()); ttl.Before(expires) {
		expires, capped, blackout = ttl, false, false
	}
	if end, inside, err := policy.WindowEnd(view, tier, now); err == nil && inside && end.Before(expires) {
		expires, capped, blackout = end.UTC(), true, false
	}
	if start, ok := policy.BlackoutStart(view, tier, now); ok && start.Before(expires) {
		expires, capped, blackout = start.UTC(), false, true
	}
	return expires, capped, blackout
}

// readTagConfig reads the config file at the deployed tag's commit. It reads it at the current
// config's path and, when that file is missing there, the default glassops.yaml of the project
// dir, so a change that moves the config to another path is still judged by the config the tag
// was deployed with. found is false when neither exists. readPath is the file read.
func readTagConfig(git func(string, ...string) (string, error), dir, base, prefix, configRel string) (data, readPath string, found bool, err error) {
	readPath = path.Join(prefix, configRel)
	data, found, err = gitref.ReadAt(git, dir, base, readPath)
	if err != nil || found || configRel == config.FileName {
		return data, readPath, found, err
	}
	readPath = path.Join(prefix, config.FileName)
	data, found, err = gitref.ReadAt(git, dir, base, readPath)
	return data, readPath, found, err
}

// tagTurnsPriorOn reads only policy.prior_policy from a config that does not parse under this
// binary, for example because it holds a key this binary does not know. It is true when the
// key is true, and also when not even that can be read, so an unreadable config fails closed.
func tagTurnsPriorOn(data string) bool {
	var v struct {
		Policy struct {
			PriorPolicy *bool `yaml:"prior_policy"`
		} `yaml:"policy"`
	}
	if err := yaml.Unmarshal([]byte(data), &v); err != nil {
		return true
	}
	return v.Policy.PriorPolicy != nil && *v.Policy.PriorPolicy
}

// approvalLabels returns the separation of duties approval labels and the destructive change
// labels of the current config and, when set, the prior view, each without repeats.
func (r *gateRun) approvalLabels() (sod, destructive []string) {
	add := func(list []string, l string) []string {
		if l != "" && !slices.Contains(list, l) {
			return append(list, l)
		}
		return list
	}
	for _, cfg := range []*config.Config{r.cfg, r.priorView} {
		if cfg == nil {
			continue
		}
		rules := cfg.Policy.Rules
		if s := rules.SeparationOfDuties; s != nil && s.Approval != nil {
			sod = add(sod, s.Approval.Label)
		}
		destructive = add(destructive, destructiveLabel(rules.DestructiveNeedsLabel))
	}
	return sod, destructive
}
