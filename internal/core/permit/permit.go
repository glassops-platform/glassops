// Package permit signs and verifies PERMITs, the record that a deploy of one plan to one
// target was allowed.
package permit

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

// Schema identifies the PERMIT file.
const Schema = "glassops.permit/v1"

// Kinds of PERMIT. An empty kind is KindDeploy.
const (
	KindDeploy     = "deploy"
	KindOperations = "operations"
	KindRead       = "read"
	// KindPolicy is made by gate when a change moves no metadata and only changes policy files.
	// It authorizes deploy to move the deployed tag and nothing else. It is signed and verified
	// like a deploy PERMIT, with the deploy signer and identity.
	KindPolicy = "policy"
)

// KeyEnv is the variable the HMAC key is read from.
const KeyEnv = "GLASSOPS_PERMIT_KEY"

// MinKeyBytes is the shortest HMAC key accepted, after base64 decoding.
const MinKeyBytes = 32

// MinKeyDistinctBytes is the fewest different byte values an HMAC key must hold, so a
// placeholder such as 32 zero bytes or one character repeated never signs.
const MinKeyDistinctBytes = 8

// MaxClockSkew is how far in the future a PERMIT's issued_at may be and still verify. It
// allows for small clock differences between the gate and the deploy machines.
const MaxClockSkew = 5 * time.Minute

// Algorithm is the signature algorithm NewHMAC signs with.
const Algorithm = "HMAC-SHA256"

// Errors Verify returns. Callers tell them apart with errors.Is.
var (
	// ErrDenied means the PERMIT records a refusal, so it never allows a deploy. A deny
	// operations PERMIT returns an error that names its operations and still matches ErrDenied.
	ErrDenied = errors.New("permit: the permit denies the deploy")
	// ErrExpired means the PERMIT is past its expiry time.
	ErrExpired = errors.New("permit: the permit has expired")
	// ErrMismatch means the PERMIT is for a different target, commit, plan or config.
	ErrMismatch = errors.New("permit: the permit does not match this step")
	// ErrSignature means the signature is missing, uses another algorithm or does not verify.
	ErrSignature = errors.New("permit: the permit signature is not valid")
	// ErrUnreadable means a file exists but is not a PERMIT this version can read.
	ErrUnreadable = errors.New("permit: the file is not a readable permit")
	// ErrKind means the PERMIT is of another kind than the one asked for, such as an operations
	// PERMIT given to deploy.
	ErrKind = errors.New("permit: the permit is of another kind")
	// ErrLifetime means the PERMIT's issued_at is missing or in the future, or it lives longer
	// than the maximum PERMIT lifetime.
	ErrLifetime = errors.New("permit: the permit's lifetime is not valid")
)

