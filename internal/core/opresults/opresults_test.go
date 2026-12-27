package opresults

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/schemas"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWalkListsEveryFileInPathOrder(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "results.json", `{"a":1}`)
	write(t, dir, "a/b.txt", "b")
	write(t, dir, "a.txt", "")
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Walk(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []File{
		{Path: "a.txt", SHA256: sum(""), Size: 0},
		{Path: "a/b.txt", SHA256: sum("b"), Size: 1},
		{Path: "results.json", SHA256: sum(`{"a":1}`), Size: 7},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("file %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	empty, err := Walk(t.TempDir())
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("an empty folder: %v %v", empty, err)
	}
}

func TestWalkRefuses(t *testing.T) {
	if _, err := Walk(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing folder was walked")
	}
	file := filepath.Join(t.TempDir(), "f")
	write(t, filepath.Dir(file), "f", "x")
	if _, err := Walk(file); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Fatalf("a file as the folder: %v", err)
	}

	old := maxFiles
	t.Cleanup(func() { maxFiles = old })
	maxFiles = 2
	dir := t.TempDir()
	for _, n := range []string{"1", "2", "3"} {
		write(t, dir, n, n)
	}
	if _, err := Walk(dir); err == nil || !strings.Contains(err.Error(), "more than 2 files") {
		t.Fatalf("too many files: %v", err)
	}
	maxFiles = old

	link := t.TempDir()
	write(t, link, "real.txt", "r")
	if err := os.Symlink(filepath.Join(link, "real.txt"), filepath.Join(link, "link.txt")); err != nil {
		t.Skipf("cannot make a symbolic link here: %v", err)
	}
	if _, err := Walk(link); err == nil || !strings.Contains(err.Error(), "link.txt is not a regular file") {
		t.Fatalf("a link: %v", err)
	}
}

func statement() Statement {
	return Statement{
		Schema:          Schema,
		Operation:       "site-read",
		GlassOpsVersion: "1.7.0",
		Permit:          PermitRef{ID: "abc", Kind: permit.KindRead, SHA256: sum("permit")},
		Request: Request{ArgvSHA256: sum("argv"), Params: map[string]permit.ParamValue{
			"reads": {Value: "artifacts/reads.json", SHA256: sum("reads")},
			"site":  {Value: "home"},
		}},
		Target:      Target{Name: "prod", ID: "00D000000000001AAA", Login: "site-build"},
		PullRequest: &PullRequest{Number: 7, HeadSHA: "abcdef", RunID: "4242", RunAttempt: "2"},
		Run:         &Run{CI: "github", Repository: "acme/app", ID: "99", Attempt: "1"},
		StartedAt:   time.Date(2026, 12, 16, 10, 0, 0, 0, time.FixedZone("x", 3600)),
		FinishedAt:  time.Date(2026, 12, 16, 9, 0, 42, 0, time.UTC),
		Files:       []File{{Path: "results.json", SHA256: sum("r"), Size: 1}},
	}
}

func TestCanonicalRoundTripsAndMatchesTheSchema(t *testing.T) {
	canon, err := Canonical(statement())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(canon, []byte(`"started_at":"2026-12-16T09:00:00Z"`)) || bytes.Contains(canon, []byte("\n")) {
		t.Fatalf("not canonical: %s", canon)
	}
	if !bytes.HasPrefix(canon, []byte(`{"exit_code":0,"files":[`)) {
		t.Fatalf("keys are not sorted: %s", canon)
	}
	got, err := Parse(canon)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Canonical(got)
	if !bytes.Equal(again, canon) {
		t.Fatalf("round trip changed the bytes:\n%s\n%s", canon, again)
	}

	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemas.OpResults))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("op-results.json", doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile("op-results.json")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(canon))
	if err != nil {
		t.Fatal(err)
	}
	if err := sch.Validate(inst); err != nil {
		t.Fatalf("schema: %v", err)
	}
	// An empty folder still writes a files list.
	s := statement()
	s.Files, s.Run = nil, nil
	canon, _ = Canonical(s)
	inst, _ = jsonschema.UnmarshalJSON(bytes.NewReader(canon))
	if err := sch.Validate(inst); err != nil || !bytes.Contains(canon, []byte(`"files":[]`)) {
		t.Fatalf("empty: %v %s", err, canon)
	}
}

func TestParseRefuses(t *testing.T) {
	canon, _ := Canonical(statement())
	var pretty bytes.Buffer
	_ = json.Indent(&pretty, canon, "", "  ")
	other := bytes.Replace(canon, []byte(Schema), []byte("glassops.op-results/v9"), 1)
	for name, data := range map[string][]byte{
		"not JSON":       []byte("{"),
		"another schema": other,
		"not canonical":  pretty.Bytes(),
		"a newline":      append(append([]byte(nil), canon...), '\n'),
	} {
		if _, err := Parse(data); err == nil {
			t.Errorf("%s was parsed", name)
		}
	}
}

func TestCompare(t *testing.T) {
	want := []File{{"a", sum("a"), 1}, {"b", sum("b"), 1}}
	if d := Compare(want, want); len(d) != 0 {
		t.Fatalf("same: %v", d)
	}
	got := []File{{"a", sum("x"), 1}, {"c", sum("c"), 1}}
	d := strings.Join(Compare(want, got), "; ")
	for _, w := range []string{"a differs", "b is missing", "c is not in the statement"} {
		if !strings.Contains(d, w) {
			t.Errorf("want %q in %s", w, d)
		}
	}
}

func TestParseRefusesWhatOpNeverSigns(t *testing.T) {
	for name, edit := range map[string]func(*Statement){
		"an operation name with a path": func(s *Statement) { s.Operation = "../../x" },
		"a PERMIT of another kind":      func(s *Statement) { s.Permit.Kind = permit.KindOperations },
		"a failed command":              func(s *Statement) { s.ExitCode = 1 },
	} {
		s := statement()
		edit(&s)
		canon, err := Canonical(s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(canon); err == nil {
			t.Errorf("%s was parsed", name)
		}
	}
}

func TestWalkRefusesANameThatIsNotUTF8(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad\xff.json"), []byte("{}"), 0o644); err != nil {
		t.Skipf("this file system takes no such name: %v", err)
	}
	if des, _ := os.ReadDir(dir); len(des) != 1 || utf8.ValidString(des[0].Name()) {
		t.Skip("this file system stores the name as valid UTF-8")
	}
	if _, err := Walk(dir); err == nil || !strings.Contains(err.Error(), "not a UTF-8 name") {
		t.Fatalf("err %v", err)
	}
}
