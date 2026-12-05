package config

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ReadOnly marks a named login as read only and lists what the login may have beyond reading
// records. gate --read proves it from the target, so a login that can write, or can run code
// that is not listed here, is refused. Every list is empty by default.
type ReadOnly struct {
	// Inspector names another login on the same target that can read the setup data about this
	// login's user: its permission sets, the objects and system permissions they grant and the
	// Apex classes it can run. A read login is often an integration user that cannot read any
	// of that about itself, so a second login with View Setup does the reading. GlassOps runs
	// only its own queries as the inspector, and no operation or step may use it. It also reads
	// the API requests left. It is required.
	Inspector string `yaml:"inspector,omitempty" json:"inspector,omitempty"`
	// Apex, Flows and Pages are the executable code the login may run: the Apex classes, Flows
	// and pages its profile and permission sets give it. Apex runs in system mode, so a class
	// can write even when the login has no write permission, and each one the login can run must
	// be named here. The PERMIT records the SHA-256 of each body.
	Apex  []string `yaml:"apex,omitempty" json:"apex,omitempty"`
	Flows []string `yaml:"flows,omitempty" json:"flows,omitempty"`
	Pages []string `yaml:"pages,omitempty" json:"pages,omitempty"`
	// AllowWrite lists the objects the login may be able to create, edit or delete anyway.
	AllowWrite []string `yaml:"allow_write,omitempty" json:"allow_write,omitempty"`
}

// ReadsPolicy is policy.reads, the settings for a read PERMIT. Reads are always signed with
// Sigstore, so the signing method is policy.permit's and has no setting here.
type ReadsPolicy struct {
	// TTL is how long a read PERMIT stays valid, as a Go duration. Use TTLDuration to read it
	// with the default applied.
	TTL string `yaml:"ttl,omitempty" json:"ttl,omitempty"`
	// Identity and Issuer are the certificate identity and OIDC issuer a read PERMIT must
	// carry. Each empty one means the value under policy.permit. The workflow that reads is
	// usually not the deploy workflow.
	Identity string `yaml:"identity,omitempty" json:"identity,omitempty"`
	Issuer   string `yaml:"issuer,omitempty" json:"issuer,omitempty"`
	// ForkLabel is the label a maintainer puts on a pull request from a fork before a read is
	// made for it. Use Label to read it with the default applied.
	ForkLabel string `yaml:"fork_label,omitempty" json:"fork_label,omitempty"`
}

// Defaults and bounds for policy.reads.
const (
	// DefaultReadsTTL is the lifetime of a read PERMIT when policy.reads.ttl is not set.
	DefaultReadsTTL = 10 * time.Minute
	// MinReadsTTL and MaxReadsTTL bound policy.reads.ttl.
	MinReadsTTL = 1 * time.Minute
	MaxReadsTTL = 24 * time.Hour
	// DefaultForkLabel is the label a fork pull request needs when policy.reads.fork_label is
	// not set.
	DefaultForkLabel = "glassops:read"
)

// TTLDuration returns the lifetime of a read PERMIT: ttl, or DefaultReadsTTL. An unparsable
// value gives the default, and Check rejects one, so a loaded config never has it.
func (r ReadsPolicy) TTLDuration() time.Duration {
	if r.TTL == "" {
		return DefaultReadsTTL
	}
	d, err := time.ParseDuration(r.TTL)
	if err != nil {
		return DefaultReadsTTL
	}
	return d
}

// Label returns ForkLabel, or DefaultForkLabel.
func (r ReadsPolicy) Label() string {
	if r.ForkLabel == "" {
		return DefaultForkLabel
	}
	return r.ForkLabel
}

// ReadsPermit returns the signing settings for a read PERMIT: policy.permit with the identity
// and issuer from policy.reads where those are set. The signing method and the repository
// always come from policy.permit.
func (p Policy) ReadsPermit() PermitSigning {
	s := p.Permit
	if p.Reads.Identity != "" {
		s.Identity = p.Reads.Identity
	}
	if p.Reads.Issuer != "" {
		s.Issuer = p.Reads.Issuer
	}
	return s
}

// ReadsSigningOverride reports whether policy.reads sets an identity or an issuer, so a read
// PERMIT is signed or checked with settings that differ from policy.permit.
func (p Policy) ReadsSigningOverride() bool {
	return p.Reads.Identity != "" || p.Reads.Issuer != ""
}

// HasReadOperations reports whether any operation is a read operation.
func (c *Config) HasReadOperations() bool {
	for _, op := range c.Operations {
		if op.Read {
			return true
		}
	}
	return false
}

// LoginReadOnly returns the read_only block of the named login. ok is false for the default
// login, which is never read only, and for a login without the block.
func (t Target) LoginReadOnly(name string) (*ReadOnly, bool) {
	if name == "" {
		return nil, false
	}
	a, ok := t.Logins[name]
	if !ok || a.ReadOnly == nil {
		return nil, false
	}
	return a.ReadOnly, true
}

// ReserveFor returns the reserve that applies to the login: the login's own, else the
// target's, else nil.
func (t Target) ReserveFor(login string) *Reserve {
	if a, ok := t.Logins[login]; ok && login != "" && a.Reserve != nil {
		return a.Reserve
	}
	return t.Reserve
}

