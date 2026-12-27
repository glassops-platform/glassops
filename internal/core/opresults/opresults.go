// Package opresults is the results statement of a read operation: a manifest of the files the
// command left in its output folder, tied to the read PERMIT it ran under. glassops op writes
// it after the command exits 0 and signs it with the read PERMIT's Sigstore identity, so a later
// job can show that the files it holds are the ones the PERMITted read wrote. glassops evidence
// verify-results checks a statement, its bundle and a folder together.
package opresults

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/glassops-platform/glassops/internal/core/permit"
)

// Schema names the statement format of a read for a pull request.
const Schema = "glassops.op-results/v1"

// SchemaDefaultBranch names the format of a read for the default branch. It has default_branch in
// place of pull_request, and always has run. It is a schema of its own, so a reader that knows
// only pull request reads refuses it by name.
const SchemaDefaultBranch = "glassops.op-results/v2"

// operationName is the rule for an operation name.
var operationName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// MaxFiles is the most files an output folder may hold. More stops signing.
const MaxFiles = 10000

// maxFiles is MaxFiles. Tests lower it.
var maxFiles = MaxFiles

// OutputEnv is the variable that holds the output folder's absolute path in a read operation's
// environment.
const OutputEnv = "GLASSOPS_OP_OUTPUT"

// StatementName is the statement's file name in the results folder for operation op.
func StatementName(op string) string { return "op." + op + ".results.json" }

// BundleName is the signature bundle's file name in the results folder for operation op.
func BundleName(op string) string { return "op." + op + ".results.sigstore.json" }

// OutputName is the output folder's name in the results folder for operation op.
func OutputName(op string) string { return "op." + op + ".out" }

// File is one file in the output folder.
type File struct {
	// Path is relative to the output folder, with / between parts.
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// PermitRef names the PERMIT the operation ran under.
type PermitRef struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// SHA256 is the SHA-256 of the PERMIT's canonical bytes, the bytes its signature covers.
	SHA256 string `json:"sha256"`
}

// Request is what the PERMIT bound for the operation: the command digest, and each param's
// value with its proof (a git blob for a file param, a SHA-256 for a data param).
type Request struct {
	ArgvSHA256 string                       `json:"argv_sha256"`
	Params     map[string]permit.ParamValue `json:"params,omitempty"`
}

// Target is the target the read ran on. Login is the login's name in glassops.yaml, never its
// username.
type Target struct {
	Name  string `json:"name"`
	ID    string `json:"id"`
	Login string `json:"login,omitempty"`
}

// PullRequest is the pull request the read was for, and the pull request's workflow run that
// requested it. RunID is the one the PERMIT binds. RunAttempt comes from the workflow_run event
// GitHub wrote for this job, and the PERMIT does not bind it.
type PullRequest struct {
	Number     int    `json:"number"`
	HeadSHA    string `json:"head_sha"`
	RunID      string `json:"run_id,omitempty"`
	RunAttempt string `json:"run_attempt,omitempty"`
}

// DefaultBranch is the build of the default branch the read was for: the branch, the commit the
// PERMIT binds, and the event that started the run.
type DefaultBranch struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
	Event  string `json:"event"`
}

// Run is the CI run the read itself ran in.
type Run struct {
	CI         string `json:"ci"`
	Repository string `json:"repository"`
	ID         string `json:"id"`
	Attempt    string `json:"attempt,omitempty"`
}

// Statement is the results statement. It has exactly one of PullRequest and DefaultBranch.
type Statement struct {
	Schema          string         `json:"schema"`
	Operation       string         `json:"operation"`
	GlassOpsVersion string         `json:"glassops_version"`
	Permit          PermitRef      `json:"permit"`
	Request         Request        `json:"request"`
	Target          Target         `json:"target"`
	PullRequest     *PullRequest   `json:"pull_request,omitempty"`
	DefaultBranch   *DefaultBranch `json:"default_branch,omitempty"`
	Run             *Run           `json:"run,omitempty"`
	StartedAt       time.Time      `json:"started_at"`
	FinishedAt      time.Time      `json:"finished_at"`
	ExitCode        int            `json:"exit_code"`
	Files           []File         `json:"files"`
}

