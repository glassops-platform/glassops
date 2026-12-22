package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
)

// RollupSchema names the document glassops evidence rollup prints with --json.
const RollupSchema = "glassops.evidence-rollup/v1"

// maxPermitBytes caps the size of a file the rollup reads. A PERMIT is a few kilobytes, so a
// larger file is not one, and reading it whole would only cost memory.
const maxPermitBytes = 16 << 20

// ErrNoPermits means no file under the paths held a readable PERMIT.
var ErrNoPermits = errors.New("evidence: no readable PERMIT found")

// RollupOptions says what to read and which PERMITs to count.
type RollupOptions struct {
	// Paths are folders to walk or files to read.
	Paths []string
	// Since and Until bound issued_at: Since is inclusive and Until exclusive. A zero value
	// does not bound.
	Since, Until time.Time
	Now          func() time.Time
}

// Rollup counts what a set of PERMITs decided. It verifies no signature, and says so in
// SignaturesChecked, which is always false.
type Rollup struct {
	Schema            string                    `json:"schema"`
	Created           time.Time                 `json:"created"`
	SignaturesChecked bool                      `json:"signatures_checked"`
	Paths             []string                  `json:"paths"`
	Since             *time.Time                `json:"since,omitempty"`
	Until             *time.Time                `json:"until,omitempty"`
	FilesRead         int                       `json:"files_read"`
	Permits           int                       `json:"permits"`
	OutsideRange      int                       `json:"outside_range"`
	Duplicates        int                       `json:"duplicates"`
	FirstIssued       *time.Time                `json:"first_issued_at,omitempty"`
	LastIssued        *time.Time                `json:"last_issued_at,omitempty"`
	Decisions         DecisionCount             `json:"decisions"`
	ByKind            map[string]*DecisionCount `json:"by_kind"`
	ByTier            map[string]*DecisionCount `json:"by_tier"`
	Signing           map[string]int            `json:"signing"`
	Rules             []RuleCount               `json:"rules"`
	Agents            *AgentCount               `json:"agents,omitempty"`
	Conflicts         []Conflict                `json:"conflicts,omitempty"`
	Skipped           []Skipped                 `json:"skipped,omitempty"`
}

// DecisionCount counts allows and denies.
type DecisionCount struct {
	Allow int `json:"allow"`
	Deny  int `json:"deny"`
}

// RuleCount counts one rule's outcomes over the PERMITs that list it.
type RuleCount struct {
	Rule                string `json:"rule"`
	Permits             int    `json:"permits"`
	Pass                int    `json:"pass"`
	Fail                int    `json:"fail"`
	Skipped             int    `json:"skipped"`
	WaivedByConfig      int    `json:"waived_by_config"`
	SatisfiedByApproval int    `json:"satisfied_by_approval"`
	Other               int    `json:"other"`
	// References counts, for each decision reference, the PERMITs that list this rule under it.
	// A PERMIT with no reference for the rule adds nothing here.
	References map[string]int `json:"references,omitempty"`
}

// Conflict is a PERMIT id found in files whose bytes differ. The first file in path order is
// counted and the others are not.
type Conflict struct {
	ID      string   `json:"id"`
	Counted string   `json:"counted"`
	Others  []string `json:"others"`
}

// rollupPermit holds only what the rollup counts. It is decoded leniently, unlike a PERMIT
// that is verified, so a PERMIT from an older or newer GlassOps still counts.
type rollupPermit struct {
	Schema   string    `json:"schema"`
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Allow    *bool     `json:"allow"`
	IssuedAt time.Time `json:"issued_at"`
	Target   struct {
		Tier string `json:"tier"`
	} `json:"target"`
	Checks []struct {
		Rule     string `json:"rule"`
		Outcome  string `json:"outcome"`
		Decision string `json:"decision"`
	} `json:"checks"`
	Provenance *rollupProvenance `json:"provenance"`
	Signature  struct {
		Alg string `json:"alg"`
	} `json:"signature"`
}

// Names a key takes when the PERMIT leaves its field empty.
const (
	unknownTier = "unknown"
	noSigning   = "none"
)

// IsPermitName reports whether a file found in a folder is read as a PERMIT: permit.json,
// or a name ending in -permit.json as a release asset named <run>-permit.json has. The
// signed payload, permit.payload.json, is the same PERMIT again and does not match.
func IsPermitName(name string) bool {
	return name == PermitFile || strings.HasSuffix(name, "-"+PermitFile)
}

