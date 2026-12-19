package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/run"
	"github.com/glassops-platform/glassops/schemas"
)

const commit = "0123456789abcdef0123456789abcdef01234567"

var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

type fixture struct {
	dir, results, permitPath, out string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	d := t.TempDir()
	return &fixture{
		dir:        d,
		results:    filepath.Join(d, ".glassops", "results"),
		permitPath: filepath.Join(d, ".glassops", "permit.json"),
		out:        filepath.Join(d, ".glassops", "evidence", "123"),
	}
}

func (f *fixture) options() Options {
	return Options{
		ResultsDir: f.results,
		PermitPath: f.permitPath,
		OutDir:     f.out,
		Run:        "123",
		CI:         CI{Name: "github", Repository: "o/r", Ref: "refs/heads/main", Event: "push", RunID: "123"},
		Commit:     commit,
		Version:    "1.5.0-test",
		Now:        func() time.Time { return t0.Add(time.Hour) },
	}
}

func (f *fixture) result(t *testing.T, step string, st run.Status, started time.Time) {
	t.Helper()
	r := run.New(step, func() time.Time { return started })
	r.Status = st
	r.Target = "prod"
	if _, err := r.Write(f.results, func() time.Time { return started.Add(time.Second) }); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) raw(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(f.results, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.results, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) permit(t *testing.T, edit func(p *permit.Permit)) permit.Permit {
	t.Helper()
	p := permit.Permit{
		Schema: permit.Schema, ID: "permit-1", Allow: true,
		IssuedAt: t0.Add(2 * time.Minute), ExpiresAt: t0.Add(time.Hour),
		Target: permit.Target{Name: "prod", Tier: "prod", ID: "00D000000000001AAA", Kind: "production"},
		Commit: commit, PlanSHA256: "p", ConfigSHA256: "c",
		Signature: permit.Signature{Alg: "HMAC-SHA256", Value: "c2ln"},
	}
	if edit != nil {
		edit(&p)
	}
	if err := permit.Write(f.permitPath, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func readIndex(t *testing.T, dir string) Index {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, IndexFile))
	if err != nil {
		t.Fatal(err)
	}
	validateIndex(t, data)
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatal(err)
	}
	return idx
}

func validateIndex(t *testing.T, data []byte) {
	t.Helper()
	const url = "https://github.com/glassops-platform/glassops/schemas/evidence-index.json"
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemas.EvidenceIndex))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(url)
	if err != nil {
		t.Fatal(err)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(v); err != nil {
		t.Fatalf("index.json does not match schemas/evidence-index.json: %v\n%s", err, data)
	}
}

func names(idx Index) []string {
	var out []string
	for _, f := range idx.Files {
		out = append(out, f.Name)
	}
	return out
}

func TestPackCopiesPermitAndResultsWithHashes(t *testing.T) {
	f := newFixture(t)
	f.result(t, "validate", run.StatusPass, t0)
	f.result(t, "gate", run.StatusPass, t0.Add(time.Minute))
	f.result(t, "deploy", run.StatusPass, t0.Add(3*time.Minute))
	f.permit(t, nil)

	got, err := Pack(f.options())
	if err != nil {
		t.Fatal(err)
	}
	idx := readIndex(t, f.out)
	if want := "permit.json validate.json gate.json deploy.json"; strings.Join(names(idx), " ") != want {
		t.Fatalf("files %v, want %s (PERMIT first, then results oldest first)", names(idx), want)
	}
	if len(got.Files) != len(idx.Files) {
		t.Fatalf("returned %d files, index has %d", len(got.Files), len(idx.Files))
	}
	for _, file := range idx.Files {
		data, err := os.ReadFile(filepath.Join(f.out, file.Name))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != file.SHA256 || len(data) != file.Bytes {
			t.Fatalf("%s: index hash or size does not match the file", file.Name)
		}
	}
	orig, _ := os.ReadFile(f.permitPath)
	copied, _ := os.ReadFile(filepath.Join(f.out, PermitFile))
	if !bytes.Equal(orig, copied) {
		t.Fatal("the PERMIT must be copied byte for byte, or its signature no longer checks")
	}
	if idx.Decision != DecisionAllow || idx.Status != "pass" || idx.Commit != commit || idx.Run != "123" {
		t.Fatalf("index: %+v", idx)
	}
	if idx.Target == nil || *idx.Target != (Target{Name: "prod", Tier: "prod", Kind: "production"}) {
		t.Fatalf("target %+v", idx.Target)
	}
	if idx.Permit == nil || idx.Permit.ID != "permit-1" || idx.Permit.Kind != permit.KindDeploy || idx.Permit.SignatureAlg != "HMAC-SHA256" {
		t.Fatalf("permit summary %+v", idx.Permit)
	}
	if idx.CI.RunID != "123" || idx.GlassOpsVersion != "1.5.0-test" || !idx.Created.Equal(t0.Add(time.Hour)) {
		t.Fatalf("index header %+v", idx)
	}
	idxData, _ := os.ReadFile(filepath.Join(f.out, IndexFile))
	if bytes.Contains(idxData, []byte("00D000000000001AAA")) {
		t.Fatal("the index repeats the org Id, which only the PERMIT should carry")
	}
	for _, n := range []string{PayloadFile, BundleFile} {
		if _, err := os.Stat(filepath.Join(f.out, n)); err == nil {
			t.Fatalf("an HMAC PERMIT got %s", n)
		}
	}
}

