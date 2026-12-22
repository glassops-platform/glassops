package evidence

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/glassops-platform/glassops/schemas"
)

type testCheck struct{ rule, outcome string }

// rollupPermitJSON writes the fields a PERMIT has that the rollup reads, plus one it does not
// know, as a newer GlassOps might write.
func rollupPermitJSON(t *testing.T, id, kind, tier, alg string, allow bool, issued string, checks ...testCheck) []byte {
	t.Helper()
	p := map[string]any{
		"schema":     "glassops.permit/v1",
		"id":         id,
		"allow":      allow,
		"issued_at":  issued,
		"target":     map[string]any{"name": "prod", "tier": tier, "id": "00D000000000001AAA"},
		"signature":  map[string]any{"alg": alg, "value": "x"},
		"from_later": true,
	}
	if kind != "" {
		p["kind"] = kind
	}
	var cs []map[string]any
	for _, c := range checks {
		cs = append(cs, map[string]any{"rule": c.rule, "outcome": c.outcome, "detail": ""})
	}
	p["checks"] = cs
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

var rollupNow = func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) }

// rollupTree lays out one pack folder, a flat release download and the files the rollup must
// not count.
func rollupTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	allow := rollupPermitJSON(t, "p-1", "", "prod", "HMAC-SHA256", true, "2026-11-19T10:00:00Z",
		testCheck{"plan_not_empty", "pass"}, testCheck{"coverage_min", "skipped"},
		testCheck{"separation_of_duties", "satisfied_by_approval"})
	writeFile(t, filepath.Join(root, "evidence", "101", PermitFile), allow)
	// The signed payload is the same PERMIT again and is never read as one.
	writeFile(t, filepath.Join(root, "evidence", "101", PayloadFile), allow)
	writeFile(t, filepath.Join(root, "evidence", "101", "gate.json"), []byte(`{"schema":"glassops.result/v1"}`))

	release := filepath.Join(root, "release")
	writeFile(t, filepath.Join(release, "102-permit.json"),
		rollupPermitJSON(t, "p-2", "deploy", "drill", "sigstore-bundle", false, "2026-12-09T08:00:00Z",
			testCheck{"plan_not_empty", "pass"}, testCheck{"coverage_min", "fail"}, testCheck{"rego", "unheard_of"}))
	writeFile(t, filepath.Join(release, "103-permit.json"),
		rollupPermitJSON(t, "p-3", "operations", "prod", "sigstore-bundle", true, "2026-12-01T00:00:00Z",
			testCheck{"blackout", "skipped"}))
	// The same PERMIT downloaded twice is counted once.
	writeFile(t, filepath.Join(release, "101-permit.json"), allow)
	// The same id with other bytes is a conflict, not a second PERMIT.
	writeFile(t, filepath.Join(release, "104-permit.json"),
		rollupPermitJSON(t, "p-1", "", "prod", "HMAC-SHA256", false, "2026-11-20T10:00:00Z"))
	writeFile(t, filepath.Join(release, "105-permit.json"), []byte("not json"))
	writeFile(t, filepath.Join(release, "106-permit.json"), []byte(`{"schema":"glassops.result/v1"}`))
	writeFile(t, filepath.Join(release, "101-permit.payload.json"), allow)
	writeFile(t, filepath.Join(root, ".git", PermitFile), allow)
	return root
}