// RollUp reads every PERMIT under the paths and counts them. A path that does not exist or
// cannot be walked is an error. A file that cannot be read as a PERMIT is listed under
// Skipped. It returns ErrNoPermits, with the rollup, when no file held a readable PERMIT.
func RollUp(o RollupOptions) (*Rollup, error) {
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	files, err := permitFiles(o.Paths)
	if err != nil {
		return nil, err
	}
	r := &Rollup{
		Schema:  RollupSchema,
		Created: now().UTC(),
		Paths:   append([]string(nil), o.Paths...),
		ByKind:  map[string]*DecisionCount{},
		ByTier:  map[string]*DecisionCount{},
		Signing: map[string]int{},
		Rules:   []RuleCount{},
	}
	if !o.Since.IsZero() {
		s := o.Since.UTC()
		r.Since = &s
	}
	if !o.Until.IsZero() {
		u := o.Until.UTC()
		r.Until = &u
	}

	type seen struct {
		path string
		sum  [32]byte
	}
	byID := map[string]seen{}
	conflicts := map[string]*Conflict{}
	rules := map[string]*RuleCount{}
	agents := newAgentTally()
	for _, path := range files {
		data, p, reason := readRollupPermit(path)
		if reason != "" {
			r.Skipped = append(r.Skipped, Skipped{Name: path, Reason: reason})
			continue
		}
		r.FilesRead++
		sum := sha256.Sum256(data)
		if first, ok := byID[p.ID]; ok {
			if first.sum == sum {
				r.Duplicates++
				continue
			}
			c := conflicts[p.ID]
			if c == nil {
				c = &Conflict{ID: p.ID, Counted: first.path}
				conflicts[p.ID] = c
			}
			c.Others = append(c.Others, path)
			continue
		}
		byID[p.ID] = seen{path: path, sum: sum}

		issued := p.IssuedAt.UTC()
		if (!o.Since.IsZero() && issued.Before(o.Since)) || (!o.Until.IsZero() && !issued.Before(o.Until)) {
			r.OutsideRange++
			continue
		}
		r.count(p, issued, rules)
		agents.count(p)
	}
	r.Agents = agents.result()

	for _, rc := range rules {
		r.Rules = append(r.Rules, *rc)
	}
	sort.Slice(r.Rules, func(i, j int) bool { return r.Rules[i].Rule < r.Rules[j].Rule })
	for _, c := range conflicts {
		r.Conflicts = append(r.Conflicts, *c)
	}
	sort.Slice(r.Conflicts, func(i, j int) bool { return r.Conflicts[i].ID < r.Conflicts[j].ID })
	if r.FilesRead == 0 {
		return r, ErrNoPermits
	}
	return r, nil
}

// count adds one PERMIT in range to the totals.
func (r *Rollup) count(p *rollupPermit, issued time.Time, rules map[string]*RuleCount) {
	r.Permits++
	if r.FirstIssued == nil || issued.Before(*r.FirstIssued) {
		t := issued
		r.FirstIssued = &t
	}
	if r.LastIssued == nil || issued.After(*r.LastIssued) {
		t := issued
		r.LastIssued = &t
	}
	kind := p.Kind
	if kind == "" {
		kind = permit.KindDeploy
	}
	tier := p.Target.Tier
	if tier == "" {
		tier = unknownTier
	}
	for _, d := range []*DecisionCount{&r.Decisions, decisionEntry(r.ByKind, kind), decisionEntry(r.ByTier, tier)} {
		if *p.Allow {
			d.Allow++
		} else {
			d.Deny++
		}
	}
	alg := p.Signature.Alg
	if alg == "" {
		alg = noSigning
	}
	r.Signing[alg]++

	listed := map[string]bool{}
	type ruleRef struct{ rule, ref string }
	referenced := map[ruleRef]bool{}
	for _, c := range p.Checks {
		rc := rules[c.Rule]
		if rc == nil {
			rc = &RuleCount{Rule: c.Rule}
			rules[c.Rule] = rc
		}
		if !listed[c.Rule] {
			listed[c.Rule] = true
			rc.Permits++
		}
		if key := (ruleRef{c.Rule, c.Decision}); c.Decision != "" && !referenced[key] {
			referenced[key] = true
			if rc.References == nil {
				rc.References = map[string]int{}
			}
			rc.References[c.Decision]++
		}
		switch policy.Outcome(c.Outcome) {
		case policy.Pass:
			rc.Pass++
		case policy.Fail:
			rc.Fail++
		case policy.Skipped:
			rc.Skipped++
		case policy.WaivedByConfig:
			rc.WaivedByConfig++
		case policy.SatisfiedByApproval:
			rc.SatisfiedByApproval++
		default:
			rc.Other++
		}
	}
}

func decisionEntry(m map[string]*DecisionCount, key string) *DecisionCount {
	d := m[key]
	if d == nil {
		d = &DecisionCount{}
		m[key] = d
	}
	return d
}

