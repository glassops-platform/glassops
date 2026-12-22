package agentevidence

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func trailerText(message string) []string {
	var out []string
	trailers, _ := Trailers(message)
	for _, t := range trailers {
		out = append(out, t.String())
	}
	return out
}

func TestTrailers(t *testing.T) {
	const claude = "Co-Authored-By: Claude <noreply@anthropic.com>"
	for name, tc := range map[string]struct {
		message string
		want    []string
	}{
		"last paragraph":           {"feat: a\n\nbody\n\n" + claude + "\n", []string{claude}},
		"no body":                  {"feat: a\n\n" + claude, []string{claude}},
		"several":                  {"feat: a\n\nSigned-off-by: A <a@example.org>\n" + claude, []string{"Signed-off-by: A <a@example.org>", claude}},
		"CRLF":                     {"feat: a\r\n\r\n" + claude + "\r\n", []string{claude}},
		"one space after colon":    {"feat: a\n\nCo-Authored-By:    Claude <noreply@anthropic.com>  ", []string{claude}},
		"continuation":             {"feat: a\n\nCo-Authored-By: Claude\n  <noreply@anthropic.com>", []string{claude}},
		"cherry picked":            {"feat: a\n\n" + claude + "\n(cherry picked from commit 15b07ba17c22f4c70fc0ac57e97cf70500a81b9c)", []string{claude}},
		"cherry picked, own block": {"feat: a\n\n" + claude + "\n\n(cherry picked from commit 15b07ba17c22f4c70fc0ac57e97cf70500a81b9c)", []string{claude}},
		"cherry picked subject":    {claude + "\n\n(cherry picked from commit 15b07ba17c22f4c70fc0ac57e97cf70500a81b9c)", nil},
		"after an issue line":      {"feat: a\n\nbody\n\nFixes #12\n" + claude, []string{claude}},
		"after a CI marker":        {"feat: a\n\n[skip ci]\n" + claude, []string{claude}},
		"after prose with a colon": {"feat: a\n\nNote: this\nis prose\n  indented\n" + claude, []string{claude}},
		"before other text":        {"feat: a\n\n" + claude + "\nFixes #12", nil},
		"squash separator":         {"feat: a (#1)\n\n* one\n\n* two\n\n---------\n\n" + claude, []string{claude}},
		"subject only":             {claude, nil},
		"subject paragraph":        {"feat: a\n" + claude, nil},
		"blank then one paragraph": {"\n\n" + claude, nil},
		"mid body":                 {"feat: a\n\n" + claude + "\n\nmore prose", nil},
		"inside prose":             {"feat: a\n\nThis removes the line\n" + claude + "\nfrom every commit", nil},
		"code fence":               {"feat: a\n\n```\n" + claude + "\n```", nil},
		"starts indented":          {"feat: a\n\n  " + claude, nil},
		"empty":                    {"", nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := trailerText(tc.message); !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTrailersOnAHostileMessage(t *testing.T) {
	start := time.Now()
	long := "feat: a\n\n" + strings.Repeat("X-Note: "+strings.Repeat("é", 2000)+"\n", 10000)
	got, whole := Trailers(long)
	size := 0
	for _, tr := range got {
		size += len(tr.String())
	}
	if whole || len(got) == 0 || size > maxTrailerBlock {
		t.Fatalf("%d trailers of %d bytes, whole %v", len(got), size, whole)
	}
	rules, err := NewRules(nil, nil, []string{`^(([a-z-]+)+)+: .*(a+)+$`})
	if err != nil {
		t.Fatal(err)
	}
	NewCollector(rules).Message("a", long)
	NewCollector(rules).Message("a", "feat: a\n\nX: "+strings.Repeat("a", 1<<20))
	NewCollector(rules).Message("a", "feat: a\n\nX: a\n"+strings.Repeat(" "+strings.Repeat("a", 900)+"\n", 5000))
	NewCollector(rules).Message("a", "feat: a\n\nX: a\n"+strings.Repeat(" a\n", 1<<20))
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
}

// However many trailers a message has and however long one is, the last is read, or the evidence
// says that some were not.
func TestNoTrailerIsMissedInSilence(t *testing.T) {
	const claude = "Co-Authored-By: Claude <noreply@anthropic.com>"
	signed := "Signed-off-by: A <a@example.org>\n"
	long := "Co-Authored-By: " + strings.Repeat("Claude ", 300) + "<noreply@anthropic.com>"
	unread := []string{"unread_trailers:abcdefa"}
	for name, tc := range map[string]struct {
		message  string
		authored bool
		reasons  []string
	}{
		"after 60 others":              {"feat: a\n\n" + strings.Repeat(signed, 60) + claude, true, nil},
		"a long value":                 {"feat: a\n\n" + long, true, nil},
		"at the end of a huge block":   {"feat: a\n\n" + strings.Repeat(signed, 5000) + claude, true, unread},
		"at the start of a huge block": {"feat: a\n\n" + claude + "\n" + strings.Repeat(signed, 5000), false, unread},
		"one huge line":                {"feat: a\n\nX: " + strings.Repeat("a", maxTrailerBlock), false, unread},
		"a huge body before the block": {"feat: a\n\n" + strings.Repeat("prose\n", 50000) + "\n" + claude, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewCollector(rules(t, nil, nil, nil))
			c.Message("abcdefabcdef", tc.message)
			if r := c.Result(); r.Authored != tc.authored || !slices.Equal(r.Reasons, tc.reasons) || (r.Evidence == Complete) != (tc.reasons == nil) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestCleanText(t *testing.T) {
	if got := CleanText("  a\r\nb\x1b[31m\u202e\tc\xff ", 300); got != "a  b[31m c" {
		t.Fatalf("%q", got)
	}
	if got := CleanText(strings.Repeat("é", 400), 300); utf8.RuneCountInString(got) != 300 {
		t.Fatalf("%d characters", utf8.RuneCountInString(got))
	}
}

func rules(t *testing.T, identities, ignore, trailers []string) Rules {
	t.Helper()
	r, err := NewRules(identities, ignore, trailers)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Real trailers found in public commits on GitHub in December 2026, one or more for each entry
// of DefaultTrailers and in its order.
func TestDefaultTrailersMatchWhatToolsWrite(t *testing.T) {
	examples := [][]string{
		{"Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>", "Co-authored-by: Claude <noreply@anthropic.com>"},
		{"Co-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>", "Co-authored-by: Copilot App <223556219+Copilot@users.noreply.github.com>"},
		{"Co-authored-by: Cursor <cursoragent@cursor.com>"},
		{"Co-authored-by: Codex <noreply@openai.com>", "Co-authored-by: OpenAI Codex <noreply@openai.com>"},
		{"Co-authored-by: Amp <amp@ampcode.com>"},
		{"Co-authored-by: devin-ai-integration[bot] <devin-ai-integration[bot]@users.noreply.github.com>"},
		{"Co-authored-by: opencode <noreply@opencode.ai>", "Co-authored-by: OpenCode <opencode@opencode.ai>"},
	}
	if len(examples) != len(DefaultTrailers) {
		t.Fatalf("%d examples for %d default patterns", len(examples), len(DefaultTrailers))
	}
	for i, lines := range examples {
		// Each pattern alone, so one pattern cannot cover for another.
		only := rules(t, nil, nil, DefaultTrailers[i:i+1])
		for _, line := range lines {
			c := NewCollector(only)
			c.Message("a", "feat: a\n\n"+line)
			if r := c.Result(); !r.Authored || r.Commits != 1 || !slices.Equal(r.Sources, []string{SourceTrailer}) {
				t.Errorf("%s does not match %q: %+v", DefaultTrailers[i], line, r)
			}
		}
	}
}

func TestDefaultTrailersLeavePeopleAlone(t *testing.T) {
	c := NewCollector(rules(t, nil, nil, nil))
	for i, line := range []string{
		"Co-Authored-By: Claude Monet <monet@example.org>",
		"Co-Authored-By: Copilot Fan <copilot.fan@example.org>",
		"Co-Authored-By: X <123+copilotfan@users.noreply.github.com>",
		"Signed-off-by: Claude <noreply@anthropic.com>",
		"Co-Authored-By: a <noreply@anthropic.com.example.org>",
		"Co-Authored-By: a <noreply@anthropicXcom>",
		"Fixes: noreply@anthropic.com",
		"Generated-by: buf",
	} {
		c.Message(fmt.Sprint(i), "feat: a\n\n"+line)
	}
	if r := c.Result(); r.Authored || r.Commits != 0 || r.Scanned != 8 || r.Evidence != Complete {
		t.Fatalf("%+v", r)
	}
}

func TestAccounts(t *testing.T) {
	person := Account{"alice", "User"}
	web := Account{"web-flow", "User"}
	for name, tc := range map[string]struct {
		rules             Rules
		author, committer Account
		sources           []string
		identities        []string
		reasons           []string
	}{
		"person":                      {rules(t, nil, nil, nil), person, person, nil, nil, nil},
		"person, web merge":           {rules(t, nil, nil, nil), person, web, nil, nil, nil},
		"bot":                         {rules(t, nil, nil, nil), Account{"Copilot", "Bot"}, web, []string{SourceBot}, []string{"Copilot"}, nil},
		"bot committer":               {rules(t, nil, nil, nil), person, Account{"claude[bot]", "Bot"}, []string{SourceBot}, []string{"claude[bot]"}, nil},
		"dependency bot":              {rules(t, nil, nil, nil), Account{"dependabot[bot]", "Bot"}, web, nil, nil, nil},
		"dependency bot, ignore none": {rules(t, nil, []string{}, nil), Account{"dependabot[bot]", "Bot"}, web, []string{SourceBot}, []string{"dependabot[bot]"}, nil},
		"ignore replaces the list":    {rules(t, nil, []string{"Copilot"}, nil), Account{"renovate[bot]", "Bot"}, Account{"copilot", "Bot"}, []string{SourceBot}, []string{"renovate[bot]"}, nil},
		"identity, any case":          {rules(t, []string{"My-Agent"}, nil, nil), Account{"my-agent", "User"}, web, []string{SourceIdentity}, []string{"my-agent"}, nil},
		"identity wins over ignore":   {rules(t, []string{"dependabot[bot]"}, nil, nil), Account{"dependabot[bot]", "Bot"}, web, []string{SourceIdentity}, []string{"dependabot[bot]"}, nil},
		"web-flow is never an agent":  {rules(t, []string{"web-flow"}, nil, nil), person, web, nil, nil, nil},
		"lookalike login":             {rules(t, []string{"agent"}, nil, nil), Account{"аgent", "User"}, web, nil, nil, nil},
		"no account":                  {rules(t, nil, nil, nil), Account{}, web, nil, nil, []string{"unlinked_commit:abcdefa"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewCollector(tc.rules)
			c.Accounts("abcdefabcdef", tc.author, tc.committer)
			r := c.Result()
			if r.Authored != (len(tc.sources) > 0) || !slices.Equal(r.Sources, tc.sources) || !slices.Equal(r.Identities, tc.identities) || !slices.Equal(r.Reasons, tc.reasons) {
				t.Fatalf("%+v", r)
			}
			if want := map[bool]string{true: Complete, false: Incomplete}[len(tc.reasons) == 0]; r.Evidence != want {
				t.Fatalf("evidence %q, want %q", r.Evidence, want)
			}
			wantCommits := 0
			if len(tc.sources) > 0 {
				wantCommits = 1
			}
			if r.Commits != wantCommits {
				t.Fatalf("commits %d, want %d", r.Commits, wantCommits)
			}
		})
	}
}

func TestPullAuthors(t *testing.T) {
	c := NewCollector(rules(t, nil, nil, nil))
	c.Pull(12, Account{"Copilot", "Bot"})
	c.Pull(7, Account{})
	r := c.Result()
	// An agent that opened the pull request marks the change, and no commit of it.
	if !r.Authored || r.Commits != 0 || !slices.Equal(r.PullRequests, []int{7, 12}) || !slices.Equal(r.Reasons, []string{"unlinked_pull_request:7"}) {
		t.Fatalf("%+v", r)
	}
}

func TestOneCommitReadTwiceCountsOnce(t *testing.T) {
	c := NewCollector(rules(t, nil, nil, nil))
	msg := "feat: a\n\nCo-Authored-By: Claude <noreply@anthropic.com>"
	for range 2 {
		c.Message("aaaaaaa", msg)
		c.Accounts("aaaaaaa", Account{"Copilot", "Bot"}, Account{"Copilot", "Bot"})
	}
	r := c.Result()
	if r.Commits != 1 || r.Scanned != 1 || !slices.Equal(r.Sources, []string{SourceBot, SourceTrailer}) || len(r.Identities) != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestUnresolvedCommits(t *testing.T) {
	c := NewCollector(rules(t, nil, nil, nil))
	for i := range 9 {
		c.Want(fmt.Sprintf("%07d", i))
	}
	c.Accounts("0000003", Account{"alice", "User"}, Account{"alice", "User"})
	if c.Unresolved() != 8 || c.Wants("0000003") || !c.Wants("0000004") || c.Wants("fffffff") {
		t.Fatalf("unresolved %d", c.Unresolved())
	}
	if r := c.Result(); r.Evidence != Complete {
		t.Fatalf("a reason was named before the caller asked: %+v", r)
	}
	c.NameUnresolved()
	want := []string{
		"unresolved_commit:+3 more", "unresolved_commit:0000000", "unresolved_commit:0000001", "unresolved_commit:0000002",
		"unresolved_commit:0000004", "unresolved_commit:0000005",
	}
	if r := c.Result(); r.Evidence != Incomplete || !slices.Equal(r.Reasons, want) {
		t.Fatalf("%+v", r)
	}
}

func TestResultIsCappedAndClean(t *testing.T) {
	c := NewCollector(rules(t, nil, nil, []string{`^X:`}))
	for i := range 80 {
		c.Message(fmt.Sprint(i), fmt.Sprintf("a\n\nX: %03d \x1b[31m\u202eabc\xff%s", i, strings.Repeat("é", 300)))
		c.Pull(i+1, Account{"alice", "User"})
	}
	r := c.Result()
	if r.Commits != 80 || r.Scanned != 80 || len(r.Identities) != maxIdentities || len(r.PullRequests) != maxPullsListed {
		t.Fatalf("commits %d, scanned %d, identities %d, pulls %d", r.Commits, r.Scanned, len(r.Identities), len(r.PullRequests))
	}
	for _, id := range r.Identities {
		if n := utf8.RuneCountInString(id); n > maxIdentityLen || strings.ContainsAny(id, "\x1b\u202e\ufffd") || !utf8.ValidString(id) {
			t.Fatalf("identity of %d characters: %q", n, id)
		}
	}
}

func TestEmptyResultHasNoNilList(t *testing.T) {
	r := NewCollector(Rules{}).Result()
	want := Result{Evidence: Complete, Reasons: []string{}, PullRequests: []int{}, Identities: []string{}, Sources: []string{}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("%#v", r)
	}
}

func TestNewRulesRefusesABadPattern(t *testing.T) {
	if _, err := NewRules(nil, nil, []string{"ok", "("}); err == nil || !strings.Contains(err.Error(), "trailers[1]") {
		t.Fatalf("err = %v", err)
	}
}
