package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/permit"
)

// factPermitParams starts the fact key of each operation param value gate --ops binds:
// permit.params.<operation>.<param>.
const factPermitParams = "permit.params."

// opBinding is one operation gate --ops binds: its command, resolved with its values, and the
// values the PERMIT records. params is nil for an operation that takes none.
type opBinding struct {
	name   string
	cmd    permit.OperationCommand
	params map[string]permit.ParamValue
}

// parseParamFlags reads the --param flags of gate --ops. Each is <operation>.<param>=<value>,
// or <param>=<value> when --ops names one operation. The value is everything after the first =.
// It returns the values by operation, then by param.
func parseParamFlags(flags, names []string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for _, f := range flags {
		key, value, ok := strings.Cut(f, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("--param %q is not <operation>.<param>=<value>", f)
		}
		op, param, dotted := strings.Cut(key, ".")
		if !dotted {
			if len(names) != 1 {
				return nil, fmt.Errorf("--param %s: --ops names more than one operation, so write <operation>.%s=<value>", key, key)
			}
			op, param = names[0], key
		}
		if op == "" || param == "" {
			return nil, fmt.Errorf("--param %q is not <operation>.<param>=<value>", f)
		}
		if !slices.Contains(names, op) {
			return nil, fmt.Errorf("--param %s.%s: operation %s is not named by --ops", op, param, op)
		}
		if out[op] == nil {
			out[op] = map[string]string{}
		}
		if _, dup := out[op][param]; dup {
			return nil, fmt.Errorf("--param %s.%s is given more than once", op, param)
		}
		out[op][param] = value
	}
	return out, nil
}

// bindOperations resolves each named operation with the values from --param, or the param's
// default when none is given. Every value must pass its limits, and a file value must be a
// file tracked in git at commit whose copy in the working tree is the committed one. Any
// problem is an error, so gate stops before any rule runs and writes no PERMIT.
func (app *App) bindOperations(g *globals, cfg *config.Config, names []string, given map[string]map[string]string, commit string) ([]opBinding, error) {
	var out []opBinding
	for _, name := range names {
		op := cfg.Operations[name]
		vals := given[name]
		if len(op.Params) == 0 {
			if len(vals) > 0 {
				return nil, fmt.Errorf("--param %s.%s: operation %s takes no params", name, sortedNames(vals)[0], name)
			}
			cmd, err := permit.ResolveOperation(op, nil)
			if err != nil {
				return nil, fmt.Errorf("operation %s: %w", name, err)
			}
			out = append(out, opBinding{name: name, cmd: cmd})
			continue
		}
		declared := sortedNames(op.Params)
		for _, p := range sortedNames(vals) {
			if _, ok := op.Params[p]; !ok {
				return nil, fmt.Errorf("--param %s.%s: operation %s has no param %s. It declares %s", name, p, name, p, strings.Join(declared, ", "))
			}
		}
		params := map[string]permit.ParamValue{}
		for _, p := range declared {
			limits := op.Params[p]
			v, ok := vals[p]
			source := "--param " + name + "." + p
			if !ok {
				if limits.Default == nil {
					return nil, fmt.Errorf("operation %s needs --param %s.%s=<value>, because the param has no default", name, name, p)
				}
				v, source = *limits.Default, "the default of "+name+"."+p
			}
			if err := limits.CheckValue(v); err != nil {
				return nil, fmt.Errorf("%s: %w", source, err)
			}
			pv := permit.ParamValue{Value: v}
			if limits.File {
				if commit == "" {
					return nil, fmt.Errorf("%s names a file, and the CI reported no commit to find it at", source)
				}
				blob, err := app.fileBlob(g, commit, v)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", source, err)
				}
				pv.Blob = blob
			}
			if limits.Data {
				sum, err := dataDigest(g.dir, v, limits)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", source, err)
				}
				pv.SHA256 = sum
			}
			params[p] = pv
		}
		cmd, err := permit.ResolveOperation(op, params)
		if err != nil {
			return nil, fmt.Errorf("operation %s: %w", name, err)
		}
		out = append(out, opBinding{name: name, cmd: cmd, params: params})
	}
	return out, nil
}