// permitFiles lists the files to read, in path order with no file twice. A file named on the
// command line is read whatever its name. In a folder only PERMIT names are read, and .git is
// not entered.
func permitFiles(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, errors.New("evidence: name at least one folder or file")
	}
	found := map[string]bool{}
	var out []string
	add := func(p string) {
		key := p
		if abs, err := filepath.Abs(p); err == nil {
			key = abs
		}
		if !found[key] {
			found[key] = true
			out = append(out, p)
		}
	}
	for _, root := range paths {
		info, err := os.Stat(root)
		if err != nil {
			return nil, fmt.Errorf("evidence: %w", err)
		}
		if !info.IsDir() {
			add(root)
			continue
		}
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == ".git" && path != root {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() && IsPermitName(d.Name()) {
				add(path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("evidence: walking %s: %w", root, err)
		}
	}
	sort.Strings(out)
	return out, nil
}

// readRollupPermit reads one file. A file that is not a PERMIT returns the reason it was
// left out.
func readRollupPermit(path string) ([]byte, *rollupPermit, string) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, "cannot be read: " + err.Error()
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPermitBytes+1))
	if err != nil {
		return nil, nil, "cannot be read: " + err.Error()
	}
	if len(data) > maxPermitBytes {
		return nil, nil, "larger than 16 MiB, so not a PERMIT"
	}
	var p rollupPermit
	if err := json.Unmarshal(bytes.TrimSpace(data), &p); err != nil {
		return nil, nil, "not a PERMIT: " + err.Error()
	}
	switch {
	case p.Schema != permit.Schema:
		return nil, nil, fmt.Sprintf("not a PERMIT: schema is %q, want %q", p.Schema, permit.Schema)
	case p.ID == "":
		return nil, nil, "PERMIT has no id"
	case p.Allow == nil:
		return nil, nil, "PERMIT has no allow"
	case p.IssuedAt.IsZero():
		return nil, nil, "PERMIT has no issued_at"
	}
	return data, &p, ""
}

// WriteText prints the rollup for a person to read.
func (r *Rollup) WriteText(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	p := func(format string, a ...any) { fmt.Fprintf(tw, format, a...) }

	if r.Permits == 0 {
		p("evidence rollup: no PERMIT in range, from %d files read\n", r.FilesRead)
	} else {
		p("evidence rollup: %d PERMITs issued %s to %s, from %d files read\n", r.Permits,
			r.FirstIssued.Format(time.RFC3339), r.LastIssued.Format(time.RFC3339), r.FilesRead)
	}
	p("Signatures were not checked. Check one PERMIT with glassops permit verify, or with cosign for a Sigstore PERMIT.\n")
	if r.Since != nil || r.Until != nil {
		p("Range: issued from %s until before %s, %d PERMITs outside it\n", timeOr(r.Since, "the start"), timeOr(r.Until, "now"), r.OutsideRange)
	}
	if r.Duplicates > 0 {
		p("%d files held a PERMIT already read, byte for byte, and were counted once\n", r.Duplicates)
	}

	p("\nDecision\tallow\tdeny\n")
	p("  all\t%d\t%d\n", r.Decisions.Allow, r.Decisions.Deny)
	for _, k := range sortedKeys(r.ByKind) {
		p("  kind %s\t%d\t%d\n", k, r.ByKind[k].Allow, r.ByKind[k].Deny)
	}
	for _, k := range sortedKeys(r.ByTier) {
		p("  tier %s\t%d\t%d\n", k, r.ByTier[k].Allow, r.ByTier[k].Deny)
	}

	if len(r.Signing) > 0 {
		p("\nSigning\tPERMITs\n")
		algs := make([]string, 0, len(r.Signing))
		for a := range r.Signing {
			algs = append(algs, a)
		}
		sort.Strings(algs)
		for _, a := range algs {
			p("  %s\t%d\n", a, r.Signing[a])
		}
	}

	if len(r.Rules) > 0 {
		refs := false
		for _, rc := range r.Rules {
			refs = refs || len(rc.References) > 0
		}
		p("\nRule\tPERMITs\tpass\tfail\tskipped\twaived\tapproved\tother")
		if refs {
			p("\treference")
		}
		p("\n")
		for _, rc := range r.Rules {
			p("  %s\t%d\t%d\t%d\t%d\t%d\t%d\t%d", rc.Rule, rc.Permits, rc.Pass, rc.Fail, rc.Skipped,
				rc.WaivedByConfig, rc.SatisfiedByApproval, rc.Other)
			if refs {
				p("\t%s", referenceText(rc.References))
			}
			p("\n")
		}
	}

	r.Agents.writeText(p)

	if len(r.Conflicts) > 0 {
		p("\nPERMIT ids found in files that differ, counted once from the first file:\n")
		for _, c := range r.Conflicts {
			p("  %s: counted %s, not counted %s\n", c.ID, c.Counted, strings.Join(c.Others, ", "))
		}
	}
	if len(r.Skipped) > 0 {
		p("\nLeft out:\n")
		for _, s := range r.Skipped {
			p("  %s: %s\n", s.Name, s.Reason)
		}
	}
	return tw.Flush()
}

// referenceText lists a rule's references with the PERMITs under each, such as
// "ADR-044 (10), ADR-071 (5)", or "-" when it has none.
func referenceText(refs map[string]int) string {
	if len(refs) == 0 {
		return "-"
	}
	names := make([]string, 0, len(refs))
	for name := range refs {
		names = append(names, name)
	}
	sort.Strings(names)
	for i, name := range names {
		names[i] = fmt.Sprintf("%s (%d)", name, refs[name])
	}
	return strings.Join(names, ", ")
}

func timeOr(t *time.Time, none string) string {
	if t == nil {
		return none
	}
	return t.Format(time.RFC3339)
}

func sortedKeys(m map[string]*DecisionCount) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
