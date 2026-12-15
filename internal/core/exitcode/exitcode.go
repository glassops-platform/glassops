// Package exitcode defines the process exit codes every glassops command uses.
package exitcode

const (
	// OK means the command passed.
	OK = 0
	// Fail means a policy or check failed. The tool itself worked.
	Fail = 1
	// Error means a tool or infrastructure problem stopped the command.
	Error = 2
	// Reserve means glassops op stopped before it ran the command because the target's daily
	// API requests left are below the reserve the config sets. Nothing ran and nothing
	// failed, so a workflow can fall back to stored data on this code alone.
	Reserve = 3
	// AgentInactive means deploy switched an agent to a new version, the switch failed, and no
	// version of the agent is active, because the earlier version could not be made active
	// again either. A person must act, so it outranks every other code.
	AgentInactive = 6
)

// severity orders the codes. Reserve is a refusal to start, so it ranks above Fail and below
// Error: a run that both errored and hit the reserve still exits with Error. AgentInactive
// ranks above Error.
func severity(code int) int {
	switch code {
	case OK:
		return 0
	case Fail:
		return 1
	case Reserve:
		return 2
	case AgentInactive:
		return 4
	default:
		return 3
	}
}

// Worst returns the most severe of the given codes: AgentInactive over Error over Reserve over
// Fail over OK. A code this package does not define counts as Error.
func Worst(codes ...int) int {
	worst := OK
	for _, c := range codes {
		if severity(c) > severity(worst) {
			worst = c
		}
	}
	return worst
}

// ExitError carries an exit code through cobra's error return.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }
