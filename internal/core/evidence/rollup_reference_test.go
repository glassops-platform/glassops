package evidence

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func referencePermit(id, checks string) []byte {
	return []byte(fmt.Sprintf(`{"schema":"glassops.permit/v1","id":%q,"allow":true,"issued_at":"2026-12-10T10:00:00Z",
"target":{"tier":"prod"},"signature":{"alg":"x"},"checks":[%s]}`, id, checks))
}

func rollUpFiles(t *testing.T, files map[string][]byte) *Rollup {
	t.Helper()
	root := t.TempDir()
	for name, data := range files {
		writeFile(t, filepath.Join(root, name+"-permit.json"), data)
	}
	r, err := RollUp(RollupOptions{Paths: []string{root}, Now: rollupNow})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func ruleNamed(t *testing.T, r *Rollup, name string) RuleCount {
	t.Helper()
	for _, rc := range r.Rules {
		if rc.Rule == name {
			return rc
		}
	}
	t.Fatalf("no rule %s in %+v", name, r.Rules)
	return RuleCount{}
}

func TestRollupCountsReferences(t *testing.T) {
	r := rollUpFiles(t, map[string][]byte{
		"1": referencePermit("a", `{"rule":"coverage_min","outcome":"pass","decision":"ADR-044"},{"rule":"plan_not_empty","outcome":"pass"}`),
		// Listed twice in one PERMIT, so it counts one PERMIT for the reference.
		"2": referencePermit("b", `{"rule":"coverage_min","outcome":"pass","decision":"ADR-044"},{"rule":"coverage_min","outcome":"fail","decision":"ADR-044"}`),
		"3": referencePermit("c", `{"rule":"coverage_min","outcome":"pass","decision":"ADR-071"}`),
		// An older PERMIT names no decision.
		"4": referencePermit("d", `{"rule":"coverage_min","outcome":"pass"}`),
	})
	rc := ruleNamed(t, r, "coverage_min")
	if rc.Permits != 4 || rc.Pass != 4 || rc.Fail != 1 {
		t.Errorf("counts changed: %+v", rc)
	}
	if want := map[string]int{"ADR-044": 2, "ADR-071": 1}; !reflect.DeepEqual(rc.References, want) {
		t.Errorf("references %v, want %v", rc.References, want)
	}
	if refs := ruleNamed(t, r, "plan_not_empty").References; refs != nil {
		t.Errorf("a rule with no reference has %v", refs)
	}

	var text bytes.Buffer
	if err := r.WriteText(&text); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"other  reference\n", "ADR-044 (2), ADR-071 (1)\n", "  -\n"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text has no %q:\n%s", want, text.String())
		}
	}

	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	validateRollup(t, data)
}

func TestRollupWithoutReferencesIsUnchanged(t *testing.T) {
	r := rollUpFiles(t, map[string][]byte{"1": referencePermit("a", `{"rule":"coverage_min","outcome":"pass"}`)})
	var text bytes.Buffer
	if err := r.WriteText(&text); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String()+string(data), "reference") {
		t.Errorf("a rollup with no references mentions them:\n%s\n%s", text.String(), data)
	}
	if !strings.Contains(text.String(), "approved  other\n") {
		t.Errorf("the rule table header changed:\n%s", text.String())
	}
}
