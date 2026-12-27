package config

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Operation is a named command for a long lived target that is not part of a deploy, such as
// a heartbeat query or a cache refresh. It is declared under operations in glassops.yaml, so
// config_sha256 binds it. gate --ops issues the PERMIT for it, and an exec step names it with op.
type Operation struct {
	// Target is the name of a target under targets. An operation never runs on a name that is
	// only under environments.
	Target string `yaml:"target" json:"target"`
	// Run is the shell command, as an exec step's run is, when run is written as a string. It
	// is empty when run is a list.
	Run string `yaml:"-" json:"run,omitempty"`
	// Argv is run written as a list: the program and its arguments, run with no shell. An
	// element may hold {name} placeholders for Params. It is nil when run is a string.
	Argv []string `yaml:"-" json:"argv,omitempty"`
	// Params are the values a list run takes, each with its limits. gate --ops binds the values
	// in the PERMIT.
	Params map[string]Param `yaml:"params,omitempty" json:"params,omitempty"`
	// Login names one of the target's logins. Empty means the target's default auth.
	Login string `yaml:"login,omitempty" json:"login,omitempty"`
	// Writes says the command may change records. It is evidence only, because GlassOps cannot
	// see what a command does to the org.
	Writes bool `yaml:"writes,omitempty" json:"writes,omitempty"`
	// Read marks a read operation. It runs only under a read PERMIT, made by gate --read, and
	// never under an operations PERMIT. It must name a login that is read only, and its run
	// must be a list.
	Read bool `yaml:"read,omitempty" json:"read,omitempty"`
	// ScheduleOK says the operation may run with no person approving at run time. The reviewed
	// config on the default branch is its approval. A read operation needs it for a read for the
	// default branch (gate --read --default-branch), and not for one for a pull request.
	ScheduleOK bool `yaml:"schedule_ok,omitempty" json:"schedule_ok,omitempty"`
}

// UnmarshalYAML reads run as a string or as a list of strings. The schema has already
// checked its type.
func (o *Operation) UnmarshalYAML(n *yaml.Node) error {
	type plain Operation
	var aux struct {
		plain `yaml:",inline"`
		Run   yaml.Node `yaml:"run"`
	}
	if err := n.Decode(&aux); err != nil {
		return err
	}
	*o = Operation(aux.plain)
	switch aux.Run.Kind {
	case 0:
	case yaml.SequenceNode:
		argv := []string{}
		if err := aux.Run.Decode(&argv); err != nil {
			return err
		}
		o.Argv = argv
	default:
		return aux.Run.Decode(&o.Run)
	}
	return nil
}

// OperationsPolicy is policy.operations, the settings for an operations PERMIT. The source
// repository a Sigstore signature must come from is shared with deploys under policy.permit.
type OperationsPolicy struct {
	// TTL is how long an operations PERMIT stays valid, as a Go duration. Use TTLDuration to
	// read it with the default applied.
	TTL string `yaml:"ttl,omitempty" json:"ttl,omitempty"`
	// Signing is hmac or sigstore. Empty means policy.permit.signing. Use
	// Policy.OperationsSigningMethod to read it.
	Signing string `yaml:"signing,omitempty" json:"signing,omitempty"`
	// Identity and Issuer are the certificate identity and OIDC issuer a Sigstore signature on
	// an operations PERMIT must carry. Each empty one means the value under policy.permit. A
	// scheduled operations workflow is usually not the deploy workflow, and the deploy may run
	// in the GlassOps reusable workflow, so the two kinds often need different identities.
	Identity string `yaml:"identity,omitempty" json:"identity,omitempty"`
	Issuer   string `yaml:"issuer,omitempty" json:"issuer,omitempty"`
	// Branch is the default branch gate --ops requires when the CI does not report one. Use
	// BranchName to read it with the default applied.
	Branch string `yaml:"branch,omitempty" json:"branch,omitempty"`
	// Window applies the deploy window rule to operations. Off unless set to true.
	Window *bool `yaml:"window,omitempty" json:"window,omitempty"`
	// Blackout applies the blackout rule to operations. On unless set to false.
	Blackout *bool `yaml:"blackout,omitempty" json:"blackout,omitempty"`
}

// Defaults and bounds for policy.operations.
const (
	// DefaultOpsTTL is the lifetime of an operations PERMIT when policy.operations.ttl is not set.
	DefaultOpsTTL = 15 * time.Minute
	// MinOpsTTL and MaxOpsTTL bound policy.operations.ttl.
	MinOpsTTL = 1 * time.Minute
	MaxOpsTTL = 24 * time.Hour
	// DefaultOperationsBranch is the default branch an operations PERMIT is issued from when
	// the CI does not report one and policy.operations.branch is not set.
	DefaultOperationsBranch = "main"
)

// TTLDuration returns the lifetime of an operations PERMIT: ttl, or DefaultOpsTTL. An
// unparsable value gives the default, and Check rejects one, so a loaded config never has it.
func (o OperationsPolicy) TTLDuration() time.Duration {
	if o.TTL == "" {
		return DefaultOpsTTL
	}
	d, err := time.ParseDuration(o.TTL)
	if err != nil {
		return DefaultOpsTTL
	}
	return d
}

// BranchName returns branch, or DefaultOperationsBranch.
func (o OperationsPolicy) BranchName() string {
	if o.Branch == "" {
		return DefaultOperationsBranch
	}
	return o.Branch
}

// ApplyWindow reports whether the deploy window rule applies to operations. It is false
// unless window is true.
func (o OperationsPolicy) ApplyWindow() bool {
	return o.Window != nil && *o.Window
}

