// Package providers holds the seam between the neutral core and each delivery target type.
//
// The core speaks in targets, sessions, change sets and facts. Anything specific to one kind
// of target, such as a Salesforce org type, goes into facts under the provider's name, for
// example "salesforce.org_type". Deploy is part of the interface, and callers must verify a
// PERMIT before they call it.
//
// Environments, Seeder, Tester, Verifier and Configurable are optional capabilities. A command
// checks for them with a type assertion on the Provider.
package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
)

// Tool is an external program a provider needs on the PATH.
type Tool struct {
	// Name is how doctor reports the tool.
	Name string
	// Version runs the tool and returns its version, or an error when it is missing or broken.
	Version func() (string, error)
}

// Target is one configured target, resolved by name.
type Target struct {
	// Name is the key under targets in glassops.yaml.
	Name string
	// ID is the expected target Id, with any $VAR already expanded.
	ID     string
	Tier   string
	Branch string
	// DeclaredKind is targets.<name>.kind, or "" when the config declares none. The guard
	// requires it when the tier has no kind rule of its own.
	DeclaredKind Kind
	// Auth still holds $VAR references. The provider resolves them when it logs in, so
	// secret values never pass through the core.
	Auth config.Auth
	// Login names the login in use, from targets.<name>.logins, or "" for the default auth.
	// Auth already holds that login's fields, so a provider need not read it.
	Login string
	// AuthFile, when set, is the path of the 0600 file an ephemeral environment's login
	// material is in, written by env create. The provider reads it instead of a $VAR. Only
	// the path passes through the core, never the content.
	AuthFile string
}

// Session is a logged-in connection to one target. Close removes everything the login left
// on disk. It is safe to call more than once.
type Session interface {
	Target() Target
	Close() error
}

// Kind is the class of a target as the guard sees it.
type Kind string

const (
	KindProduction Kind = "production"
	KindSandbox    Kind = "sandbox"
	KindScratch    Kind = "scratch"
	KindUnknown    Kind = "unknown"
)

// TargetInfo is what a target reports about itself after login.
type TargetInfo struct {
	// ID is the target's own Id, as the target reports it.
	ID   string `json:"id"`
	Kind Kind   `json:"kind"`
	// Facts holds provider detail under keys prefixed with the provider name. It never holds
	// a company or organization name, and usernames only in masked form.
	Facts map[string]any `json:"facts"`
}

// PlanRequest asks a provider for the changes between two git refs.
type PlanRequest struct {
	// Dir is the project root.
	Dir string
	// From and To are resolved git refs. Full ignores them and plans the whole source.
	From string
	To   string
	Full bool
	// OutDir is where the provider writes its manifests, normally <Dir>/.glassops/plan.
	OutDir string
}

// PlanSchema identifies the change set file.
const PlanSchema = "glassops.plan/v1"

