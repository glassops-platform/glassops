// Package evidence copies what a governed run decided into one self-describing folder, so a CI
// can archive or publish it. It only reads the results directory and the PERMIT. It never logs
// in, never signs and never decides anything.
package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/glassops-platform/glassops/internal/core/opresults"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// Schema names the index.json format.
const Schema = "glassops.evidence/v1"

// IndexFile is the name of the index in the evidence folder.
const IndexFile = "index.json"

// The names the PERMIT's files take in the evidence folder.
const (
	PermitFile = "permit.json"
	// PayloadFile holds the exact bytes a Sigstore PERMIT signed. With BundleFile, anyone
	// can check the signature with cosign verify-blob and no GlassOps install.
	PayloadFile = "permit.payload.json"
	// BundleFile is the Sigstore bundle taken out of the PERMIT's signature.
	BundleFile = "permit.sigstore.json"
)

// Kinds of file in the index.
const (
	KindPermit  = "permit"
	KindPayload = "signed-payload"
	KindBundle  = "sigstore-bundle"
	KindResult  = "result"
	// KindData is a data param file a read PERMIT bound, such as the list of reads.
	KindData = "data"
	// KindReadResults is the results statement glassops op signed for a read operation, and
	// KindReadResultsBundle its signature bundle. The output folder itself is not copied.
	KindReadResults       = "read-results"
	KindReadResultsBundle = "read-results-bundle"
)

// Decisions the index records.
const (
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
	// DecisionNone means the run wrote no PERMIT, for example when it stopped before gate.
	DecisionNone = "none"
)

// engineResultSchema is the schema of the result file an exec command writes itself. The step
// result that read it already carries what it says, so the pack leaves it out, as report does.
const engineResultSchema = "glassops.engine-result/v1"

var (
	// ErrNothing means there was no result and no PERMIT, so there is nothing to pack.
	ErrNothing = errors.New("evidence: no results and no PERMIT found")
	// ErrNotEmpty means the output folder already holds files. A pack never mixes two runs.
	ErrNotEmpty = errors.New("evidence: the output folder is not empty")
	// ErrBadRun means the run name cannot be used as one folder name.
	ErrBadRun = errors.New("evidence: the run name may hold only letters, digits, dot, dash and underscore")
)

var runPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidRun reports whether name can be the run's folder name.
func ValidRun(name string) bool { return runPattern.MatchString(name) }

// CI is where the run came from, as far as the CI says.
type CI struct {
	Name       string `json:"name"`
	Repository string `json:"repository,omitempty"`
	Ref        string `json:"ref,omitempty"`
	Event      string `json:"event,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	RunAttempt string `json:"run_attempt,omitempty"`
}

// Target names the target the run was for. The org Id is not repeated here. It stays in the
// PERMIT, which is copied as signed.
type Target struct {
	Name       string `json:"name"`
	Tier       string `json:"tier,omitempty"`
	Kind       string `json:"kind,omitempty"`
	KindSource string `json:"kind_source,omitempty"`
}

// PermitSummary is what the index says about the PERMIT, so a reader can sort runs without
// opening it.
type PermitSummary struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	Allow        bool      `json:"allow"`
	IssuedAt     time.Time `json:"issued_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	SignatureAlg string    `json:"signature_alg"`
}