// ApplyBlackout reports whether the blackout rule applies to operations. It is true unless
// blackout is false.
func (o OperationsPolicy) ApplyBlackout() bool {
	return o.Blackout == nil || *o.Blackout
}

// OperationsSigningMethod returns the signing method for an operations PERMIT:
// policy.operations.signing when it is set, else the method for every PERMIT (see
// PermitSigning.Method).
func (p Policy) OperationsSigningMethod() string {
	if p.Operations.Signing != "" {
		return p.Operations.Signing
	}
	return p.Permit.Method()
}

// OperationsPermit returns the signing settings for an operations PERMIT: policy.permit with
// the signing method, identity and issuer from policy.operations where those are set. The
// repository always comes from policy.permit.
func (p Policy) OperationsPermit() PermitSigning {
	s := p.Permit
	s.Signing = p.OperationsSigningMethod()
	if p.Operations.Identity != "" {
		s.Identity = p.Operations.Identity
	}
	if p.Operations.Issuer != "" {
		s.Issuer = p.Operations.Issuer
	}
	return s
}

// OperationsSigningOverride reports whether policy.operations sets any signing setting, so
// an operations PERMIT is signed or checked with settings that differ from policy.permit.
func (p Policy) OperationsSigningOverride() bool {
	o := p.Operations
	return o.Signing != "" || o.Identity != "" || o.Issuer != ""
}

// OperationNames returns the names under operations, sorted.
func (c *Config) OperationNames() []string { return sortedKeys(c.Operations) }

// checkOperations applies the rules for operations, the op of an exec step and
// policy.operations.
func checkOperations(c *Config) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, name := range sortedKeys(c.Operations) {
		op := c.Operations[name]
		where := "operations." + name
		if !op.IsList() && strings.TrimSpace(op.Run) == "" {
			add("%s.run: an operation needs a command", where)
		}
		problems = append(problems, checkParams(where, op)...)
		if op.Target == "" {
			add("%s.target: an operation needs a target", where)
			continue
		}
		t, isTarget := c.Targets[op.Target]
		if !isTarget {
			if _, isEnv := c.Environments[op.Target]; isEnv {
				add("%s.target: %q is an environment. An operation runs on a long lived target under targets", where, op.Target)
			} else {
				add("%s.target: %q is not a configured target", where, op.Target)
			}
			continue
		}
		if _, err := t.LoginAuth(op.Login); err != nil {
			add("%s.login: target %s: %v", where, op.Target, err)
		}
		if op.Read {
			problems = append(problems, checkReadOperation(where, op, t)...)
		}
	}

	for _, pn := range sortedKeys(c.Pipelines) {
		for i, s := range c.Pipelines[pn] {
			if s.Permit != "" {
				pw := fmt.Sprintf("pipelines.%s[%d].permit", pn, i)
				if s.Op == "" {
					add("%s: only an op step takes permit", pw)
				} else if err := CheckStepPermit(s.Permit); err != nil {
					add("%s: %v", pw, err)
				}
			}
			if s.Op == "" {
				continue
			}
			where := fmt.Sprintf("pipelines.%s[%d].op", pn, i)
			if s.Run != ExecStep {
				add("%s: only an exec step takes op", where)
				continue
			}
			if s.Exec != "" || s.Target != "" || s.Login != "" {
				add("%s: an op step takes its command, target and login from the operation, so it cannot also set run, target or login", where)
			}
			if _, ok := c.Operations[s.Op]; !ok {
				add("%s: %q is not declared under operations%s", where, s.Op, knownList(c.OperationNames()))
			}
		}
	}

	o, ops := c.Policy.Operations, c.Policy.OperationsPermit()
	if o.TTL != "" {
		d, err := time.ParseDuration(o.TTL)
		switch {
		case err != nil:
			add("policy.operations.ttl: %q is not a duration, such as 15m or 1h", o.TTL)
		case d < MinOpsTTL || d > MaxOpsTTL:
			add("policy.operations.ttl: %s is outside %s to %s", o.TTL, MinOpsTTL, MaxOpsTTL)
		}
	}
	switch o.Signing {
	case "", SigningHMAC, SigningSigstore:
	default:
		add("policy.operations.signing: %q is not hmac or sigstore", o.Signing)
	}
	switch {
	case ops.Signing == SigningSigstore && (ops.Identity == "" || ops.Issuer == ""):
		add("policy.operations: sigstore signing for operations needs an identity and an issuer, under policy.operations or policy.permit")
	case ops.Signing != SigningSigstore && (o.Identity != "" || o.Issuer != ""):
		add("policy.operations: identity and issuer apply only to sigstore, and operations are signed with %s. Set policy.operations.signing: sigstore or remove them", ops.Signing)
	}
	if o.Branch != "" && strings.ContainsAny(o.Branch, " \t\r\n") {
		add("policy.operations.branch: %q is not a branch name", o.Branch)
	}
	return problems
}

func knownList(names []string) string {
	if len(names) == 0 {
		return ", and none are declared"
	}
	return ", which has " + strings.Join(names, ", ")
}

// CheckStepPermit refuses an op step's permit path that is absolute or leaves the project dir.
// The config check runs it when the config loads, and the pipeline parser again.
func CheckStepPermit(p string) error {
	slashed := strings.ReplaceAll(p, "\\", "/")
	clean := path.Clean(slashed)
	if filepath.IsAbs(p) || strings.HasPrefix(slashed, "/") || filepath.VolumeName(p) != "" ||
		(len(slashed) > 1 && slashed[1] == ':') || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("permit %q must be a file path inside the project dir, such as .glassops/ops/<name>.json", p)
	}
	return nil
}