// codeNamePattern is what a class, flow, page or object name in read_only holds: an API name,
// with an optional namespace prefix.
var codeNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// checkReadOperation applies the rules for an operation with read: true. where is its path.
func checkReadOperation(where string, op Operation, t Target) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	switch {
	case op.Login == "":
		add("%s.read: a read operation needs a login, because the default login is never read only. Name a login that has read_only", where)
	default:
		if _, ok := t.LoginReadOnly(op.Login); !ok {
			if _, has := t.Logins[op.Login]; has {
				add("%s.login: login %q has no read_only block, so it is not proven read only. Add read_only to targets.%s.logins.%s", where, op.Login, op.Target, op.Login)
			}
			// A login the target does not define is reported by the login check.
		}
	}
	if !op.IsList() {
		add("%s.run: a read operation's run must be a list, such as [node, read.mjs, \"{reads}\"], so no shell reads a value", where)
	}
	if op.Writes {
		add("%s.writes: a read operation cannot write", where)
	}
	return problems
}

// checkNames checks one read_only list.
func checkNames(where string, names []string) []string {
	var problems []string
	seen := map[string]bool{}
	for i, n := range names {
		switch {
		case !codeNamePattern.MatchString(n):
			problems = append(problems, fmt.Sprintf("%s[%d]: %q is not an API name: letters, digits and _, starting with a letter", where, i, n))
		case seen[n]:
			problems = append(problems, fmt.Sprintf("%s[%d]: %q is listed twice", where, i, n))
		}
		seen[n] = true
	}
	return problems
}

// checkReads applies the rules for read_only and reserve on targets and logins, and for
// policy.reads.
func checkReads(c *Config) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, name := range sortedKeys(c.Targets) {
		t := c.Targets[name]
		if t.Reserve != nil {
			if p := t.Reserve.Problem(); p != "" {
				add("targets.%s.reserve.%s", name, p)
			}
		}
		if t.Auth.ReadOnly != nil {
			add("targets.%s.auth.read_only: the default login is never read only. Put read_only on a named login under targets.%s.logins", name, name)
		}
		if t.Auth.Reserve != nil {
			add("targets.%s.auth.reserve: set reserve on the target, or on a named login", name)
		}
		for _, ln := range t.LoginNames() {
			a := t.Logins[ln]
			where := fmt.Sprintf("targets.%s.logins.%s", name, ln)
			if a.Reserve != nil {
				if p := a.Reserve.Problem(); p != "" {
					add("%s.reserve.%s", where, p)
				}
			}
			if ro := a.ReadOnly; ro != nil {
				switch {
				case ro.Inspector == "":
					add("%s.read_only.inspector: a read-only login needs an inspector, another login on this target that can read the setup data about it", where)
				case ro.Inspector == ln:
					add("%s.read_only.inspector: a login cannot inspect itself, because the user it checks cannot be trusted to report on itself", where)
				default:
					in, ok := t.Logins[ro.Inspector]
					switch {
					case !ok:
						add("%s.read_only.inspector: %q is not a login on target %s", where, ro.Inspector, name)
					case in.ReadOnly != nil:
						add("%s.read_only.inspector: %q is itself read_only. The inspector is a login that can read setup data, not a read login", where, ro.Inspector)
					}
				}
				problems = append(problems, checkNames(where+".read_only.apex", ro.Apex)...)
				problems = append(problems, checkNames(where+".read_only.flows", ro.Flows)...)
				problems = append(problems, checkNames(where+".read_only.pages", ro.Pages)...)
				problems = append(problems, checkNames(where+".read_only.allow_write", ro.AllowWrite)...)
			}
		}
	}

	// An inspector login only reads setup data for GlassOps. Nothing else may log in with it,
	// so a command never holds the credential that can read the proof it is judged by.
	inspectors := map[string]map[string]bool{}
	for tn, t := range c.Targets {
		for _, a := range t.Logins {
			if a.ReadOnly != nil && a.ReadOnly.Inspector != "" {
				if inspectors[tn] == nil {
					inspectors[tn] = map[string]bool{}
				}
				inspectors[tn][a.ReadOnly.Inspector] = true
			}
		}
	}
	for _, name := range sortedKeys(c.Operations) {
		if op := c.Operations[name]; op.Login != "" && inspectors[op.Target][op.Login] {
			add("operations.%s.login: %q is an inspector login, which only GlassOps' own queries may use", name, op.Login)
		}
	}
	for _, pn := range sortedKeys(c.Pipelines) {
		for i, s := range c.Pipelines[pn] {
			if s.Login != "" && inspectors[s.Target][s.Login] {
				add("pipelines.%s[%d].login: %q is an inspector login, which only GlassOps' own queries may use", pn, i, s.Login)
			}
		}
	}

	r := c.Policy.Reads
	if r.TTL != "" {
		d, err := time.ParseDuration(r.TTL)
		switch {
		case err != nil:
			add("policy.reads.ttl: %q is not a duration, such as 10m or 1h", r.TTL)
		case d < MinReadsTTL || d > MaxReadsTTL:
			add("policy.reads.ttl: %s is outside %s to %s", r.TTL, MinReadsTTL, MaxReadsTTL)
		}
	}
	if strings.ContainsAny(r.ForkLabel, "\r\n") {
		add("policy.reads.fork_label: a label is one line")
	}
	if c.Policy.Permit.Method() != SigningSigstore && (r.Identity != "" || r.Issuer != "") {
		add("policy.reads: identity and issuer apply only to sigstore. Set policy.permit.signing: sigstore or remove them")
	}
	return problems
}