// fileBlob returns the git blob of the regular file path at rev, after checking that the file
// in the working tree is that blob. path is relative to the project dir. A path that is not a
// regular file tracked at rev, or whose working copy differs, is an error.
func (app *App) fileBlob(g *globals, rev, path string) (string, error) {
	out, err := app.Run(g.dir, "git", "ls-tree", "-z", rev, "--", path)
	if err != nil {
		return "", fmt.Errorf("git ls-tree failed, so file %s cannot be shown to be tracked at %s", path, short(rev))
	}
	entry := strings.TrimSuffix(string(out), "\x00")
	meta, got, _ := strings.Cut(entry, "\t")
	if entry == "" || got != path {
		return "", fmt.Errorf("file %s is not tracked in git at %s", path, short(rev))
	}
	f := strings.Fields(meta)
	if len(f) != 3 || f[1] != "blob" || (f[0] != "100644" && f[0] != "100755") {
		return "", fmt.Errorf("file %s at %s is not a regular file", path, short(rev))
	}
	blob := f[2]
	// --no-filters hashes the file's raw bytes, so a checkout that converts line endings or
	// runs a clean filter on it does not pass as the committed blob.
	out, err = app.Run(g.dir, "git", "hash-object", "--no-filters", "--", path)
	if err != nil {
		return "", fmt.Errorf("git hash-object failed, so the working copy of file %s cannot be read", path)
	}
	if strings.TrimSpace(string(out)) != blob {
		return "", fmt.Errorf("file %s in the working tree differs from %s. Its bytes must equal the committed file, so a checkout that converts its line endings is refused", path, short(rev))
	}
	return blob, nil
}