func TestPackDenyIsEvidence(t *testing.T) {
	f := newFixture(t)
	f.result(t, "gate", run.StatusFail, t0)
	f.permit(t, func(p *permit.Permit) { p.Allow = false })
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	idx := readIndex(t, f.out)
	if idx.Decision != DecisionDeny || idx.Status != "fail" || idx.Permit.Allow {
		t.Fatalf("deny run: %+v", idx)
	}
}

func TestPackSigstorePermitGetsPayloadAndBundle(t *testing.T) {
	f := newFixture(t)
	f.result(t, "gate", run.StatusPass, t0)
	bundle := []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{}}`)
	p := f.permit(t, func(p *permit.Permit) {
		p.Signature = permit.Signature{Alg: permit.SigstoreAlgorithm, Value: base64.StdEncoding.EncodeToString(bundle)}
	})
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	idx := readIndex(t, f.out)
	if want := "permit.json permit.payload.json permit.sigstore.json gate.json"; strings.Join(names(idx), " ") != want {
		t.Fatalf("files %v, want %s", names(idx), want)
	}
	gotBundle, _ := os.ReadFile(filepath.Join(f.out, BundleFile))
	if !bytes.Equal(gotBundle, bundle) {
		t.Fatalf("bundle %s, want the decoded signature", gotBundle)
	}
	// The payload must be exactly what was signed, which is what permit verify rebuilds.
	read, err := permit.Read(f.permitPath)
	if err != nil {
		t.Fatal(err)
	}
	want, err := permit.Canonical(read)
	if err != nil {
		t.Fatal(err)
	}
	gotPayload, _ := os.ReadFile(filepath.Join(f.out, PayloadFile))
	if !bytes.Equal(gotPayload, want) {
		t.Fatalf("payload is not the canonical PERMIT\n got %s\nwant %s", gotPayload, want)
	}
	if bytes.Contains(gotPayload, []byte(p.Signature.Value)) {
		t.Fatal("the signed payload must not hold the signature")
	}
	if idx.Permit.SignatureAlg != permit.SigstoreAlgorithm {
		t.Fatalf("signature alg %q", idx.Permit.SignatureAlg)
	}
}

// A Sigstore PERMIT whose signature holds no bundle is still the run's decision, so it is
// packed, and the index says there is nothing to check it with.
func TestPackSigstorePermitWithNoBundle(t *testing.T) {
	for name, value := range map[string]string{"not base64": "not base64 !", "empty": ""} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.permit(t, func(p *permit.Permit) {
				p.Signature = permit.Signature{Alg: permit.SigstoreAlgorithm, Value: value}
			})
			if _, err := Pack(f.options()); err != nil {
				t.Fatal(err)
			}
			idx := readIndex(t, f.out)
			if strings.Join(names(idx), " ") != "permit.json" || idx.Decision != DecisionAllow {
				t.Fatalf("files %v decision %q", names(idx), idx.Decision)
			}
			if len(idx.Skipped) != 1 || idx.Skipped[0].Name != BundleFile || !strings.Contains(idx.Skipped[0].Reason, "no bundle") {
				t.Fatalf("skipped %+v", idx.Skipped)
			}
		})
	}
}

func TestPackWithoutPermitRecordsNoDecision(t *testing.T) {
	f := newFixture(t)
	f.result(t, "plan", run.StatusPass, t0)
	f.result(t, "validate", run.StatusError, t0.Add(time.Minute))
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	idx := readIndex(t, f.out)
	if idx.Decision != DecisionNone || idx.Permit != nil || idx.Status != "error" {
		t.Fatalf("index %+v", idx)
	}
	if idx.Target == nil || idx.Target.Name != "prod" || idx.Target.Tier != "" {
		t.Fatalf("target from the results: %+v", idx.Target)
	}
}

func TestPackPermitOnly(t *testing.T) {
	f := newFixture(t)
	f.permit(t, nil)
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	idx := readIndex(t, f.out)
	if idx.Status != "" || len(idx.Files) != 1 || idx.Decision != DecisionAllow {
		t.Fatalf("index %+v", idx)
	}
}

func TestPackWithNothingIsAnError(t *testing.T) {
	f := newFixture(t)
	if _, err := Pack(f.options()); !errors.Is(err, ErrNothing) {
		t.Fatalf("err %v, want ErrNothing", err)
	}
	if _, err := os.Stat(f.out); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("nothing to pack must write no folder")
	}
}

func TestPackRefusesAFolderThatHoldsFiles(t *testing.T) {
	f := newFixture(t)
	f.result(t, "gate", run.StatusPass, t0)
	if err := os.MkdirAll(f.out, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(f.out, "earlier.json")
	if err := os.WriteFile(keep, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(f.options()); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("err %v, want ErrNotEmpty", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("the pack removed a file it did not write")
	}
	if _, err := os.Stat(filepath.Join(f.out, IndexFile)); err == nil {
		t.Fatal("the pack wrote into a folder that held files")
	}
}

func TestPackEmptyFolderIsFine(t *testing.T) {
	f := newFixture(t)
	f.result(t, "gate", run.StatusPass, t0)
	if err := os.MkdirAll(f.out, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
}

func TestPackSkipsAPermitFromAnEarlierRun(t *testing.T) {
	cases := []struct {
		name   string
		edit   func(p *permit.Permit)
		reason string
	}{
		{"other commit", func(p *permit.Permit) { p.Commit = strings.Repeat("f", 40) }, "not this run's commit"},
		{"issued before the run", func(p *permit.Permit) { p.IssuedAt = t0.Add(-time.Hour) }, "before this run's first step"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.result(t, "plan", run.StatusPass, t0)
			f.permit(t, tc.edit)
			if _, err := Pack(f.options()); err != nil {
				t.Fatal(err)
			}
			idx := readIndex(t, f.out)
			if idx.Decision != DecisionNone || idx.Permit != nil {
				t.Fatalf("a stale PERMIT was packed: %+v", idx)
			}
			if _, err := os.Stat(filepath.Join(f.out, PermitFile)); err == nil {
				t.Fatal("permit.json was copied")
			}
			if len(idx.Skipped) != 1 || idx.Skipped[0].Name != "permit.json" || !strings.Contains(idx.Skipped[0].Reason, tc.reason) {
				t.Fatalf("skipped %+v", idx.Skipped)
			}
		})
	}
}

func TestPackPermitIssuedInTheFirstSecondIsNotStale(t *testing.T) {
	f := newFixture(t)
	// gate started half a second into the second, and the PERMIT's time is whole seconds.
	f.result(t, "gate", run.StatusPass, t0.Add(500*time.Millisecond))
	f.permit(t, func(p *permit.Permit) { p.IssuedAt = t0 })
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	if idx := readIndex(t, f.out); idx.Decision != DecisionAllow {
		t.Fatalf("the run's own PERMIT was skipped: %+v", idx.Skipped)
	}
}

func TestPackWithoutCICommitUsesThePermitCommit(t *testing.T) {
	f := newFixture(t)
	f.permit(t, nil)
	o := f.options()
	o.Commit = ""
	if _, err := Pack(o); err != nil {
		t.Fatal(err)
	}
	if idx := readIndex(t, f.out); idx.Commit != commit || idx.Decision != DecisionAllow {
		t.Fatalf("index %+v", idx)
	}
}

func TestPackListsWhatItLeftOut(t *testing.T) {
	f := newFixture(t)
	f.result(t, "deploy", run.StatusPass, t0)
	f.raw(t, "broken.json", "{not json")
	f.raw(t, "other.json", `{"schema":"someone.else/v1"}`)
	f.raw(t, "exec-deploy.json", `{"schema":"glassops.engine-result/v1","step":"deploy","passed":true}`)
	f.raw(t, "copy.json", `{"schema":"glassops.permit/v1"}`)
	f.raw(t, "notes.txt", "not json at all")
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	idx := readIndex(t, f.out)
	if strings.Join(names(idx), " ") != "deploy.json" {
		t.Fatalf("files %v", names(idx))
	}
	got := map[string]string{}
	for _, s := range idx.Skipped {
		got[s.Name] = s.Reason
	}
	if len(got) != 3 || got["broken.json"] == "" || got["other.json"] == "" || got["copy.json"] == "" {
		t.Fatalf("skipped %+v: want broken, other and copy, and the engine result left out silently", idx.Skipped)
	}
}

// An unreadable PERMIT must not cost the run its step results: they are the evidence left.
func TestPackUnreadablePermitStillPacksTheResults(t *testing.T) {
	for name, content := range map[string]string{
		"unknown field": `{"schema":"glassops.permit/v1","unknown":1}`,
		"truncated":     `{"schema":"glassops.permit/v1","id":"p`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.result(t, "gate", run.StatusFail, t0)
			if err := os.MkdirAll(filepath.Dir(f.permitPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.permitPath, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Pack(f.options()); err != nil {
				t.Fatal(err)
			}
			idx := readIndex(t, f.out)
			if strings.Join(names(idx), " ") != "gate.json" || idx.Decision != DecisionNone || idx.Status != "fail" {
				t.Fatalf("files %v decision %q status %q", names(idx), idx.Decision, idx.Status)
			}
			if len(idx.Skipped) != 1 || idx.Skipped[0].Name != "permit.json" || !strings.Contains(idx.Skipped[0].Reason, "not a readable PERMIT") {
				t.Fatalf("skipped %+v", idx.Skipped)
			}
		})
	}
}

