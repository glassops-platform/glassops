package evidence

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func provenancePermit(id, kind, provenance string) []byte {
	if provenance != "" {
		provenance = `,"provenance":` + provenance
	}
	return []byte(fmt.Sprintf(`{"schema":"glassops.permit/v1","id":%q,"kind":%q,"allow":true,"issued_at":"2026-12-10T10:00:00Z",
"target":{"tier":"prod"},"signature":{"alg":"x"},"checks":[]%s}`, id, kind, provenance))
}

func TestRollupCountsAgentEvidence(t *testing.T) {
	r := rollUpFiles(t, map[string][]byte{
		"1": provenancePermit("a", "", `{"agent_authored":true,"evidence":"complete","reasons":[],"identities":["Claude <noreply@anthropic.com>"],"sources":["commit_trailer"]}`),
		"2": provenancePermit("b", "policy", `{"agent_authored":true,"evidence":"incomplete","reasons":["unlinked_commit:abc1234","unlinked_commit:def5678","shallow_clone"],"identities":["Claude <noreply@anthropic.com>","Copilot"],"sources":["bot_account","commit_trailer","commit_trailer"]}`),
		"3": provenancePermit("c", "", `{"agent_authored":false,"evidence":"incomplete","reasons":["shallow_clone"],"identities":[],"sources":[]}`),
		"4": provenancePermit("d", "", `{"agent_authored":false,"evidence":"complete"}`),
		// An older PERMIT, and one made with the setting off.
		"5": provenancePermit("e", "", ""),
		// No change stands behind these kinds, so they are not PERMITs that lack evidence.
		"6": provenancePermit("f", "operations", ""),
		"7": provenancePermit("g", "read", ""),
	})
	want := &AgentCount{
		WithEvidence: 4, WithoutEvidence: 1, Complete: 2, Incomplete: 2, AgentAuthored: 2, NoneFoundIncomplete: 1,
		BySource:   map[string]int{"bot_account": 1, "commit_trailer": 2},
		Identities: []IdentityCount{{"Claude <noreply@anthropic.com>", 2}, {"Copilot", 1}},
		Reasons:    map[string]int{"unlinked_commit": 1, "shallow_clone": 2},
	}
	if !reflect.DeepEqual(r.Agents, want) {
		t.Fatalf("\n got %+v\nwant %+v", r.Agents, want)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	validateRollup(t, data)
	var out bytes.Buffer
	if err := r.WriteText(&out); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"Agent evidence", "recorded", "not recorded", "none found, incomplete", "source commit_trailer", "reason unlinked_commit", "identity Copilot"} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("no %q in:\n%s", line, out.String())
		}
	}
}

func TestRollupWithNoAgentEvidenceSaysNothing(t *testing.T) {
	r := rollUpFiles(t, map[string][]byte{"1": provenancePermit("a", "", "")})
	data, _ := json.Marshal(r)
	var out bytes.Buffer
	if err := r.WriteText(&out); err != nil {
		t.Fatal(err)
	}
	if r.Agents != nil || bytes.Contains(data, []byte(`"agents"`)) || strings.Contains(out.String(), "Agent evidence") {
		t.Fatalf("%s\n%s", data, out.String())
	}
	validateRollup(t, data)
}

func TestRollupAgentIdentitiesAreCappedAndClean(t *testing.T) {
	ids := []string{"\x1b[2Jevil\nline"}
	for i := range 25 {
		ids = append(ids, fmt.Sprintf("agent-%02d", i))
	}
	list, _ := json.Marshal(ids)
	// A PERMIT is only a file here, so no word in it is trusted.
	words, _ := json.Marshal([]string{"\x1b[2Jevil\nline:x"})
	r := rollUpFiles(t, map[string][]byte{"1": provenancePermit("a", "", `{"agent_authored":true,"evidence":"complete","identities":`+string(list)+`,"sources":`+string(words)+`,"reasons":`+string(words)+`}`)})
	if len(r.Agents.Identities) != maxRollupIdentities || r.Agents.MoreIdentities != 6 {
		t.Fatalf("%d listed, %d more", len(r.Agents.Identities), r.Agents.MoreIdentities)
	}
	var out bytes.Buffer
	_ = r.WriteText(&out)
	if !strings.Contains(out.String(), "source [2Jevil line") || !strings.Contains(out.String(), "reason [2Jevil line") {
		t.Fatalf("no source or reason in: %q", out.String())
	}
	if strings.ContainsAny(out.String(), "\x1b") || strings.Contains(out.String(), "\nline") {
		t.Fatalf("control characters printed: %q", out.String())
	}
	data, _ := json.Marshal(r)
	validateRollup(t, data)
}