// dataDigest reads the data file rel under dir and returns its SHA-256, in hex. The file need
// not be tracked in git. It must be a regular file inside dir that is no larger than the
// param's max_bytes, and valid JSON when the param's format is json. A symbolic link, to a file
// outside dir or inside it, is refused, so a link cannot make a path name other bytes than the
// ones read.
func dataDigest(dir, rel string, limits config.Param) (string, error) {
	data, err := readDataFile(dir, rel, limits.MaxBytes)
	if err != nil {
		return "", err
	}
	if limits.Format == config.DataFormatJSON && !json.Valid(data) {
		return "", fmt.Errorf("data file %s is not valid JSON", rel)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// readDataFile reads the regular file rel under dir, refusing a symbolic link anywhere on its
// path, a file outside dir and a file larger than max bytes.
func readDataFile(dir, rel string, max int) ([]byte, error) {
	if err := config.CheckFilePath(rel); err != nil {
		return nil, err
	}
	full := filepath.Join(dir, filepath.FromSlash(rel))
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("data file %s: %v", rel, err)
	}
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		return nil, fmt.Errorf("data file %s: %v", rel, errors.Unwrap(err))
	}
	if r, err := filepath.Rel(root, real); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.Clean(real) != filepath.Join(root, filepath.FromSlash(rel)) {
		return nil, fmt.Errorf("data file %s reaches outside the project dir through a link", rel)
	}
	// The file is opened once, without following a link where the platform can say so, and the
	// open handle is what is checked and read. A path swapped for a link after the open changes
	// nothing, and one swapped before it is refused by the flag or by the same-file check.
	pre, err := os.Lstat(full)
	if err != nil {
		return nil, fmt.Errorf("data file %s: %w", rel, errors.Unwrap(err))
	}
	if !pre.Mode().IsRegular() {
		return nil, fmt.Errorf("data file %s is not a regular file, and a symbolic link is refused", rel)
	}
	f, err := os.OpenFile(full, os.O_RDONLY|noFollowFlag, 0)
	if err != nil {
		return nil, fmt.Errorf("data file %s: cannot be opened, or is a link", rel)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(pre, st) {
		return nil, fmt.Errorf("data file %s changed while it was opened, or is not a regular file", rel)
	}
	if st.Size() > int64(max) {
		return nil, fmt.Errorf("data file %s is %d bytes, and max_bytes is %d", rel, st.Size(), max)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, fmt.Errorf("data file %s: cannot be read", rel)
	}
	if len(data) > max {
		return nil, fmt.Errorf("data file %s is more than max_bytes %d", rel, max)
	}
	return data, nil
}

// stageDataParams copies each data file of op into a private directory, checks the copy against
// the SHA-256 the PERMIT bound, and returns the copies' paths by param name. The command is given
// the copy, so a file swapped after the check cannot reach it. cleanup removes the directory, and
// is safe to call more than once. On an error nothing is left behind.
func stageDataParams(dir, opName string, op config.Operation, ps map[string]permit.ParamValue) (paths map[string]string, cleanup func(), err error) {
	cleanup = func() {}
	names := op.DataParams()
	if len(names) == 0 {
		return nil, cleanup, nil
	}
	tmp, err := os.MkdirTemp("", "glassops-data-")
	if err != nil {
		return nil, cleanup, fmt.Errorf("data params: cannot make a private directory: %v", err)
	}
	if err := os.Chmod(tmp, 0o700); err != nil && runtime.GOOS != "windows" {
		_ = os.RemoveAll(tmp)
		return nil, cleanup, fmt.Errorf("data params: cannot protect the private directory: %v", err)
	}
	cleanup = func() { _ = os.RemoveAll(tmp) }
	paths = map[string]string{}
	for _, name := range names {
		v, ok := ps[name]
		if !ok || v.SHA256 == "" {
			cleanup()
			return nil, func() {}, fmt.Errorf("%w: the permit records no SHA-256 for data param %s.%s", permit.ErrMismatch, opName, name)
		}
		data, err := readDataFile(dir, v.Value, op.Params[name].MaxBytes)
		if err == nil && op.Params[name].Format == config.DataFormatJSON && !json.Valid(data) {
			err = fmt.Errorf("data file %s is not valid JSON", v.Value)
		}
		if err == nil {
			if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != v.SHA256 {
				err = fmt.Errorf("%w: data file %s is SHA-256 %s, and the PERMIT bound %s", permit.ErrMismatch, v.Value, short(hex.EncodeToString(sum[:])), short(v.SHA256))
			}
		}
		if err == nil {
			path := filepath.Join(tmp, name+".json")
			if err = os.WriteFile(path, data, 0o600); err == nil {
				paths[name] = path
			}
		}
		if err != nil {
			cleanup()
			return nil, func() {}, err
		}
	}
	return paths, cleanup, nil
}

// checkDataParams checks, for each data param of op, that the file now holds the bytes whose
// SHA-256 the PERMIT recorded. A changed, missing or oversize file refuses the run.
func checkDataParams(g *globals, opName string, op config.Operation, ps map[string]permit.ParamValue) error {
	for _, name := range op.DataParams() {
		v, ok := ps[name]
		if !ok || v.SHA256 == "" {
			return fmt.Errorf("%w: the permit records no SHA-256 for data param %s.%s", permit.ErrMismatch, opName, name)
		}
		sum, err := dataDigest(g.dir, v.Value, op.Params[name])
		if err != nil {
			return err
		}
		if sum != v.SHA256 {
			return fmt.Errorf("%w: data file %s is SHA-256 %s, and the PERMIT bound %s", permit.ErrMismatch, v.Value, short(sum), short(v.SHA256))
		}
	}
	return nil
}

// execDigests returns the digests of the bindings' commands, sorted and without repeats.
func execDigests(bs []opBinding) []string {
	var out []string
	for _, b := range bs {
		if b.cmd.Digest != "" && !slices.Contains(out, b.cmd.Digest) {
			out = append(out, b.cmd.Digest)
		}
	}
	slices.Sort(out)
	return out
}

// operationParams is the operation_params block of the PERMIT: the values of each binding
// that takes params, or nil when none does.
func operationParams(bs []opBinding) map[string]map[string]permit.ParamValue {
	var out map[string]map[string]permit.ParamValue
	for _, b := range bs {
		if len(b.params) == 0 {
			continue
		}
		if out == nil {
			out = map[string]map[string]permit.ParamValue{}
		}
		out[b.name] = b.params
	}
	return out
}

// plainParams is operation_params with each value as plain text, for a result's facts.
func plainParams(in map[string]map[string]permit.ParamValue) map[string]map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(in))
	for op, ps := range in {
		out[op] = permit.Values(ps)
	}
	return out
}