// A folder name with glob characters is a plain name.
func TestPackResultsInAFolderNamedLikeAPattern(t *testing.T) {
	f := newFixture(t)
	f.results = filepath.Join(f.dir, "p1[1]", "results")
	f.result(t, "plan", run.StatusPass, t0)
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	if idx := readIndex(t, f.out); strings.Join(names(idx), " ") != "plan.json" {
		t.Fatalf("files %v", names(idx))
	}
}

// The folder appears whole or not at all, and no working folder is left beside it.
func TestPackLeavesNoWorkingFolder(t *testing.T) {
	f := newFixture(t)
	f.result(t, "gate", run.StatusPass, t0)
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(f.out))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(f.out) {
		var got []string
		for _, e := range entries {
			got = append(got, e.Name())
		}
		t.Fatalf("beside the evidence folder: %v", got)
	}
}

// A write that fails removes its working folder, so the same command can run again.
func TestPackFailedWriteLeavesNothing(t *testing.T) {
	f := newFixture(t)
	f.result(t, "gate", run.StatusPass, t0)
	files := []entry{newEntry("a.json", KindResult, []byte("{}")), newEntry("sub/b.json", KindResult, []byte("{}"))}
	if err := writeFolder(f.out, files); err == nil {
		t.Fatal("writing a file in a missing subfolder should fail")
	}
	entries, _ := os.ReadDir(filepath.Dir(f.out))
	if len(entries) != 0 {
		t.Fatalf("a failed write left %d entries behind", len(entries))
	}
	if _, err := Pack(f.options()); err != nil {
		t.Fatalf("a retry after the failure: %v", err)
	}
}

