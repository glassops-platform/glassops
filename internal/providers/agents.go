package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

// AgentRelease is one agent a plan releases as a new version: deployed inactive while the
// version that serves now keeps serving, then switched to. It is in the change set, and gate
// copies it into the PERMIT, so deploy switches only to a version a PERMIT names.
type AgentRelease struct {
	// Bot is the agent's API name.
	Bot string `json:"bot"`
	// Target is the target whose versions plan read. The version numbers hold only there.
	Target string `json:"target"`
	// FromVersion is the version that was active when plan read the target, 0 when none was.
	FromVersion int `json:"from_version"`
	// ToVersion is the version the release deploys and switches to.
	ToVersion int `json:"to_version"`
	// Release is the release mode, "switch".
	Release string `json:"release"`
	// UserSHA256 is AgentUserDigest of the agent user's username. The username itself is in no
	// plan file and no PERMIT.
	UserSHA256 string `json:"user_sha256"`
	// Dir is the plan's copy of the new version, relative to the project root.
	Dir string `json:"dir"`
	// Tests are the agent's tests, run against the new version before the switch.
	Tests []string `json:"tests,omitempty"`
}

// FactAgentsNotDeleted is the change set fact PlanAgents sets to the agent components it left
// out of the destructive manifests, as Type:Name. An older version of the agent, which stays
// on the target, may still use them, so a release never deletes one.
const FactAgentsNotDeleted = "agents.not_deleted"

// AgentUserDigest is the sha256, in hex, of an agent user's username.
func AgentUserDigest(username string) string {
	sum := sha256.Sum256([]byte(username))
	return hex.EncodeToString(sum[:])
}

// AgentState is what a target reports about one agent's versions.
type AgentState struct {
	Bot string
	// Exists is false when the target has no agent of that name.
	Exists bool
	// Active is the active version number, 0 when none is active.
	Active int
	// Highest is the highest version number, 0 when there is none.
	Highest int
}

// AgentReleaseResult is the outcome of releasing one agent.
type AgentReleaseResult struct {
	// Switched is true when the new version reads active.
	Switched bool
	// LeftInactive is true when no version of the agent is active after a failed switch and
	// the earlier version could not be made active again. A person must act.
	LeftInactive bool
	// TestsRun and TestsFailed count the agent's test cases run against the new version.
	TestsRun    int
	TestsFailed int
	// SwitchMS is how long the activation call took.
	SwitchMS int64
	// TestsDeployID is the Id of the deploy that sent the agent's tests, empty when it has none.
	TestsDeployID string
	// Problems has one line per problem. Empty when Switched.
	Problems []string
	Facts    map[string]any
}

// AgentChangeReport is what a change set does to agents, each list sorted.
type AgentChangeReport struct {
	// Changed are the configured bots the change set touches.
	Changed []string
	// Unclaimed are the agent members, as Type:Name, that no configured bot uses. They deploy
	// in place.
	Unclaimed []string
	// Deleted are the agent members, as Type:Name, the destructive manifests delete. An older
	// version of an agent may use them, so a plan for a target with agents never deletes one.
	Deleted []string
}

// AgentReleaser is implemented by providers that release an agent as a new version and a
// switch. Every method but ReleaseAgent leaves the target unchanged.
type AgentReleaser interface {
	// AgentChanges reports which of bots the change set touches, read from the source under
	// dir, the agent members in the change set that belong to none of them, and the agent
	// members its destructive manifests delete.
	AgentChanges(dir string, cs ChangeSet, bots []string) (AgentChangeReport, error)
	// AgentStates reads each bot's versions on the target.
	AgentStates(ctx context.Context, s Session, bots []string) (map[string]AgentState, error)
	// PlanAgents writes the new version of each release into the plan dir, takes the agents'
	// members out of the manifest and every agent member out of the destructive manifests, and
	// updates cs, its digest included. Each release needs Bot, Target, FromVersion, ToVersion,
	// Release and UserSHA256. PlanAgents sets Dir and Tests. With no releases it only takes
	// the agent members out of the destructive manifests.
	PlanAgents(dir string, cs *ChangeSet, releases []AgentRelease) error
	// ReleaseAgent deploys the agent's tests from its copy under the project dir, runs them
	// against rel.ToVersion and switches to it. Callers must have deployed the change set and
	// verified a PERMIT that names rel.
	ReleaseAgent(ctx context.Context, s Session, dir string, rel AgentRelease) (AgentReleaseResult, error)
}
