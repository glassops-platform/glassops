package config

import (
	"fmt"
	"strings"
	"time"
)

// Operation is a named command for a long lived target that is not part of a deploy, such as
// a heartbeat query or a cache refresh. It is declared under operations in glassops.yaml, so
// config_sha256 binds it. gate --ops issues the PERMIT for it, and an exec step names it with op.
type Operation struct {
	// Target is the name of a target under targets. An operation never runs on a name that is
	// only under environments.
	Target string `yaml:"target" json:"target"`
	// Run is the shell command, as an exec step's run is.
	Run string `yaml:"run" json:"run"`
	// Login names one of the target's logins. Empty means the target's default auth.
	Login string `yaml:"login,omitempty" json:"login,omitempty"`
	// Writes says the command may change records. It is evidence only, because GlassOps cannot
	// see what a command does to the org.
	Writes bool `yaml:"writes,omitempty" json:"writes,omitempty"`
	// ScheduleOK says the operation may run with no person approving at run time. The reviewed
	// config on the default branch is its approval.
	ScheduleOK bool `yaml:"schedule_ok,omitempty" json:"schedule_ok,omitempty"`
}

// Defaults and bounds for the operations keys under policy.permit.
const (
	// DefaultOpsTTL is the lifetime of an operations PERMIT when policy.permit.ops_ttl is not set.
	DefaultOpsTTL = 15 * time.Minute
	// MinOpsTTL and MaxOpsTTL bound policy.permit.ops_ttl.
	MinOpsTTL = 1 * time.Minute
	MaxOpsTTL = 24 * time.Hour
	// DefaultOperationsBranch is the default branch an operations PERMIT is issued from when
	// the CI does not report one and policy.permit.operations_branch is not set.
	DefaultOperationsBranch = "main"
)

// OpsTTLDuration returns the lifetime of an operations PERMIT: ops_ttl, or DefaultOpsTTL. An
// unparsable value gives the default, and Check rejects one, so a loaded config never has it.
func (p PermitSigning) OpsTTLDuration() time.Duration {
	if p.OpsTTL == "" {
		return DefaultOpsTTL
	}
	d, err := time.ParseDuration(p.OpsTTL)
	if err != nil {
		return DefaultOpsTTL
	}
	return d
}

// OperationsSigningMethod returns the signing method for an operations PERMIT: operations_signing
// when it is set, else the method for every PERMIT (see Method).
func (p PermitSigning) OperationsSigningMethod() string {
	if p.OperationsSigning != "" {
		return p.OperationsSigning
	}
	return p.Method()
}

// OperationsBranchName returns operations_branch, or DefaultOperationsBranch.
func (p PermitSigning) OperationsBranchName() string {
	if p.OperationsBranch == "" {
		return DefaultOperationsBranch
	}
	return p.OperationsBranch
}

// ApplyOperationsWindow reports whether the deploy window rule applies to operations. It is
// false unless operations_window is true.
func (p PermitSigning) ApplyOperationsWindow() bool {
	return p.OperationsWindow != nil && *p.OperationsWindow
}

// ApplyOperationsBlackout reports whether the blackout rule applies to operations. It is true
// unless operations_blackout is false.
func (p PermitSigning) ApplyOperationsBlackout() bool {
	return p.OperationsBlackout == nil || *p.OperationsBlackout
}

// OperationNames returns the names under operations, sorted.
func (c *Config) OperationNames() []string { return sortedKeys(c.Operations) }

// checkOperations applies the rules for operations, the op of an exec step and the operations
// keys under policy.permit.
func checkOperations(c *Config) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	for _, name := range sortedKeys(c.Operations) {
		op := c.Operations[name]
		where := "operations." + name
		if strings.TrimSpace(op.Run) == "" {
			add("%s.run: an operation needs a command", where)
		}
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
	}

	for _, pn := range sortedKeys(c.Pipelines) {
		for i, s := range c.Pipelines[pn] {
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

	p := c.Policy.Permit
	if p.OpsTTL != "" {
		d, err := time.ParseDuration(p.OpsTTL)
		switch {
		case err != nil:
			add("policy.permit.ops_ttl: %q is not a duration, such as 15m or 1h", p.OpsTTL)
		case d < MinOpsTTL || d > MaxOpsTTL:
			add("policy.permit.ops_ttl: %s is outside %s to %s", p.OpsTTL, MinOpsTTL, MaxOpsTTL)
		}
	}
	switch p.OperationsSigning {
	case "", SigningHMAC:
	case SigningSigstore:
		if p.Identity == "" || p.Issuer == "" {
			add("policy.permit: operations_signing sigstore needs both identity and issuer")
		}
	default:
		add("policy.permit.operations_signing: %q is not hmac or sigstore", p.OperationsSigning)
	}
	if p.OperationsBranch != "" && strings.ContainsAny(p.OperationsBranch, " \t\r\n") {
		add("policy.permit.operations_branch: %q is not a branch name", p.OperationsBranch)
	}
	return problems
}

func knownList(names []string) string {
	if len(names) == 0 {
		return ", and none are declared"
	}
	return ", which has " + strings.Join(names, ", ")
}