func TestRollUpCountsPermitsAcrossPacksAndReleaseFiles(t *testing.T) {
	root := rollupTree(t)
	r, err := RollUp(RollupOptions{Paths: []string{root}, Now: rollupNow})
	if err != nil {
		t.Fatal(err)
	}
	if r.Schema != RollupSchema || r.SignaturesChecked || !r.Created.Equal(rollupNow()) {
		t.Fatalf("header %+v", r)
	}
	if r.Permits != 3 || r.FilesRead != 5 || r.Duplicates != 1 {
		t.Fatalf("permits %d, files read %d, duplicates %d", r.Permits, r.FilesRead, r.Duplicates)
	}
	if r.Decisions != (DecisionCount{Allow: 2, Deny: 1}) {
		t.Fatalf("decisions %+v", r.Decisions)
	}
	if *r.ByKind["deploy"] != (DecisionCount{Allow: 1, Deny: 1}) || *r.ByKind["operations"] != (DecisionCount{Allow: 1}) {
		t.Fatalf("by kind %+v %+v", r.ByKind["deploy"], r.ByKind["operations"])
	}
	if *r.ByTier["prod"] != (DecisionCount{Allow: 2}) || *r.ByTier["drill"] != (DecisionCount{Deny: 1}) {
		t.Fatalf("by tier %+v %+v", r.ByTier["prod"], r.ByTier["drill"])
	}
	if r.Signing["HMAC-SHA256"] != 1 || r.Signing["sigstore-bundle"] != 2 {
		t.Fatalf("signing %v", r.Signing)
	}
	if r.FirstIssued.Format(time.RFC3339) != "2026-11-19T10:00:00Z" || r.LastIssued.Format(time.RFC3339) != "2026-12-09T08:00:00Z" {
		t.Fatalf("range %s to %s", r.FirstIssued, r.LastIssued)
	}

	want := map[string]RuleCount{
		"blackout":             {Rule: "blackout", Permits: 1, Skipped: 1},
		"coverage_min":         {Rule: "coverage_min", Permits: 2, Skipped: 1, Fail: 1},
		"plan_not_empty":       {Rule: "plan_not_empty", Permits: 2, Pass: 2},
		"rego":                 {Rule: "rego", Permits: 1, Other: 1},
		"separation_of_duties": {Rule: "separation_of_duties", Permits: 1, SatisfiedByApproval: 1},
	}
	if len(r.Rules) != len(want) {
		t.Fatalf("rules %+v", r.Rules)
	}
	for i, rc := range r.Rules {
		if i > 0 && r.Rules[i-1].Rule >= rc.Rule {
			t.Fatalf("rules not sorted: %+v", r.Rules)
		}
		if !reflect.DeepEqual(rc, want[rc.Rule]) {
			t.Fatalf("rule %s: %+v, want %+v", rc.Rule, rc, want[rc.Rule])
		}
	}

	if len(r.Conflicts) != 1 || r.Conflicts[0].ID != "p-1" ||
		r.Conflicts[0].Counted != filepath.Join(root, "evidence", "101", PermitFile) ||
		len(r.Conflicts[0].Others) != 1 || filepath.Base(r.Conflicts[0].Others[0]) != "104-permit.json" {
		t.Fatalf("conflicts %+v", r.Conflicts)
	}
	if len(r.Skipped) != 2 || !strings.Contains(r.Skipped[0].Reason, "not a PERMIT") ||
		!strings.Contains(r.Skipped[1].Reason, `schema is "glassops.result/v1"`) {
		t.Fatalf("skipped %+v", r.Skipped)
	}

	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	validateRollup(t, data)

	var text bytes.Buffer
	if err := r.WriteText(&text); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"evidence rollup: 3 PERMITs issued 2026-11-19T10:00:00Z to 2026-12-09T08:00:00Z, from 5 files read",
		"Signatures were not checked.",
		"1 files held a PERMIT already read",
		"kind operations", "tier drill", "sigstore-bundle", "coverage_min",
		"p-1: counted", "Left out:", "105-permit.json: not a PERMIT",
	} {
		if !strings.Contains(text.String(), s) {
			t.Fatalf("text has no %q:\n%s", s, text.String())
		}
	}
}