func TestPackRefusesARunNameThatIsNotOneFolder(t *testing.T) {
	for _, name := range []string{"", "../x", "a/b", `a\b`, ".hidden", "-flag", strings.Repeat("a", 129)} {
		f := newFixture(t)
		f.result(t, "gate", run.StatusPass, t0)
		o := f.options()
		o.Run = name
		if _, err := Pack(o); !errors.Is(err, ErrBadRun) {
			t.Fatalf("run %q: err %v, want ErrBadRun", name, err)
		}
	}
	for _, name := range []string{"123", "local-20261204T120000Z", "a.b_c-1"} {
		if !ValidRun(name) {
			t.Fatalf("%q should be a valid run name", name)
		}
	}
}

func TestPackRecordsAPolicyPermitAsItsOwnKind(t *testing.T) {
	f := newFixture(t)
	f.result(t, "gate", run.StatusPass, t0)
	f.permit(t, func(p *permit.Permit) { p.Kind = permit.KindPolicy })
	if _, err := Pack(f.options()); err != nil {
		t.Fatal(err)
	}
	idx := readIndex(t, f.out)
	if idx.Permit == nil || idx.Permit.Kind != permit.KindPolicy || idx.Decision != DecisionAllow {
		t.Fatalf("index: %+v", idx.Permit)
	}
}