// ChangeSet is the result of a plan, written to .glassops/plan.json. Paths are relative to
// the project root, with forward slashes.
type ChangeSet struct {
	Schema   string `json:"schema"`
	Provider string `json:"provider"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Full     bool   `json:"full"`
	// Dir holds every file the provider wrote for this plan.
	Dir string `json:"dir"`
	// Manifest is what a validate or deploy sends.
	Manifest string `json:"manifest"`
	// Destructive lists the destructive manifests, if any.
	Destructive []string `json:"destructive"`
	Empty       bool     `json:"empty"`
	// SHA256 is computed over the manifest files, so a later step can tell the plan changed.
	SHA256 string         `json:"plan_sha256"`
	Facts  map[string]any `json:"facts"`
	// Agents are the agents this plan releases as a new version and a switch. Their copies are
	// under Dir, so SHA256 covers them, and their members are not in Manifest.
	Agents []AgentRelease `json:"agents,omitempty"`
	// PolicyOnly is a hint from plan, set only when the plan is empty and a file that changed
	// since the target's deployed tag is a policy file. It lets the pipeline runner still run
	// gate and deploy after an empty plan. It is no evidence: gate reads the history itself and
	// never reads this field, and no digest covers it.
	PolicyOnly bool `json:"policy_only,omitempty"`
}

// WriteChangeSet writes cs as indented JSON.
func WriteChangeSet(path string, cs ChangeSet) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create plan dir: %w", err)
	}
	data, err := json.MarshalIndent(cs, "", "  ")
	if err != nil {
		return fmt.Errorf("encode plan: %w", err)
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// ReadChangeSet reads a change set written by WriteChangeSet.
func ReadChangeSet(path string) (ChangeSet, error) {
	var cs ChangeSet
	data, err := os.ReadFile(path)
	if err != nil {
		return cs, fmt.Errorf("read plan: %w", err)
	}
	if err := json.Unmarshal(data, &cs); err != nil {
		return cs, fmt.Errorf("parse plan %s: %w", path, err)
	}
	if cs.Schema != PlanSchema {
		return cs, fmt.Errorf("%s: schema is %q, want %q", path, cs.Schema, PlanSchema)
	}
	return cs, nil
}

// PlanDigest is the plan_sha256 of the files under out. It hashes every regular file in
// order of its path relative to dir, with forward slashes: the path, a newline, then the
// content. Every provider and every later check of a plan uses this one formula.
func PlanDigest(dir, out string) (string, error) {
	var files []string
	err := filepath.WalkDir(out, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				rel = path
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		h.Write([]byte(rel))
		h.Write([]byte{'\n'})
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CheckDigest recomputes the digest of the plan files under dir and returns an error when it
// differs from cs.SHA256, which means the plan files changed after plan wrote them.
func CheckDigest(dir string, cs ChangeSet) error {
	got, err := PlanDigest(dir, filepath.Join(dir, filepath.FromSlash(cs.Dir)))
	if err != nil {
		return fmt.Errorf("hash the plan files: %w", err)
	}
	if got != cs.SHA256 {
		return fmt.Errorf("the plan files under %s changed after plan wrote them", cs.Dir)
	}
	return nil
}

// ValidateOptions controls a check-only validate.
type ValidateOptions struct {
	// Dir is the project root. Change set paths are relative to it.
	Dir string
	// TestLevel is the provider's test level name, such as RunLocalTests. Empty means the
	// provider default.
	TestLevel string
	// Tests names the tests to run when the test level needs them.
	Tests []string
	// AgentUsers holds the agent user's username for each agent in the change set, by API
	// name. The provider checks each against the change set's UserSHA256.
	AgentUsers map[string]string
}

// ValidateResult is the outcome of a check-only validate.
type ValidateResult struct {
	Passed bool
	// ID is the target's Id for the validated change, kept so a later deploy can refer to it.
	ID string
	// Problems has one line per component or test failure.
	Problems []string
	Facts    map[string]any
}

// DeployOptions controls a real deploy.
type DeployOptions struct {
	// Dir is the project root. Change set paths are relative to it.
	Dir string
	// TestLevel is the provider's test level name. Empty means the provider default.
	TestLevel string
	// Tests names the tests to run when the test level needs them.
	Tests []string
	// ValidatedID is the check-only validation bound into the PERMIT. When set, the provider
	// quick deploys exactly this Id while the target still accepts it.
	ValidatedID string
	// QuickOnly makes a refused quick deploy a failure instead of a fall back to a full deploy.
	QuickOnly bool
	// Wait is how long to wait for the deploy before returning a job Id to resume. Zero means
	// the provider default.
	Wait time.Duration
	// ResumeID resumes watching an earlier deploy instead of starting a new one.
	ResumeID string
	// AgentUsers is as in ValidateOptions. A full deploy of a change set with agents needs it.
	AgentUsers map[string]string
}

// DeployResult is the outcome of a real deploy, read from the target's result body.
type DeployResult struct {
	Passed bool
	// ID is the target's Id for the deploy.
	ID string
	// Quick is true when ValidatedID was quick deployed.
	Quick bool
	// TimedOut is true when Wait ran out before the deploy finished. ID can be resumed.
	TimedOut           bool
	ComponentsDeployed int
	// Problems has one line per component or test failure.
	Problems []string
	Facts    map[string]any
}

// Provider is one kind of delivery target, such as Salesforce.
type Provider interface {
	// Name is the value used for provider in glassops.yaml.
	Name() string
	// Detect reports whether dir holds a project for this provider.
	Detect(dir string) (bool, error)
	// Tools lists the external programs the provider needs.
	Tools() []Tool
	// CanonicalID returns the form of id that two Ids are compared by.
	CanonicalID(id string) string
	// Authenticate logs in to t. The caller must Close the session.
	Authenticate(ctx context.Context, t Target) (Session, error)
	// Describe reads what the logged-in target reports about itself.
	Describe(ctx context.Context, s Session) (TargetInfo, error)
	// Plan works out the change set. It needs no login.
	Plan(ctx context.Context, req PlanRequest) (ChangeSet, error)
	// Validate runs a check-only validate of cs. It never changes the target.
	Validate(ctx context.Context, s Session, cs ChangeSet, opts ValidateOptions) (ValidateResult, error)
	// Deploy changes the target. Callers must have verified a PERMIT first.
	Deploy(ctx context.Context, s Session, cs ChangeSet, opts DeployOptions) (DeployResult, error)
}

// Registry lists every known provider in detection order.
type Registry []Provider

// Detect returns the first provider that recognises dir, or nil when none does.
func (r Registry) Detect(dir string) (Provider, error) {
	for _, p := range r {
		ok, err := p.Detect(dir)
		if err != nil {
			return nil, err
		}
		if ok {
			return p, nil
		}
	}
	return nil, nil
}

// Get returns the provider with the given name, or nil.
func (r Registry) Get(name string) Provider {
	for _, p := range r {
		if p.Name() == name {
			return p
		}
	}
	return nil
}

// EnvRequest asks for one ephemeral environment.
type EnvRequest struct {
	// Name is the environment's name, such as glassops-<repo>-<pr>-<run>.
	Name string
	// DefinitionFile is the definition path, relative to Dir.
	DefinitionFile string
	Dir            string
	// TTL is how long the environment lives. Salesforce counts it in whole days.
	TTL time.Duration
	// Shape is an optional source org Id for an org shape.
	Shape string
}

// Env is a created environment. The material a later step logs in with is held only in
// AuthFile, a file with mode 0600, and never in a result.
type Env struct {
	// ID is the environment's own Id, such as an org Id.
	ID string
	// RecordID is the provider's request record, such as ScratchOrgInfo, kept for cleanup.
	RecordID  string
	Name      string
	ExpiresAt time.Time
	// AuthFile is the path of the 0600 file holding the login material.
	AuthFile string
	Facts    map[string]any
}

// Environments is implemented by providers that create ephemeral environments.
type Environments interface {
	// CreateEnv creates one environment from the hub.
	CreateEnv(ctx context.Context, hub Session, req EnvRequest) (Env, error)
	// DeleteEnv deletes env from the hub.
	DeleteEnv(ctx context.Context, hub Session, env Env) error
	// SweepEnvs deletes environments named with prefix that are older than maxAge, and reports them.
	SweepEnvs(ctx context.Context, hub Session, prefix string, maxAge time.Duration) ([]Env, error)
}

// ReserveRequest asks whether the hub still has the room an environment needs.
type ReserveRequest struct {
	// APIRequests is the reserve: a share above 0 and below 1 of the daily cap, rounded up,
	// or a whole number of requests of 1 or more.
	APIRequests float64
}

// ReserveResult is what a provider found on the hub or the target. It holds counts only,
// never a name, a username or a URL.
type ReserveResult struct {
	// Reached is true when env create, or a read, must not go on.
	Reached bool
	// Detail says why in one plain sentence.
	Detail string
	// Remaining, Max and Floor are the daily API requests left, the daily cap and the number
	// that had to stay left. CheckAPIReserve sets them. They are zero when the provider read
	// no daily API figure.
	Remaining, Max, Floor int
	// Facts are the counts read, such as env.reserve.api_remaining.
	Facts map[string]any
}

// EnvReserver is implemented by providers that can read how much room the hub has. It is
// separate from Environments so that a provider without limits to read still creates
// environments. env create calls it only when the environment configures a reserve. A
// failure to read is an error, never a pass.
type EnvReserver interface {
	// CheckReserve reads the hub's limits once.
	CheckReserve(ctx context.Context, hub Session, req ReserveRequest) (ReserveResult, error)
}

// APIReserver is implemented by providers that can read how many daily API requests a target
// has left, as the user of a session. It is separate from EnvReserver, which reads a Dev Hub
// and its scratch org limits. gate --read and op call it for a target or login that sets a
// reserve. A failure to read is an error, never a pass.
type APIReserver interface {
	// CheckAPIReserve reads the daily API limit once as the session's user and says whether
	// fewer requests are left than req asks to keep.
	CheckAPIReserve(ctx context.Context, s Session, req ReserveRequest) (ReserveResult, error)
}

// Executable code types in ExecutableCode.Type.
const (
	CodeApex = "apex"
	CodeFlow = "flow"
	CodePage = "page"
)

// ExecutableCode is one piece of code the session's user can run, with the SHA-256 of its body
// as the target holds it, in hex.
type ExecutableCode struct {
	// Type is CodeApex, CodeFlow or CodePage.
	Type   string
	Name   string
	SHA256 string
}

// ObjectGrant is a permission set that lets the subject create, edit, delete or modify all
// records of an object.
type ObjectGrant struct {
	Object string
	// Via names the permission set that grants it.
	Via string
}

// ReadOnlyFacts is what a target reports about what one user could change. It holds names and
// hashes only, never a body, a username or a URL.
type ReadOnlyFacts struct {
	// ObjectGrants are the objects the user's permission sets let it create, edit, delete or
	// modify all of, each with the set that grants it. Objects every user can write
	// regardless of permission sets, such as Chatter, files and preferences, are not listed.
	ObjectGrants []ObjectGrant
	// SystemPermissions are the system permissions the user holds that let it change data,
	// metadata or users, such as ModifyAllData. A permission that only reads, such as
	// ViewAllData, is not listed.
	SystemPermissions []string
	// APIEnabled is true when at least one of the user's permission sets lets it use the API.
	APIEnabled bool
	// ViewAllData is true when the user can read every record. It is allowed and recorded.
	ViewAllData bool
	// Code is the executable code the user can run. Apex runs in system mode, so each class
	// the user can run counts, because it may write.
	Code []ExecutableCode
	// Facts are the counts and settings read, under the provider's own prefix.
	Facts map[string]any
}

// ReadOnlyReporter is implemented by providers that can say what one user could change: the
// objects its permission sets let it write, the system permissions it holds and the executable
// code it can run. The user often cannot read this about itself, so an inspector session, a
// second login that can read the setup data, does the reading, and the subject is the session
// whose user is inspected. gate --read needs it, and denies the PERMIT with the check
// evidence.read_only when the provider does not implement it or cannot read the facts. op reads
// the facts again before it runs, so a body that changed after gate stops the run.
type ReadOnlyReporter interface {
	// ReadOnlyFacts reads the facts about the subject's user, with the inspector's rights. It
	// never changes the target.
	ReadOnlyFacts(ctx context.Context, inspector, subject Session) (ReadOnlyFacts, error)
}

// LoginIdentifier is implemented by providers that can say which target a session is logged
// in to without the rights Describe needs. A least-privilege read login often cannot read the
// target's own record, so the guard takes a read-only login's Id from this, and its kind and
// other facts from its inspector, which passed the full guard on the same target.
type LoginIdentifier interface {
	// LoginIdentity reads the Id of the target the session is logged in to, as the target
	// reported it at login. It never changes the target.
	LoginIdentity(ctx context.Context, s Session) (LoginIdentity, error)
}

// LoginIdentity is what LoginIdentity reads about a session.
type LoginIdentity struct {
	// ID is the Id of the target the session is logged in to.
	ID string
	// Facts holds provider detail about the login under keys prefixed with the provider name,
	// such as its masked username. It never holds a company or organization name.
	Facts map[string]any
}

// SeedRequest asks a provider to put the base state an ephemeral target needs before a
// destructive change can be validated there.
type SeedRequest struct {
	Dir string
	// BaseRef is the resolved git ref the deleted components come from.
	BaseRef string
	Plan    ChangeSet
	// Mode is "minimal", "full" or "off".
	Mode string
}

// SeedResult is what a seed put on the target.
type SeedResult struct {
	// Mode is the mode actually used: "minimal", "full" or "none".
	Mode string
	// Fallback is true when minimal failed on a missing dependency and full was used.
	Fallback bool
	// Members lists what was seeded, as "Type:Name".
	Members []string
	Facts   map[string]any
}

// Seeder is implemented by providers that can seed an ephemeral target.
type Seeder interface {
	// Seed puts the base state req needs on the target.
	Seed(ctx context.Context, s Session, req SeedRequest) (SeedResult, error)
}

// TestRequest asks for a test run.
type TestRequest struct {
	Dir       string
	TestLevel string
	Tests     []string
	// Wait is how long to wait for the run. Zero means the provider default.
	Wait time.Duration
	// ResumeID resumes watching an earlier run instead of starting a new one.
	ResumeID string
}

// ClassCoverage is the line coverage of one class.
type ClassCoverage struct {
	Name    string
	Lines   int
	Covered int
	Percent int
}

// TestResult is the outcome of a test run.
type TestResult struct {
	Passed   bool
	Finished bool
	RunID    string
	// Ran counts every result the run reported, test setup methods included.
	Ran int
	// SetupRan counts the test setup methods among them, such as Apex @TestSetup methods.
	SetupRan int
	Failed   int
	// OrgCoverage is the org-wide coverage percent, -1 when unknown.
	OrgCoverage int
	Classes     []ClassCoverage
	Failures    []string
	// JUnit is provider-produced JUnit XML when available.
	JUnit []byte
	Facts map[string]any
}

// Tester is implemented by providers that run tests on a target.
type Tester interface {
	// RunTests runs or resumes a test run.
	RunTests(ctx context.Context, s Session, req TestRequest) (TestResult, error)
}

// DeployRecord is what verify knows about the deploy it checks, read from the deploy result.
type DeployRecord struct {
	// ID is the target's Id for the deploy.
	ID string
	// Quick is true when the deploy was a quick deploy of a validation.
	Quick bool
	// Started and Ended are when the deploy step ran.
	Started time.Time
	Ended   time.Time
	// TestLevel is the test level the deploy ran with. Empty means the provider default.
	TestLevel          string
	ComponentsDeployed int
	// Commit is the commit that was deployed.
	Commit string
	// AgentTestDeploys maps each released agent to the Id of the deploy that sent its agent
	// tests after the main deploy.
	AgentTestDeploys map[string]string
}

// VerifyRequest asks a provider to check, after a deploy, that the target holds what the plan
// says. It never changes the target.
type VerifyRequest struct {
	// Dir is the project root. Change set paths are relative to it.
	Dir    string
	Plan   ChangeSet
	Deploy DeployRecord
	// WindowStart and WindowEnd bound the search for other deploys to the target.
	// WindowStart is normally Deploy.Started, and WindowEnd the time verify runs.
	WindowStart time.Time
	WindowEnd   time.Time
	// ForeignDeploys and Flows are the verify modes from config: fail, warn or off.
	ForeignDeploys string
	Flows          string
}

// VerifyStatus is the outcome of one verify check.
type VerifyStatus string

const (
	VerifyPass    VerifyStatus = "pass"
	VerifyFail    VerifyStatus = "fail"
	VerifyWarn    VerifyStatus = "warn"
	VerifySkipped VerifyStatus = "skipped"
)

// VerifyCheck is one post-deploy check, such as "verify.members" or "verify.foreign_deploys".
type VerifyCheck struct {
	Name   string
	Status VerifyStatus
	Detail string
}

// VerifyResult is the outcome of a post-deploy verify.
type VerifyResult struct {
	// Passed is false when any check failed. A warning does not fail it.
	Passed bool
	Checks []VerifyCheck
	Facts  map[string]any
}

// Verifier is implemented by providers that can check a target after a deploy.
type Verifier interface {
	// Verify reads the target and checks it against req. It never deploys.
	Verify(ctx context.Context, s Session, req VerifyRequest) (VerifyResult, error)
}

// Configurable is implemented by providers that read their own config section, such as the
// Salesforce engine. Commands call Configure once, after the config is loaded and before any
// other provider call.
type Configurable interface {
	Configure(cfg *config.Config) error
}

// SessionEnver is implemented by providers whose session can be handed to a pipeline exec
// step. SessionEnv returns the environment variables that make the provider's own tools in that
// command use the session's login, and nothing that holds a secret itself.
type SessionEnver interface {
	SessionEnv(s Session) ([]string, error)
}

// SessionRevoker is implemented by providers that can end a session's token at the target, so
// a copy a command made of it stops working when the step ends. It must leave the login the
// session was made from usable for the next session.
type SessionRevoker interface {
	RevokeSession(ctx context.Context, s Session) error
}

// PluginManager is implemented by providers whose CLI takes plugins, such as sf. glassops setup
// installs the plugins tools.sf.plugins lists through it, and doctor and the commands that run
// configured commands read the installed versions through it.
type PluginManager interface {
	// Plugins returns the installed plugins, by package name, with their versions.
	Plugins() (map[string]string, error)
	// InstallPlugin installs one plugin at an exact version. It never logs in and holds no
	// session. unsigned answers yes when the CLI asks to confirm a plugin that is not signed,
	// and otherwise the answer is no. unset names environment variables the install must not
	// see.
	InstallPlugin(ctx context.Context, name, version string, unsigned bool, unset []string) error
}