// argvText shows an argument list as a JSON array, so each argument's bounds are plain to see.
func argvText(argv []string) string {
	data, err := json.Marshal(argv)
	if err != nil {
		return strings.Join(argv, " ")
	}
	return string(data)
}

// paramsText shows the values of one operation as name=value pairs in name order, with the
// blob of a file value.
func paramsText(ps map[string]permit.ParamValue) string {
	var parts []string
	for _, name := range sortedNames(ps) {
		v := ps[name]
		s := fmt.Sprintf("%s=%q", name, v.Value)
		if v.Blob != "" {
			s += " (blob " + short(v.Blob) + ")"
		}
		if v.SHA256 != "" {
			s += " (sha256 " + short(v.SHA256) + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

// checkFileParams checks, for each file param of op, that the file at HEAD and in the working
// tree is the blob the PERMIT records. The tree check has already tied HEAD to the PERMIT's
// commit.
func (app *App) checkFileParams(g *globals, opName string, op config.Operation, ps map[string]permit.ParamValue) error {
	for _, name := range op.FileParams() {
		v, ok := ps[name]
		if !ok || v.Blob == "" {
			return fmt.Errorf("%w: the permit records no blob for file param %s.%s", permit.ErrMismatch, opName, name)
		}
		blob, err := app.fileBlob(g, "HEAD", v.Value)
		if err != nil {
			return err
		}
		if blob != v.Blob {
			return fmt.Errorf("file %s at HEAD is blob %s, and the PERMIT bound blob %s", v.Value, short(blob), short(v.Blob))
		}
	}
	return nil
}

// sortedNames returns the keys of m, sorted.
func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// batchUnsafe are the characters cmd.exe reads as syntax, or that break its argument quoting,
// when Windows runs a .cmd or .bat file. Go cannot escape them for cmd.exe.
const batchUnsafe = "\"%&|<>^!()\r\n\t"

// batchArgProblem returns an error naming the first argument after the program that holds a
// character from batchUnsafe, and the character, or nil when none does.
func batchArgProblem(argv []string) error {
	for i := 1; i < len(argv); i++ {
		if j := strings.IndexAny(argv[i], batchUnsafe); j >= 0 {
			r, _ := utf8.DecodeRuneInString(argv[i][j:])
			return fmt.Errorf("run[%d] holds %q, and %s is a .cmd or .bat file, which Windows runs through cmd.exe, where that character is syntax. Keep the character out of the value, or run a program that is not a batch file", i, r, argv[0])
		}
	}
	return nil
}

// The platform and the program lookup checkBatchArgv uses. Tests replace them.
var (
	argvGOOS     = runtime.GOOS
	argvLookPath = exec.LookPath
)

// checkBatchArgv refuses, on Windows only, an argument list whose program resolves to a .cmd or
// .bat file when any later argument holds a character from batchUnsafe. Windows runs a batch
// file through cmd.exe, which would read such a character as syntax, so a value could run a
// command of its own. A relative program path is resolved from dir, as the run does. A program
// that cannot be found passes here, and the run reports that it cannot start.
func checkBatchArgv(dir string, argv []string) error {
	if argvGOOS != "windows" || len(argv) == 0 {
		return nil
	}
	prog := argv[0]
	if strings.ContainsAny(prog, `/\`) && !filepath.IsAbs(prog) {
		prog = filepath.Join(dir, prog)
	}
	path, err := argvLookPath(prog)
	if err != nil {
		return nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".cmd", ".bat":
		return batchArgProblem(argv)
	}
	return nil
}
