package permit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/glassops-platform/glassops/internal/core/config"
)

// argvDomain starts the bytes ArgvDigest hashes. A v1.3 run text digest hashes a JSON array,
// which starts with [, so no argv digest can equal a run text digest.
const argvDomain = "argv:v1\n"

// argvDataDomain starts the bytes DataArgvDigest hashes.
const argvDataDomain = "argv:v2\n"

// DataArgvDigest is the value exec_commands_sha256 lists for an operation whose run is a list
// and takes data params: the sha256, in hex, of "argv:v2", a newline, and a canonical JSON
// object {"argv": [...], "data": {"<param>": "<sha256 of the file>"}}. The digest of each data
// file is part of what the PERMIT binds, so the command and its data cannot be told apart. An
// empty argv gives "".
func DataArgvDigest(argv []string, data map[string]string) string {
	if len(argv) == 0 {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(argvDataDomain))
	h.Write(canonicalJSON(map[string]any{"argv": argv, "data": data}))
	return hex.EncodeToString(h.Sum(nil))
}

// ArgvDigest is the value exec_commands_sha256 lists for an operation whose run is a list:
// the sha256, in hex, of "argv:v1", a newline, and the argv as a canonical JSON array of
// strings. Each argument stays one element. An empty argv gives "".
func ArgvDigest(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(argvDomain))
	h.Write(canonicalJSON(argv))
	return hex.EncodeToString(h.Sum(nil))
}

// ParamValue is one value a PERMIT records for an operation param. A file param also records
// the git blob of the file at the PERMIT's commit, so the file's contents are bound too. A data
// param records the SHA-256 of the file as gate read it. In JSON a plain value is a string, a
// file value is {"value": "...", "blob": "..."} and a data value is
// {"value": "...", "sha256": "..."}.
type ParamValue struct {
	Value  string
	Blob   string
	SHA256 string
}

type paramValueFile struct {
	Value  string `json:"value"`
	Blob   string `json:"blob,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// MarshalJSON writes a plain string, or an object when the value has a blob or a digest.
func (v ParamValue) MarshalJSON() ([]byte, error) {
	if v.Blob == "" && v.SHA256 == "" {
		return json.Marshal(v.Value)
	}
	return json.Marshal(paramValueFile(v))
}

// UnmarshalJSON reads a string, or an object with value and exactly one of blob and sha256.
// Any other field is refused, because it would not be covered the way the signer wrote it.
func (v *ParamValue) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '"' {
		*v = ParamValue{}
		return json.Unmarshal(data, &v.Value)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f paramValueFile
	if err := dec.Decode(&f); err != nil {
		return fmt.Errorf("a param value is a string, {value, blob} or {value, sha256}: %w", err)
	}
	if (f.Blob == "") == (f.SHA256 == "") {
		return errors.New("a param value object needs exactly one of blob and sha256")
	}
	*v = ParamValue(f)
	return nil
}

// Values returns the plain values of params, by param name.
func Values(params map[string]ParamValue) map[string]string {
	out := make(map[string]string, len(params))
	for k, v := range params {
		out[k] = v.Value
	}
	return out
}

// OperationCommand is what one operation runs, resolved from its config and values.
type OperationCommand struct {
	// Shell is the run text of a string run. Empty for a list run.
	Shell string
	// Argv is the resolved argument list of a list run. Nil for a string run.
	Argv []string
	// Digest is the exec_commands_sha256 entry that binds the command.
	Digest string
}

// ResolveOperation resolves op with params into the command it runs and the digest a PERMIT
// binds it by. A string run takes no params. A list run needs a value for each declared param,
// each one passing its limits, and no other value.
func ResolveOperation(op config.Operation, params map[string]ParamValue) (OperationCommand, error) {
	if !op.IsList() {
		if len(params) > 0 {
			return OperationCommand{}, errors.New("the operation's run is a string, which takes no params")
		}
		return OperationCommand{Shell: op.Run, Digest: ExecCommandDigest(op.Run)}, nil
	}
	argv, err := op.Command(Values(params))
	if err != nil {
		return OperationCommand{}, err
	}
	// Each param carries the proof its kind needs, and no other kind's.
	data := map[string]string{}
	for name, v := range params {
		decl := op.Params[name]
		switch {
		case decl.Data && !validSHA256(v.SHA256):
			return OperationCommand{}, fmt.Errorf("param %s is a data param and needs the SHA-256 of its file", name)
		case !decl.Data && v.SHA256 != "":
			return OperationCommand{}, fmt.Errorf("param %s is not a data param, so it records no SHA-256", name)
		case decl.Data && v.Blob != "":
			return OperationCommand{}, fmt.Errorf("param %s is a data param, so it records no git blob", name)
		case decl.Data:
			data[name] = v.SHA256
		}
	}
	if len(data) > 0 {
		return OperationCommand{Argv: argv, Digest: DataArgvDigest(argv, data)}, nil
	}
	return OperationCommand{Argv: argv, Digest: ArgvDigest(argv)}, nil
}

// validSHA256 reports whether s is 64 lower case hex digits.
func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// checkOperationParams refuses values recorded for an operation the PERMIT does not list.
func checkOperationParams(p Permit) error {
	for op := range p.OperationParams {
		if !slices.Contains(p.Operations, op) {
			return fmt.Errorf("%w: the permit records values for operation %q, which it does not list", ErrMismatch, op)
		}
	}
	return nil
}