// Permit is the signed record that a deploy of one plan to one target was allowed.
type Permit struct {
	Schema string `json:"schema"`
	// ID is random, in hex.
	ID string `json:"id"`
	// Kind says what the PERMIT may authorize. Empty means a deploy, as every PERMIT before v1.3
	// was. KindOperations is made by gate --ops and authorizes only the exec steps that run the
	// operations it lists. KindRead is made by gate --read and authorizes only read operations,
	// for one pull request or one run on the default branch. A reader older than v1.3 refuses a PERMIT that carries a kind.
	Kind      string    `json:"kind,omitempty"`
	Allow     bool      `json:"allow"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Target    Target    `json:"target"`
	Commit    string    `json:"commit"`
	// PlanSHA256 and ConfigSHA256 bind the PERMIT to one change set and one config.
	PlanSHA256   string `json:"plan_sha256"`
	ConfigSHA256 string `json:"config_sha256"`
	// ChangeSetSHA256 binds the rest of the change set, which plan_sha256 does not cover: the
	// provider, the plan dir, which file is the manifest and which are destructive, and the
	// empty and full flags. See ChangeSetDigest.
	ChangeSetSHA256 string `json:"change_set_sha256"`
	// DeployCommandSHA256 is set when gate was given the deploy command for provider exec. It
	// is DeployCommandDigest of that command, never the command itself.
	DeployCommandSHA256 string `json:"deploy_command_sha256,omitempty"`
	// ExecCommandsSHA256 lists, sorted and without repeats, ExecCommandDigest of each pipeline
	// exec step command gate was told may run with a session on this target. Never the text.
	ExecCommandsSHA256 []string `json:"exec_commands_sha256,omitempty"`
	// Operations names the operations an operations PERMIT was issued for, sorted. It is
	// evidence. The command digests above are what bind.
	Operations []string `json:"operations,omitempty"`
	// OperationParams records, for each operation whose run takes params, the value gate bound
	// for each param, and for a file param the file's blob at the commit. The exec step reads
	// the values from here, never from flags, and rebuilds the command its digest above binds.
	// A reader older than v1.4 refuses a PERMIT that carries it.
	OperationParams map[string]map[string]ParamValue `json:"operation_params,omitempty"`
	// Login is the named login under targets.<name>.logins that an operations PERMIT's guard
	// logged in as and its operations run as. It is empty for the target's default login, so
	// such a PERMIT is the same as before the field existed. A reader older than v1.6 refuses a
	// PERMIT that carries it.
	Login string `json:"login,omitempty"`
	// PullRequest is the pull request a read PERMIT was made for. It is set only on a read
	// PERMIT. A reader older than the release that added the read kind refuses it.
	PullRequest *PullRequest `json:"pull_request,omitempty"`
	// DefaultBranch is set in place of PullRequest on a read PERMIT made for a build of the
	// default branch, with Run, the run it was made in. A read PERMIT has exactly one of the
	// two. A reader older than v1.11 refuses a PERMIT that carries it.
	DefaultBranch *DefaultBranch `json:"default_branch,omitempty"`
	// ReadOnly is the proof gate read that the login a read PERMIT runs as is read only. It is
	// set only on a read PERMIT.
	ReadOnly *ReadOnly `json:"read_only,omitempty"`
	// Reserve is the API requests left on the target when a read PERMIT was made. It is set
	// only on a read PERMIT whose target or login has a reserve.
	Reserve *ReserveReading `json:"reserve,omitempty"`
	// Run is the CI run an operations PERMIT was made in, or a read PERMIT for the default
	// branch. gate records it on GitHub Actions, and an op step refuses the PERMIT in any other run. The run attempt is not
	// recorded, so re-running a failed job of the same run still uses it. A reader older than
	// v1.6.0-rc.5 refuses a PERMIT that carries it.
	Run *Run `json:"run,omitempty"`
	// OpsPermits lists the operations PERMITs a deploy PERMIT was made with, from gate
	// --ops-permit. Each was verified before this PERMIT was signed. A reader older than
	// v1.6.0-rc.5 refuses a PERMIT that carries it.
	OpsPermits []OpsPermitRef `json:"ops_permits,omitempty"`
	Validation *Validation    `json:"validation,omitempty"`
	// TestLevel is the test level gate resolved for the target's tier: the tier's first
	// configured level, or the one the run chose with --test-level from the tier's list.
	// deploy and verify use this level and never read their own flag. Empty means no level was
	// configured, and an older PERMIT has none, so deploy falls back to the config's default.
	// A reader older than v1.9 refuses a PERMIT that carries it.
	TestLevel string `json:"test_level,omitempty"`
	// Agents are the agent releases a deploy PERMIT allows, copied from the change set: deploy
	// switches each agent only to the version named here. A reader older than v1.7 refuses a
	// PERMIT that carries it.
	Agents []providers.AgentRelease `json:"agents,omitempty"`
	// Provenance records what gate found of coding agents in the change, on a deploy or policy
	// PERMIT when policy.agents.evidence is on. It is what gate saw, not proof. A reader older
	// than v1.10 refuses a PERMIT that carries it.
	Provenance *Provenance `json:"provenance,omitempty"`
	// ValidateResult records the validate result gate read for this run, whatever it said, so
	// the evidence shows which validation stood behind the decision. It is absent when gate
	// read none. A reader older than v1.3 refuses a PERMIT that carries it.
	ValidateResult     *ValidateResult `json:"validate_result,omitempty"`
	SeparationOfDuties *SoD            `json:"separation_of_duties,omitempty"`
	Checks             []policy.Result `json:"checks"`
	Signature          Signature       `json:"signature"`
}

// Provenance is the evidence of coding agents in a change. The lists are sorted.
type Provenance struct {
	// AgentAuthored is true when a commit or a pull request shows an agent. When Evidence is
	// incomplete, false means only that none was found in what gate read.
	AgentAuthored bool `json:"agent_authored"`
	// Evidence is complete or incomplete, and Reasons says why it is incomplete.
	Evidence string   `json:"evidence"`
	Reasons  []string `json:"reasons"`
	// Commits is how many of the CommitsScanned show an agent.
	Commits        int   `json:"commits"`
	CommitsScanned int   `json:"commits_scanned"`
	PullRequests   []int `json:"pull_requests"`
	// Identities are the account names and trailer values found.
	Identities []string `json:"identities"`
	Sources    []string `json:"sources"`
}

// Target is the target a PERMIT is for.
type Target struct {
	Name string `json:"name"`
	Tier string `json:"tier"`
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// KindSource is KindDeclared when gate did not log in and Kind comes from the config (the
	// tier's rule or targets.<name>.kind) rather than from the target. It is empty when the
	// guard observed the kind, and when Kind is unknown. A reader older than v1.5 refuses a
	// PERMIT that carries it.
	KindSource string `json:"kind_source,omitempty"`
}

// Run names one CI run.
type Run struct {
	// CI is the CI system, "github".
	CI string `json:"ci"`
	// Repository is the repository the run belongs to, as owner/name.
	Repository string `json:"repository"`
	// ID is the CI's run Id, GITHUB_RUN_ID on GitHub Actions.
	ID string `json:"id"`
}

// String names the run for a message.
func (r *Run) String() string {
	if r == nil {
		return "no run"
	}
	return fmt.Sprintf("%s run %s of %s", r.CI, r.ID, r.Repository)
}

// OpsPermitRef is one operations PERMIT a deploy PERMIT lists.
type OpsPermitRef struct {
	ID         string   `json:"id"`
	Operations []string `json:"operations"`
	// SHA256 is the SHA-256, in hex, of the operations PERMIT's canonical bytes, the bytes its
	// signature covers.
	SHA256 string `json:"sha256"`
}

// KindDeclared is the Target.KindSource of a kind gate read from the config, not the target.
const KindDeclared = "declared"

// Validation is the check-only validation a PERMIT is bound to.
type Validation struct {
	DeployID  string `json:"deploy_id"`
	TestLevel string `json:"test_level,omitempty"`
	Passed    bool   `json:"passed"`
}

// ValidateResult is what gate read from results/validate.json. Unlike Validation it is recorded
// for a failed or unrelated validate too. It holds identifiers and hashes only, never a token,
// a user name, a URL or any file content.
type ValidateResult struct {
	// DeployID is the validate's deploy Id, when the result recorded one.
	DeployID string `json:"deploy_id,omitempty"`
	// Status is the validate result's status as written: pass, fail, error or skipped.
	Status    string `json:"status"`
	TestLevel string `json:"test_level,omitempty"`
	// Target is the target name in the validate result.
	Target string `json:"target"`
	// PlanSHA256 is the plan hash the validate result recorded.
	PlanSHA256 string `json:"plan_sha256,omitempty"`
	// Matches is true when the result's target and plan are this PERMIT's target and plan.
	Matches bool `json:"matches"`
}

// SoD records how separation of duties was met.
type SoD struct {
	// Mode is "enforced", "waived_by_config", "satisfied_by_approval" or "not_applicable".
	Mode string `json:"mode"`
	// Mechanism is "environment" or "label".
	Mechanism string `json:"mechanism,omitempty"`
	Approver  string `json:"approver,omitempty"`
	Author    string `json:"author,omitempty"`
	Deployer  string `json:"deployer,omitempty"`
}

// Signature is the signature over a PERMIT's canonical bytes.
type Signature struct {
	// Alg is the signing algorithm, such as "HMAC-SHA256".
	Alg   string `json:"alg"`
	KeyID string `json:"key_id,omitempty"`
	// Value is base64.
	Value string `json:"value"`
}

// Signer signs and checks the canonical bytes of a PERMIT.
type Signer interface {
	Alg() string
	Sign(canonical []byte) (string, error)
	Verify(canonical []byte, value string) error
}

// KeyIdentifier is implemented by signers that can name their key without exposing it. Sign
// records the name in the PERMIT, and Verify refuses a PERMIT signed with another key.
type KeyIdentifier interface {
	KeyID() string
}

// Expect is what a PERMIT must match to be honoured.
type Expect struct {
	TargetName, TargetID, Commit, PlanSHA256, ConfigSHA256 string
	// ChangeSetSHA256 is ChangeSetDigest of the change set being deployed.
	ChangeSetSHA256 string
	// DeployCommandSHA256, when set, is DeployCommandDigest of the command deploy will run in
	// place of exec.deploy. The PERMIT must carry the same value. When empty the PERMIT's
	// command hash is not checked, because the command comes from the signed config.
	DeployCommandSHA256 string
	// ExecCommandSHA256, when set, is ExecCommandDigest of an exec step command about to run
	// with a session on the target. The PERMIT must list it in exec_commands_sha256.
	ExecCommandSHA256 string
	Now               time.Time
	// MaxTTL is the longest lifetime, expires_at minus issued_at, a PERMIT may have. Zero
	// means config.MaxPermitTTL.
	MaxTTL time.Duration
	// CanonicalID, when set, is applied to the PERMIT's target Id before it is compared with
	// TargetID. The caller passes its provider's canonical form for TargetID and sets this to
	// the same function, so a 15 character and an 18 character Id compare equal. When nil the
	// two Ids are compared as written.
	CanonicalID func(string) string
}

// Canonical returns the bytes a PERMIT's signature covers: the PERMIT with signature.value
// emptied, as JSON with keys sorted at every level, no insignificant whitespace, and times in
// UTC. The same PERMIT gives the same bytes however its fields or maps were built.
func Canonical(p Permit) ([]byte, error) {
	return canonical(p)
}

// Digest is the SHA-256, in hex, of p's canonical bytes, the bytes its signature covers. A
// deploy PERMIT names each operations PERMIT it lists by it.
func Digest(p Permit) (string, error) {
	canon, err := Canonical(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:]), nil
}

func canonical(p Permit) ([]byte, error) {
	p.Signature.Value = ""
	p.IssuedAt = p.IssuedAt.UTC()
	p.ExpiresAt = p.ExpiresAt.UTC()
	if p.Checks == nil {
		p.Checks = []policy.Result{}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("permit: encode: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, fmt.Errorf("permit: decode: %w", err)
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	// encoding/json writes map keys sorted, so the generic form is canonical.
	if err := enc.Encode(generic); err != nil {
		return nil, fmt.Errorf("permit: encode canonical: %w", err)
	}
	return bytes.TrimRight(out.Bytes(), "\n"), nil
}

// Sign sets p's algorithm, key id (when the signer has one) and signature value from s.
func Sign(p *Permit, s Signer) error {
	p.Signature.Alg = s.Alg()
	p.Signature.KeyID = ""
	if k, ok := s.(KeyIdentifier); ok {
		p.Signature.KeyID = k.KeyID()
	}
	p.Signature.Value = ""
	canon, err := Canonical(*p)
	if err != nil {
		return err
	}
	v, err := s.Sign(canon)
	if err != nil {
		return fmt.Errorf("permit: sign: %w", err)
	}
	p.Signature.Value = v
	return nil
}

// Verify checks p's signature with s and that p allows a deploy matching want. It checks, in
// order, that p is signed and binds a change set, the signature, allow, expiry and the
// lifetime, then the target, commit, plan, config and change set, the deploy command when
// want names one, and the exec step command when want names one. The error wraps the matching sentinel and says which check failed, never
// any key material.
func Verify(p Permit, s Signer, want Expect) error {
	return verifyBound(p, s, want, KindDeploy)
}

// VerifyPolicy is Verify for a policy PERMIT, the kind gate issues for a change that moves no
// metadata. It runs the same checks, so the PERMIT binds the commit, the empty plan, the config
// and the change set, and it refuses a PERMIT of any other kind. A policy PERMIT never
// authorizes a metadata deploy, so the caller must also require an empty change set.
func VerifyPolicy(p Permit, s Signer, want Expect) error {
	return verifyBound(p, s, want, KindPolicy)
}

// verifyBound is the check Verify and VerifyPolicy share, for a PERMIT that must be of kind.
func verifyBound(p Permit, s Signer, want Expect, kind string) error {
	if err := refuseKind(p, kind); err != nil {
		return err
	}
	if p.Signature.Value == "" {
		return fmt.Errorf("%w: the permit is not signed", ErrSignature)
	}
	if p.ChangeSetSHA256 == "" {
		// Checked before the signature so a PERMIT from an older gate gets this message rather
		// than a signature error. A missing field can only refuse.
		return fmt.Errorf("%w: the permit has no change_set_sha256, so an older gate wrote it and it does not bind the change set. Run gate again", ErrMismatch)
	}
	if err := verifyEnvelope(p, s, want); err != nil {
		return err
	}
	if len(p.OperationParams) > 0 {
		return fmt.Errorf("%w: a deploy permit records no operation params, and this one does", ErrMismatch)
	}
	if p.Login != "" {
		return fmt.Errorf("%w: a deploy permit records no login, and this one does", ErrMismatch)
	}
	for _, c := range []struct{ name, got, want string }{
		{"commit", p.Commit, want.Commit},
		{"plan hash", p.PlanSHA256, want.PlanSHA256},
		{"config hash", p.ConfigSHA256, want.ConfigSHA256},
		{"change set hash", p.ChangeSetSHA256, want.ChangeSetSHA256},
	} {
		if c.want == "" || c.got != c.want {
			return fmt.Errorf("%w: the %s differs", ErrMismatch, c.name)
		}
	}
	if want.DeployCommandSHA256 != "" {
		switch {
		case p.DeployCommandSHA256 == "":
			return fmt.Errorf("%w: the permit binds no deploy command. Run gate with --deploy-command to allow one", ErrMismatch)
		case p.DeployCommandSHA256 != want.DeployCommandSHA256:
			return fmt.Errorf("%w: the deploy command differs from the one the permit was issued for", ErrMismatch)
		}
	}
	if want.ExecCommandSHA256 != "" && !slices.Contains(p.ExecCommandsSHA256, want.ExecCommandSHA256) {
		return fmt.Errorf("%w: the permit does not bind this exec step command. Run gate with --exec-command and the step's run text", ErrMismatch)
	}
	return nil
}

// deniedOpsError is ErrDenied for an operations PERMIT. It names the operations the PERMIT
// denies rather than a deploy, and errors.Is still matches it to ErrDenied.
type deniedOpsError struct{ ops string }

func (e deniedOpsError) Error() string {
	return "permit: the permit denies operation " + e.ops + ": allow is false"
}

func (e deniedOpsError) Is(target error) bool { return target == ErrDenied }

// verifyEnvelope checks what every PERMIT kind shares once it is known to be signed: the
// algorithm and key, the signature, the schema, allow, expiry, lifetime, and the target name and
// Id. The caller checks what binds the PERMIT to a deploy or to commands.
func verifyEnvelope(p Permit, s Signer, want Expect) error {
	if p.Signature.Alg != s.Alg() {
		return fmt.Errorf("%w: algorithm is %q, want %q", ErrSignature, p.Signature.Alg, s.Alg())
	}
	if k, ok := s.(KeyIdentifier); ok && p.Signature.KeyID != k.KeyID() {
		return fmt.Errorf("%w: the permit was signed with key %q, this key is %q", ErrSignature, p.Signature.KeyID, k.KeyID())
	}
	canon, err := Canonical(p)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrSignature, err)
	}
	if err := s.Verify(canon, p.Signature.Value); err != nil {
		return fmt.Errorf("%w: %v", ErrSignature, err)
	}
	if p.Schema != Schema {
		return fmt.Errorf("%w: schema is %q, want %q", ErrMismatch, p.Schema, Schema)
	}
	if !p.Allow {
		if p.Kind == KindOperations || p.Kind == KindRead {
			return deniedOpsError{ops: strings.Join(p.Operations, ", ")}
		}
		return fmt.Errorf("%w: allow is false", ErrDenied)
	}
	if want.Now.IsZero() {
		return fmt.Errorf("%w: no clock to check expiry against", ErrExpired)
	}
	if !want.Now.Before(p.ExpiresAt) {
		return fmt.Errorf("%w: expired at %s", ErrExpired, p.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if err := checkLifetime(p, want); err != nil {
		return err
	}
	if p.Target.Name != want.TargetName {
		return fmt.Errorf("%w: the permit is for target %q, not %q", ErrMismatch, p.Target.Name, want.TargetName)
	}
	gotID := p.Target.ID
	if want.CanonicalID != nil {
		gotID = want.CanonicalID(gotID)
	}
	if want.TargetID == "" || gotID != want.TargetID {
		return fmt.Errorf("%w: the permit is for a different target Id", ErrMismatch)
	}
	return nil
}

// ExecCommandDigest is the value exec_commands_sha256 lists for an exec step command: the
// DeployCommandDigest of the one element argv holding the step's run text exactly as written.
// An empty command gives "".
func ExecCommandDigest(command string) string {
	if command == "" {
		return ""
	}
	return DeployCommandDigest([]string{command})
}

// ExecCommandDigests returns the sorted digests of commands without repeats, or nil for none.
func ExecCommandDigests(commands []string) []string {
	var out []string
	for _, c := range commands {
		if d := ExecCommandDigest(c); d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// checkLifetime refuses a PERMIT with no issued_at, one issued more than MaxClockSkew after
// want.Now, one that expires before it was issued, and one that lives longer than want.MaxTTL.
// gate never writes such a PERMIT, so each means a broken clock or another signer.
func checkLifetime(p Permit, want Expect) error {
	limit := want.MaxTTL
	if limit <= 0 {
		limit = config.MaxPermitTTL
	}
	life := p.ExpiresAt.Sub(p.IssuedAt)
	switch {
	case p.IssuedAt.IsZero():
		return fmt.Errorf("%w: issued_at is not set", ErrLifetime)
	case p.IssuedAt.After(want.Now.Add(MaxClockSkew)):
		return fmt.Errorf("%w: issued at %s, more than %s after this clock (%s)", ErrLifetime,
			p.IssuedAt.UTC().Format(time.RFC3339), MaxClockSkew, want.Now.UTC().Format(time.RFC3339))
	case life <= 0:
		return fmt.Errorf("%w: it expires before it was issued", ErrLifetime)
	case life > limit:
		return fmt.Errorf("%w: it lives %s, longer than the maximum %s", ErrLifetime, life, limit)
	}
	return nil
}

// ChangeSetDigest is the change_set_sha256 a PERMIT binds a change set by. It covers
// plan_sha256 and the change set fields that say how the plan files are used: the provider,
// the plan dir, the manifest, the destructive list in order, and the empty and full flags. It
// is the sha256, in hex, of plan_sha256, a newline, and the canonical JSON of those fields.
// The facts are not covered: gate reads them once, and the PERMIT records what it decided.
// A change set with agents adds them as "agents", so a change set without any hashes as it did
// before the field existed.
func ChangeSetDigest(cs providers.ChangeSet) string {
	destructive := cs.Destructive
	if destructive == nil {
		destructive = []string{}
	}
	fields := map[string]any{
		"provider":    cs.Provider,
		"dir":         cs.Dir,
		"manifest":    cs.Manifest,
		"destructive": destructive,
		"empty":       cs.Empty,
		"full":        cs.Full,
	}
	if len(cs.Agents) > 0 {
		fields["agents"] = cs.Agents
	}
	h := sha256.New()
	h.Write([]byte(cs.SHA256))
	h.Write([]byte{'\n'})
	h.Write(canonicalJSON(fields))
	return hex.EncodeToString(h.Sum(nil))
}

// DeployCommandDigest is the deploy_command_sha256 a PERMIT binds a provider exec deploy
// command by: the sha256, in hex, of the argv as a canonical JSON array of strings. Each
// argument stays one element, so ["a b"] and ["a", "b"] differ. An empty argv gives "".
func DeployCommandDigest(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	sum := sha256.Sum256(canonicalJSON(argv))
	return hex.EncodeToString(sum[:])
}

// canonicalJSON encodes v with sorted map keys, no HTML escaping and no trailing newline. It
// is only given maps and slices of strings and bools, which always encode.
func canonicalJSON(v any) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(out.Bytes(), "\n")
}

// ParseKey decodes a base64 key such as the one in GLASSOPS_PERMIT_KEY. It accepts standard
// base64, with or without padding, and rejects a key shorter than MinKeyBytes or with fewer
// than MinKeyDistinctBytes different byte values. The error never contains the key.
func ParseKey(b64 string) ([]byte, error) {
	b64 = strings.TrimSpace(b64)
	key, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		var rawErr error
		if key, rawErr = base64.RawStdEncoding.DecodeString(b64); rawErr != nil {
			return nil, errors.New("permit: the key is not valid base64")
		}
	}
	if err := checkKey(key); err != nil {
		return nil, fmt.Errorf("permit: %w", err)
	}
	return key, nil
}

// checkKey refuses a key shorter than MinKeyBytes or with fewer than MinKeyDistinctBytes
// different byte values. The error never contains the key.
func checkKey(key []byte) error {
	if len(key) < MinKeyBytes {
		return fmt.Errorf("the key is %d bytes, want at least %d", len(key), MinKeyBytes)
	}
	var seen [256]bool
	distinct := 0
	for _, b := range key {
		if !seen[b] {
			seen[b] = true
			distinct++
		}
	}
	if distinct < MinKeyDistinctBytes {
		return fmt.Errorf("the key has %d different byte values, want at least %d. Generate a random one, such as with openssl rand -base64 32", distinct, MinKeyDistinctBytes)
	}
	return nil
}

// hmacSigner signs with HMAC-SHA256.
type hmacSigner struct {
	key   []byte
	keyID string
}

// NewHMAC returns a signer that uses HMAC-SHA256 with key. A key ParseKey refuses, too short
// or with too few different byte values, gives a signer whose Sign and Verify always return
// an error, so a weak key never signs.
func NewHMAC(key []byte) Signer {
	sum := sha256.Sum256(key)
	return &hmacSigner{key: append([]byte(nil), key...), keyID: hex.EncodeToString(sum[:])[:8]}
}

func (h *hmacSigner) Alg() string   { return Algorithm }
func (h *hmacSigner) KeyID() string { return h.keyID }

func (h *hmacSigner) mac(canonical []byte) ([]byte, error) {
	if err := checkKey(h.key); err != nil {
		return nil, err
	}
	m := hmac.New(sha256.New, h.key)
	m.Write(canonical)
	return m.Sum(nil), nil
}

func (h *hmacSigner) Sign(canonical []byte) (string, error) {
	sum, err := h.mac(canonical)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sum), nil
}

func (h *hmacSigner) Verify(canonical []byte, value string) error {
	// Strict decoding, and the value must be exactly what Sign writes, so a signature has one
	// spelling: no other padding bits, no line breaks, no missing padding.
	got, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || base64.StdEncoding.EncodeToString(got) != value {
		return errors.New("the signature is not valid base64")
	}
	want, err := h.mac(canonical)
	if err != nil {
		return err
	}
	if !hmac.Equal(got, want) {
		return errors.New("the signature does not match")
	}
	return nil
}

// Write writes p to path as indented JSON, creating the directory.
func Write(path string, p Permit) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("permit: create dir: %w", err)
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("permit: encode: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("permit: write: %w", err)
	}
	return nil
}

// Read reads a PERMIT written by Write. A missing file returns an error that wraps the os
// error. A file with unknown fields or trailing data wraps ErrUnreadable, because fields
// outside the type are not covered by the signature.
func Read(path string) (Permit, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Permit{}, fmt.Errorf("permit: read: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p Permit
	if err := dec.Decode(&p); err != nil {
		return Permit{}, fmt.Errorf("%w: %s: %v", ErrUnreadable, path, err)
	}
	if dec.More() {
		return Permit{}, fmt.Errorf("%w: %s: trailing data", ErrUnreadable, path)
	}
	return p, nil
}