// DataFile is a data param file a read PERMIT bound, copied into the folder as File.
type DataFile struct {
	Operation string `json:"operation"`
	Param     string `json:"param"`
	// File is the name in the evidence folder.
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// ReadSummary is what the index says about a read PERMIT: the pull request or the default branch
// build it served, the read-only proof and the data files, so a reader sees what was read and
// for whom.
type ReadSummary struct {
	PullRequest   *permit.PullRequest   `json:"pull_request,omitempty"`
	DefaultBranch *permit.DefaultBranch `json:"default_branch,omitempty"`
	ReadOnly      permit.ReadOnly       `json:"read_only"`
	Data          []DataFile            `json:"data,omitempty"`
}

// File is one file in the evidence folder.
type File struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Step   string `json:"step,omitempty"`
	Status string `json:"status,omitempty"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Skipped is a file in the results directory the pack did not copy, and why.
type Skipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Index is index.json.
type Index struct {
	Schema          string         `json:"schema"`
	GlassOpsVersion string         `json:"glassops_version"`
	Created         time.Time      `json:"created"`
	Run             string         `json:"run"`
	CI              CI             `json:"ci"`
	Commit          string         `json:"commit,omitempty"`
	Target          *Target        `json:"target,omitempty"`
	Decision        string         `json:"decision"`
	Permit          *PermitSummary `json:"permit,omitempty"`
	// Read is set for a read PERMIT.
	Read *ReadSummary `json:"read,omitempty"`
	// Status is the worst status among the step results: error, then fail, then pass. It
	// is empty when the pack holds no step result.
	Status  string    `json:"status,omitempty"`
	Files   []File    `json:"files"`
	Skipped []Skipped `json:"skipped,omitempty"`
}

// Options say what to pack and where.
type Options struct {
	// ResultsDir is the folder of step results.
	ResultsDir string
	// PermitPath is the PERMIT. A missing file means the run wrote none.
	PermitPath string
	// OutDir is the evidence folder. It must not exist or must be empty.
	OutDir string
	// Run names the run in the index.
	Run string
	CI  CI
	// Dir is the project dir. A read PERMIT's data files are read from under it.
	Dir string
	// Commit is the CI commit. When it is empty the PERMIT's commit is used.
	Commit  string
	Version string
	Now     func() time.Time
}

type entry struct {
	file    File
	data    []byte
	started time.Time
}

// Pack writes the evidence folder and returns its index. It writes the files first and the
// index last, so a folder with an index is complete.
func Pack(o Options) (*Index, error) {
	if !ValidRun(o.Run) {
		return nil, fmt.Errorf("%w: %q", ErrBadRun, o.Run)
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	if err := checkEmpty(o.OutDir); err != nil {
		return nil, err
	}

	idx := &Index{
		Schema:          Schema,
		GlassOpsVersion: o.Version,
		Created:         now().UTC(),
		Run:             o.Run,
		CI:              o.CI,
		Commit:          o.Commit,
		Decision:        DecisionNone,
		Files:           []File{},
	}

	results, err := packResults(o.ResultsDir, idx)
	if err != nil {
		return nil, err
	}

	var permitEntries []entry
	if o.PermitPath != "" {
		if _, err := os.Stat(o.PermitPath); err == nil {
			es, err := packPermit(o.PermitPath, o.Dir, idx, firstStarted(results))
			if err != nil {
				return nil, err
			}
			permitEntries = es
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("evidence: read the PERMIT: %w", err)
		}
	}
	if len(permitEntries) == 0 && len(results) == 0 {
		return nil, ErrNothing
	}

	if idx.Target == nil {
		for _, e := range results {
			if t := targetOf(e.data); t != "" {
				idx.Target = &Target{Name: t}
				break
			}
		}
	}
	idx.Status = worst(results)

	all := append(permitEntries, results...)
	seen := map[string]bool{IndexFile: true}
	for _, e := range all {
		if seen[e.file.Name] {
			return nil, fmt.Errorf("evidence: two files would be named %s", e.file.Name)
		}
		seen[e.file.Name] = true
	}

	for _, e := range all {
		idx.Files = append(idx.Files, e.file)
	}
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("evidence: encode the index: %w", err)
	}
	all = append(all, entry{file: File{Name: IndexFile}, data: append(data, '\n')})
	if err := writeFolder(o.OutDir, all); err != nil {
		return nil, err
	}
	return idx, nil
}

// writeFolder writes every file into a new folder next to dir and then renames it to dir, so
// dir either stays as it was or holds every file. A failed write removes the new folder, so a
// retry is not refused as "not empty". dir is empty or missing, which Pack checked.
func writeFolder(dir string, files []entry) error {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("evidence: create %s: %w", parent, err)
	}
	tmp, err := os.MkdirTemp(parent, "."+filepath.Base(dir)+".tmp-")
	if err != nil {
		return fmt.Errorf("evidence: create a folder in %s: %w", parent, err)
	}
	done := false
	defer func() {
		if !done {
			_ = os.RemoveAll(tmp)
		}
	}()
	// MkdirTemp makes the folder readable by its owner only. Evidence is for others to read.
	if err := os.Chmod(tmp, 0o755); err != nil {
		return fmt.Errorf("evidence: %w", err)
	}
	for _, e := range files {
		if err := os.WriteFile(filepath.Join(tmp, e.file.Name), e.data, 0o644); err != nil {
			return fmt.Errorf("evidence: write %s: %w", e.file.Name, err)
		}
	}
	// An empty dir is in the way of the rename on Windows. os.Remove never removes a folder
	// that holds files.
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("evidence: %w", err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return fmt.Errorf("evidence: move the evidence into %s: %w", dir, err)
	}
	done = true
	return nil
}

// checkEmpty refuses an output folder that already holds anything, so a pack never mixes the
// files of two runs and never deletes what is there.
func checkEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("evidence: read %s: %w", dir, err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("%w: %s", ErrNotEmpty, dir)
	}
	return nil
}

// packPermit reads the PERMIT strictly and returns its files: the PERMIT byte for byte, and
// for a Sigstore PERMIT the signed payload and the bundle as well. A PERMIT left by an earlier
// run is not this run's evidence. One for another commit, or issued before this run's first
// step started, is listed as skipped and returns no files. first is zero when there are no
// results to compare with. A PERMIT that cannot be read is listed as skipped too, so the step
// results of a broken run are still packed.
func packPermit(path, dir string, idx *Index, first time.Time) ([]entry, error) {
	name := filepath.Base(path)
	p, err := permit.Read(path)
	if err != nil {
		idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: "it is not a readable PERMIT: " + strings.TrimPrefix(err.Error(), "permit: ")})
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("evidence: read the PERMIT: %w", err)
	}
	if idx.Commit != "" && p.Commit != idx.Commit {
		idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: fmt.Sprintf("the PERMIT is for commit %s, not this run's commit %s, so an earlier run left it", p.Commit, idx.Commit)})
		return nil, nil
	}
	// The PERMIT's times may be whole seconds, so the step start is cut to the second too.
	if !first.IsZero() && p.IssuedAt.Before(first.Truncate(time.Second)) {
		idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: fmt.Sprintf("the PERMIT was issued at %s, before this run's first step started at %s, so an earlier run left it", p.IssuedAt.UTC().Format(time.RFC3339), first.UTC().Format(time.RFC3339))})
		return nil, nil
	}
	idx.Permit = &PermitSummary{
		ID:           p.ID,
		Kind:         p.KindOf(),
		Allow:        p.Allow,
		IssuedAt:     p.IssuedAt.UTC(),
		ExpiresAt:    p.ExpiresAt.UTC(),
		SignatureAlg: p.Signature.Alg,
	}
	idx.Decision = DecisionDeny
	if p.Allow {
		idx.Decision = DecisionAllow
	}
	idx.Target = &Target{Name: p.Target.Name, Tier: p.Target.Tier, Kind: p.Target.Kind, KindSource: p.Target.KindSource}
	if idx.Commit == "" {
		idx.Commit = p.Commit
	}

	out := []entry{newEntry(PermitFile, KindPermit, raw)}
	if p.KindOf() == permit.KindRead {
		out = append(out, packRead(p, dir, idx)...)
	}
	if p.Signature.Alg != permit.SigstoreAlgorithm {
		return out, nil
	}
	bundle, err := base64.StdEncoding.DecodeString(p.Signature.Value)
	if err != nil || len(bundle) == 0 {
		// The PERMIT is still the run's decision. With no bundle there is nothing to check it
		// with, and the index says so.
		idx.Skipped = append(idx.Skipped, Skipped{Name: BundleFile, Reason: "the PERMIT's Sigstore signature is empty or not valid base64, so there is no bundle to check it with"})
		return out, nil
	}
	payload, err := permit.Canonical(p)
	if err != nil {
		return nil, fmt.Errorf("evidence: rebuild the signed payload: %w", err)
	}
	return append(out, newEntry(PayloadFile, KindPayload, payload), newEntry(BundleFile, KindBundle, bundle)), nil
}

// packRead records a read PERMIT's pull request and read-only proof in the index and copies
// each data param file it bound. A file that is missing, or whose digest differs from the one
// the PERMIT recorded, is listed as skipped and not copied, because it is not what was read.
func packRead(p permit.Permit, dir string, idx *Index) []entry {
	if (p.PullRequest == nil && p.DefaultBranch == nil) || p.ReadOnly == nil {
		return nil
	}
	sum := &ReadSummary{PullRequest: p.PullRequest, DefaultBranch: p.DefaultBranch, ReadOnly: *p.ReadOnly}
	var out []entry
	ops := make([]string, 0, len(p.OperationParams))
	for op := range p.OperationParams {
		ops = append(ops, op)
	}
	sort.Strings(ops)
	for _, op := range ops {
		params := p.OperationParams[op]
		names := make([]string, 0, len(params))
		for n := range params {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			v := params[n]
			if v.SHA256 == "" {
				continue
			}
			name := "data." + op + "." + n
			rel := filepath.Join(dir, filepath.FromSlash(v.Value))
			data, err := readData(dir, rel)
			switch {
			case err != nil:
				idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: fmt.Sprintf("the data file %s cannot be read: %v", v.Value, err)})
				continue
			case hexSum(data) != v.SHA256:
				idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: fmt.Sprintf("the data file %s differs from the digest the PERMIT bound, so it is not what was read", v.Value)})
				continue
			}
			e := newEntry(name, KindData, data)
			out = append(out, e)
			sum.Data = append(sum.Data, DataFile{Operation: op, Param: n, File: name, SHA256: v.SHA256})
		}
	}
	idx.Read = sum
	return out
}

// maxDataFile is the most a data file copied into the evidence folder may hold.
const maxDataFile = 16 << 20

// readData reads a regular file under dir, refusing a symbolic link and a file that is over
// maxDataFile.
func readData(dir, path string) ([]byte, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if rel, err := filepath.Rel(root, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("it is outside the project dir")
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxDataFile {
		return nil, errors.New("it is not a regular file of a size the pack takes")
	}
	return os.ReadFile(real)
}

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// resultsBundleSuffix ends the name of a read operation's results statement bundle.
const resultsBundleSuffix = ".results.sigstore.json"

// packResults reads every *.json in dir. Step results are copied, oldest first. An exec
// command's own result file is left out. Anything else is listed as skipped, so the index
// shows that it was there.
func packResults(dir string, idx *Index) ([]entry, error) {
	// ReadDir, not Glob, so a folder name with [ or * in it is not read as a pattern. It
	// returns the entries sorted by name.
	dirents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("evidence: list results: %w", err)
	}
	var out []entry
	for _, de := range dirents {
		name := de.Name()
		if !de.Type().IsRegular() || !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: "it cannot be read"})
			continue
		}
		if strings.HasPrefix(name, "op.") && strings.HasSuffix(name, resultsBundleSuffix) {
			// A Sigstore bundle has no schema field.
			out = append(out, newEntry(name, KindReadResultsBundle, data))
			continue
		}
		var head struct {
			Schema string `json:"schema"`
		}
		if err := json.Unmarshal(data, &head); err != nil {
			idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: "it is not valid JSON"})
			continue
		}
		switch head.Schema {
		case run.Schema:
			var r run.Result
			if err := json.Unmarshal(data, &r); err != nil {
				idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: "it is not a valid result"})
				continue
			}
			e := newEntry(name, KindResult, data)
			e.file.Step = r.Step
			e.file.Status = string(r.Status)
			e.started = r.Started
			out = append(out, e)
		case opresults.Schema, opresults.SchemaDefaultBranch:
			if _, err := opresults.Parse(data); err != nil {
				idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: "it is not a results statement glassops op wrote: " + err.Error()})
				continue
			}
			out = append(out, newEntry(name, KindReadResults, data))
		case engineResultSchema:
			// The step result that read it carries what it says.
		case permit.Schema:
			idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: "a PERMIT in the results directory, the pack takes the PERMIT from --permit"})
		default:
			idx.Skipped = append(idx.Skipped, Skipped{Name: name, Reason: fmt.Sprintf("unknown schema %q", head.Schema)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.started.Equal(b.started) {
			return a.started.Before(b.started)
		}
		return a.file.Step < b.file.Step
	})
	return out, nil
}

func newEntry(name, kind string, data []byte) entry {
	sum := sha256.Sum256(data)
	return entry{file: File{Name: name, Kind: kind, Bytes: len(data), SHA256: hex.EncodeToString(sum[:])}, data: data}
}

// firstStarted is the earliest start among the results, or zero with none.
func firstStarted(results []entry) time.Time {
	var first time.Time
	for _, e := range results {
		if !e.started.IsZero() && (first.IsZero() || e.started.Before(first)) {
			first = e.started
		}
	}
	return first
}

// targetOf reads the target name of a step result.
func targetOf(data []byte) string {
	var r struct {
		Target string `json:"target"`
	}
	if json.NewDecoder(bytes.NewReader(data)).Decode(&r) != nil {
		return ""
	}
	return r.Target
}

// worst is error, then fail, then pass, as report counts it. It is empty with no results.
func worst(results []entry) string {
	if len(results) == 0 {
		return ""
	}
	w := run.StatusPass
	for _, e := range results {
		switch run.Status(e.file.Status) {
		case run.StatusError:
			return string(run.StatusError)
		case run.StatusFail:
			w = run.StatusFail
		}
	}
	return string(w)
}