// Canonical returns the bytes that are written and signed: the statement as JSON with keys
// sorted at every level, no insignificant whitespace, and times in UTC.
func Canonical(s Statement) ([]byte, error) {
	s.StartedAt, s.FinishedAt = s.StartedAt.UTC(), s.FinishedAt.UTC()
	if s.Files == nil {
		s.Files = []File{}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("opresults: encode: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, fmt.Errorf("opresults: encode: %w", err)
	}
	out, err := json.Marshal(generic)
	if err != nil {
		return nil, fmt.Errorf("opresults: encode: %w", err)
	}
	return out, nil
}

// Parse reads a statement. It refuses another schema and a statement whose bytes are not its
// own canonical form, because only canonical bytes are ever signed.
func Parse(data []byte) (Statement, error) {
	var s Statement
	if err := json.Unmarshal(data, &s); err != nil {
		return Statement{}, fmt.Errorf("the statement is not valid JSON: %w", err)
	}
	switch {
	case s.Schema != Schema && s.Schema != SchemaDefaultBranch:
		return Statement{}, fmt.Errorf("the statement's schema is %q, not %s or %s", s.Schema, Schema, SchemaDefaultBranch)
	case s.Schema == Schema && (s.PullRequest == nil || s.DefaultBranch != nil):
		return Statement{}, fmt.Errorf("a %s statement names the pull request it is for and nothing else, and this one does not", Schema)
	case s.Schema == SchemaDefaultBranch && (s.DefaultBranch == nil || s.PullRequest != nil || s.Run == nil):
		return Statement{}, fmt.Errorf("a %s statement names the default branch it is for and its run and no pull request, and this one does not", SchemaDefaultBranch)
	case s.DefaultBranch != nil && !slices.Contains(permit.DefaultBranchReadEvents, s.DefaultBranch.Event):
		return Statement{}, fmt.Errorf("the statement is for a run started by %q, which cannot ask for a read for the default branch", s.DefaultBranch.Event)
	case !operationName.MatchString(s.Operation):
		return Statement{}, fmt.Errorf("the statement's operation %q is not an operation name", s.Operation)
	case s.Permit.Kind != permit.KindRead:
		return Statement{}, fmt.Errorf("the statement names a PERMIT of kind %q, and only a read PERMIT has one", s.Permit.Kind)
	case s.ExitCode != 0:
		return Statement{}, fmt.Errorf("the statement records exit code %d, and only a command that exited 0 gets one", s.ExitCode)
	}
	canon, err := Canonical(s)
	if err != nil {
		return Statement{}, err
	}
	if !bytes.Equal(canon, data) {
		return Statement{}, errors.New("the statement is not in canonical form, so it is not the file glassops op wrote")
	}
	return s, nil
}

// Walk returns every file under dir, sorted by path, with its SHA-256 and size. dir must be a
// folder, not a link to one. A link, device, pipe or socket anywhere under it is an error, and
// so is more than MaxFiles files. It never follows a link.
func Walk(dir string) ([]File, error) {
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	var files []File
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !utf8.ValidString(rel) {
			// JSON would write it with replacement characters, and the statement could then
			// never match the folder.
			return fmt.Errorf("%q is not a UTF-8 name, so the folder is not signed", rel)
		}
		switch {
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file or a folder (%s), so the folder is not signed", rel, d.Type())
		}
		if len(files) == maxFiles {
			return fmt.Errorf("the folder holds more than %d files", maxFiles)
		}
		sum, size, err := hashFile(path)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		files = append(files, File{Path: rel, SHA256: sum, Size: size})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	if files == nil {
		files = []File{}
	}
	return files, nil
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// Compare lists how got differs from want: a file missing, a file added, or a file whose
// digest or size differs. It is empty when they match.
func Compare(want, got []File) []string {
	w := map[string]File{}
	for _, f := range want {
		w[f.Path] = f
	}
	g := map[string]File{}
	for _, f := range got {
		g[f.Path] = f
	}
	var out []string
	for _, f := range want {
		h, ok := g[f.Path]
		switch {
		case !ok:
			out = append(out, f.Path+" is missing")
		case h.SHA256 != f.SHA256 || h.Size != f.Size:
			out = append(out, fmt.Sprintf("%s differs: SHA-256 %s and %d bytes, and the statement says %s and %d bytes", f.Path, short(h.SHA256), h.Size, short(f.SHA256), f.Size))
		}
	}
	for _, f := range got {
		if _, ok := w[f.Path]; !ok {
			out = append(out, f.Path+" is not in the statement")
		}
	}
	return out
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