func TestRollUpSinceAndUntil(t *testing.T) {
	root := rollupTree(t)
	r, err := RollUp(RollupOptions{
		Paths: []string{root},
		Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Until: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC),
		Now:   rollupNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Since is inclusive and Until exclusive, so only p-3 at exactly 2026-12-01 counts.
	if r.Permits != 1 || r.OutsideRange != 2 || r.Decisions != (DecisionCount{Allow: 1}) || r.ByKind["operations"] == nil {
		t.Fatalf("permits %d, outside %d, decisions %+v", r.Permits, r.OutsideRange, r.Decisions)
	}
	if r.Since == nil || r.Until == nil {
		t.Fatal("range not recorded")
	}
	data, _ := json.Marshal(r)
	validateRollup(t, data)

	// A range with nothing in it is still an answer.
	r, err = RollUp(RollupOptions{Paths: []string{root}, Since: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Now: rollupNow})
	if err != nil || r.Permits != 0 || r.FirstIssued != nil || len(r.Rules) != 0 {
		t.Fatalf("empty range: %v %+v", err, r)
	}
	data, _ = json.Marshal(r)
	validateRollup(t, data)
}

func TestRollUpReadsANamedFileWhateverItsName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	writeFile(t, path, rollupPermitJSON(t, "p-9", "read", "prod", "sigstore-bundle", true, "2026-12-15T00:00:00Z"))
	// Naming the same file twice reads it once.
	r, err := RollUp(RollupOptions{Paths: []string{path, path}, Now: rollupNow})
	if err != nil || r.Permits != 1 || r.FilesRead != 1 || r.Duplicates != 0 || r.ByKind["read"] == nil {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestRollUpWithNoPermit(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, PermitFile), []byte(`{"schema":"glassops.permit/v1","id":"x"}`))
	r, err := RollUp(RollupOptions{Paths: []string{dir}, Now: rollupNow})
	if !errors.Is(err, ErrNoPermits) || r == nil || len(r.Skipped) != 1 || r.Skipped[0].Reason != "PERMIT has no allow" {
		t.Fatalf("%v %+v", err, r)
	}

	if _, err := RollUp(RollupOptions{Paths: []string{filepath.Join(dir, "missing")}}); err == nil || errors.Is(err, ErrNoPermits) {
		t.Fatalf("a missing path: %v", err)
	}
	if _, err := RollUp(RollupOptions{}); err == nil {
		t.Fatal("no path accepted")
	}
}

func TestIsPermitName(t *testing.T) {
	for name, want := range map[string]bool{
		"permit.json":             true,
		"47120963337-permit.json": true,
		"permit.payload.json":     false,
		"1-permit.payload.json":   false,
		"permit-verify.json":      false,
		"xpermit.json":            false,
		"permit.sigstore.json":    false,
	} {
		if IsPermitName(name) != want {
			t.Errorf("IsPermitName(%q) = %v", name, !want)
		}
	}
}

func validateRollup(t *testing.T, data []byte) {
	t.Helper()
	const url = "https://github.com/glassops-platform/glassops/schemas/evidence-rollup.json"
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemas.EvidenceRollup))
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
		t.Fatalf("rollup does not match schemas/evidence-rollup.json: %v\n%s", err, data)
	}
}

func TestRollUpCountsAPolicyPermitUnderItsOwnKind(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", PermitFile),
		rollupPermitJSON(t, "p-9", "policy", "prod", "sigstore-bundle", true, "2026-12-10T10:00:00Z",
			testCheck{"plan_not_empty", "skipped"}, testCheck{"policy.move", "pass"}))
	writeFile(t, filepath.Join(root, "b", PermitFile),
		rollupPermitJSON(t, "p-10", "", "prod", "sigstore-bundle", false, "2026-12-11T10:00:00Z"))
	r, err := RollUp(RollupOptions{Paths: []string{root}, Now: rollupNow})
	if err != nil {
		t.Fatal(err)
	}
	if r.Permits != 2 || r.ByKind["policy"] == nil || r.ByKind["policy"].Allow != 1 || r.ByKind["deploy"] == nil || r.ByKind["deploy"].Deny != 1 {
		t.Fatalf("by kind: %+v", r.ByKind)
	}
}
