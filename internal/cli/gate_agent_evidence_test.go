package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/agentevidence"
	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/facts"
	"github.com/glassops-platform/glassops/internal/core/gitref"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
)

const (
	agentsOn      = "  agents:\n    evidence: true\n"
	claudeTrailer = "Co-Authored-By: Claude Opus 5 <noreply@anthropic.com>"
	personLogin   = "alice"
	agentCommits  = "/commits"
)

// agentPull is a pull request the fake GitHub knows.
type agentPull struct {
	author, kind string
	commits      []agentCommit
}

// agentCommit is a commit the fake GitHub knows. An empty login means it is linked to nobody.
type agentCommit struct {
	sha, message, login, kind, committer string
}

func (c agentCommit) json() map[string]any {
	acct := func(login, kind string) any {
		if login == "" {
			return nil
		}
		if kind == "" {
			kind = "User"
		}
		return map[string]any{"login": login, "type": kind}
	}
	committer := c.committer
	if committer == "" {
		committer = c.login
	}
	return map[string]any{
		"sha": c.sha, "commit": map[string]any{"message": c.message},
		"author": acct(c.login, c.kind), "committer": acct(committer, ""),
	}
}

// agentGitHub is a fake GitHub API that knows pull requests, commits and the approvals gate reads.
type agentGitHub struct {
	*httptest.Server
	mu sync.Mutex
	// from maps a commit on main to the pull requests it came from.
	from  map[string][]int
	pulls map[int]agentPull
	// main is the history the commits endpoint lists, newest first.
	main []agentCommit
	// fail answers a request whose path has this suffix, and only one that agentFacts makes.
	failPath   string
	failStatus int
	failBody   string
	failHeader map[string]string
	sleep      time.Duration
	hits       []string
	// next makes the pull request list of every commit name a further page.
	next bool
}

func newAgentGitHub(t *testing.T) *agentGitHub {
	t.Helper()
	g := &agentGitHub{from: map[string][]int{}, pulls: map[int]agentPull{}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.Close)
	return g
}

func (g *agentGitHub) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/repos/"+gateRepo)
	// Every list agentFacts reads asks for 100 a page, and the reads ciFacts makes do not.
	mine := r.URL.Query().Get("per_page") == "100"
	write := func(v any) {
		data, _ := json.Marshal(v)
		_, _ = w.Write(data)
	}
	if mine {
		g.mu.Lock()
		g.hits = append(g.hits, path)
		g.mu.Unlock()
		if g.failPath != "" && strings.HasSuffix(path, g.failPath) {
			time.Sleep(g.sleep)
			for k, v := range g.failHeader {
				w.Header().Set(k, v)
			}
			if g.failStatus != 0 {
				w.WriteHeader(g.failStatus)
			}
			_, _ = w.Write([]byte(g.failBody))
			return
		}
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case parts[0] == "actions":
		write([]any{})
	case path == agentCommits:
		out := []any{}
		for _, c := range g.main {
			out = append(out, c.json())
		}
		write(out)
	case parts[0] == "commits" && len(parts) == 3:
		if g.next {
			w.Header().Set("Link", `<`+g.URL+`/more>; rel="next"`)
		}
		out := []any{}
		for _, n := range g.from[parts[1]] {
			out = append(out, g.pull(n))
		}
		write(out)
	case parts[0] == "pulls" && len(parts) == 2:
		n, _ := strconv.Atoi(parts[1])
		write(g.pull(n))
	case parts[0] == "pulls" && len(parts) == 3:
		n, _ := strconv.Atoi(parts[1])
		out := []any{}
		for _, c := range g.pulls[n].commits {
			out = append(out, c.json())
		}
		write(out)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (g *agentGitHub) pull(n int) map[string]any {
	p := g.pulls[n]
	kind := p.kind
	if kind == "" {
		kind = "User"
	}
	return map[string]any{"number": n, "merged_at": "2026-10-01T00:00:00Z", "user": map[string]any{"login": p.author, "type": kind}, "labels": []any{}}
}

// agentRepo is a git repository with a deployed tag on its first commit.
type agentRepo struct {
	root string
	base string
	api  *agentGitHub
}

func newAgentRepo(t *testing.T, cfg string) *agentRepo {
	t.Helper()
	root := initRepo(t)
	writeRepoFile(t, root, "glassops.yaml", cfg)
	base := commitAll(t, root, "base")
	realGit(t, root, "tag", "-a", "-m", "deployed", "glassops/deployed/qa", base)
	return &agentRepo{root: root, base: base, api: newAgentGitHub(t)}
}

// land commits to main and makes GitHub know the commit as linked to login and merged on the web.
func (r *agentRepo) land(t *testing.T, message, login string) string {
	t.Helper()
	realGit(t, r.root, "commit", "-q", "--allow-empty", "--no-gpg-sign", "-m", message)
	sha := realGit(t, r.root, "rev-parse", "HEAD")
	r.api.main = append([]agentCommit{{sha: sha, message: message, login: login, committer: "web-flow"}}, r.api.main...)
	return sha
}

// gate runs gate for the repository's head with the fake GitHub.
func (r *agentRepo) gate(t *testing.T, cfg string, env map[string]string) (*harness, int) {
	t.Helper()
	h := policyGitHarness(t, r.root, ".", cfg)
	h.env["GITHUB_TOKEN"], h.env["GITHUB_API_URL"] = syntheticToken, r.api.URL
	for k, v := range env {
		h.env[k] = v
	}
	code := h.gate("--target", "qa")
	return h, code
}

func sha(n int) string { return fmt.Sprintf("%040x", n) }

// provenance returns the PERMIT's provenance after checking that the facts, the check and
// gate.json agree with it.
func provenance(t *testing.T, h *harness) permit.Provenance {
	t.Helper()
	p := readPermit(t, h)
	if p.Provenance == nil {
		t.Fatalf("no provenance. output:\n%s", h.out)
	}
	verifySigned(t, p)
	v := *p.Provenance
	d := readFacts(t, h)
	raw, _ := json.Marshal(map[string]any{
		facts.ChangeAgentAuthored: v.AgentAuthored, facts.ChangeAgentEvidence: v.Evidence, facts.ChangeAgentReasons: v.Reasons,
		facts.ChangeAgentCommits: v.Commits, facts.ChangeAgentCommitsScanned: v.CommitsScanned, facts.ChangeAgentPullRequests: v.PullRequests,
		facts.ChangeAgentIdentities: v.Identities, facts.ChangeAgentSources: v.Sources,
	})
	var want map[string]any
	_ = json.Unmarshal(raw, &want)
	for k, w := range want {
		if got, _ := d.Get(k); !reflect.DeepEqual(got, w) {
			t.Errorf("fact %s = %v, the PERMIT says %v", k, got, w)
		}
	}
	c, ok := findCheck(p.Checks, agentEvidenceCheck)
	if !ok || c.Outcome != policy.Skipped {
		t.Errorf("check: %+v", c)
	}
	if got := h.result(t, "gate").Facts["gate.agent_evidence"]; got != v.Evidence {
		t.Errorf("gate.agent_evidence = %v", got)
	}
	if strings.Contains(h.out.String(), syntheticToken) || strings.Contains(fmt.Sprint(p.Checks), syntheticToken) {
		t.Error("the token was printed")
	}
	return v
}

func wantProvenance(t *testing.T, h *harness, want permit.Provenance) {
	t.Helper()
	for _, l := range []*[]string{&want.Reasons, &want.Identities, &want.Sources} {
		if *l == nil {
			*l = []string{}
		}
	}
	if want.PullRequests == nil {
		want.PullRequests = []int{}
	}
	if got := provenance(t, h); !reflect.DeepEqual(got, want) {
		t.Fatalf("provenance\n got %+v\nwant %+v", got, want)
	}
}

const claudeIdentity = "Claude Opus 5 <noreply@anthropic.com>"

// A squash merge whose message a person cleaned still shows the agent, because the pull
// request's own commits are read.
func TestAgentEvidenceSquashWithAStrippedMessage(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	head := r.land(t, "feat: a (#7)", personLogin)
	r.api.from[head] = []int{7}
	r.api.pulls[7] = agentPull{author: personLogin, commits: []agentCommit{
		{sha: sha(1), message: "one\n\n" + claudeTrailer, login: personLogin},
		{sha: sha(2), message: "two", login: personLogin},
	}}
	h, code := r.gate(t, cfg, nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	wantProvenance(t, h, permit.Provenance{
		AgentAuthored: true, Evidence: agentevidence.Complete, Commits: 1, CommitsScanned: 3, PullRequests: []int{7},
		Identities: []string{claudeIdentity}, Sources: []string{agentevidence.SourceTrailer},
	})
	want := []string{"/commits/" + head + "/pulls", "/pulls/7/commits", agentCommits}
	if !slices.Equal(r.api.hits, want) {
		t.Fatalf("requests %v, want %v", r.api.hits, want)
	}
}

func TestAgentEvidencePeopleOnly(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	head := r.land(t, "feat: a (#7)", personLogin)
	r.api.from[head] = []int{7}
	r.api.pulls[7] = agentPull{author: personLogin, commits: []agentCommit{{sha: sha(1), message: "one", login: personLogin}}}
	h, code := r.gate(t, cfg, nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	wantProvenance(t, h, permit.Provenance{Evidence: agentevidence.Complete, CommitsScanned: 2, PullRequests: []int{7}})
}

// Three pull requests in one deploy: one a bot opened, one by a configured identity, one by the
// ignored dependency bot. A fourth commit was pushed straight to main.
func TestAgentEvidenceSeveralPullRequests(t *testing.T) {
	cfg := policyConfig(agentsOn + "    identities: [Team-Agent]\n")
	r := newAgentRepo(t, cfg)
	for i, p := range []agentPull{
		{author: "Copilot", kind: "Bot"}, {author: "team-agent"}, {author: "dependabot[bot]", kind: "Bot"},
	} {
		n := i + 1
		head := r.land(t, fmt.Sprintf("feat: %d (#%d)", n, n), personLogin)
		r.api.from[head] = []int{n}
		p.commits = []agentCommit{{sha: sha(n), message: "x", login: p.author, kind: p.kind}}
		r.api.pulls[n] = p
	}
	r.land(t, "fix: pushed", personLogin)
	h, code := r.gate(t, cfg, nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	wantProvenance(t, h, permit.Provenance{
		AgentAuthored: true, Evidence: agentevidence.Complete, Commits: 2, CommitsScanned: 7, PullRequests: []int{1, 2, 3},
		Identities: []string{"Copilot", "team-agent"}, Sources: []string{agentevidence.SourceBot, agentevidence.SourceIdentity},
	})
}

// A merge commit workflow: the branch commits are in the range and in the pull request, and each
// counts once. Only the merge itself asks for its pull requests.
func TestAgentEvidenceMergeCommits(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	realGit(t, r.root, "checkout", "-q", "-b", "topic")
	var branch []agentCommit
	for i := range 3 {
		msg := fmt.Sprintf("step %d\n\n%s", i, claudeTrailer)
		realGit(t, r.root, "commit", "-q", "--allow-empty", "--no-gpg-sign", "-m", msg)
		branch = append(branch, agentCommit{sha: realGit(t, r.root, "rev-parse", "HEAD"), message: msg, login: personLogin})
	}
	realGit(t, r.root, "checkout", "-q", "main")
	realGit(t, r.root, "merge", "-q", "--no-ff", "--no-gpg-sign", "-m", "Merge pull request #9", "topic")
	head := realGit(t, r.root, "rev-parse", "HEAD")
	r.api.main = []agentCommit{{sha: head, login: personLogin, committer: "web-flow"}}
	r.api.from[head] = []int{9}
	r.api.pulls[9] = agentPull{author: personLogin, commits: branch}
	h, code := r.gate(t, cfg, nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	wantProvenance(t, h, permit.Provenance{
		AgentAuthored: true, Evidence: agentevidence.Complete, Commits: 3, CommitsScanned: 4, PullRequests: []int{9},
		Identities: []string{claudeIdentity}, Sources: []string{agentevidence.SourceTrailer},
	})
	if len(r.api.hits) != 3 {
		t.Fatalf("requests %v", r.api.hits)
	}
}

func TestAgentEvidenceNothingToDeployAgain(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	h, code := r.gate(t, cfg, nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	wantProvenance(t, h, permit.Provenance{Evidence: agentevidence.Complete})
	if len(r.api.hits) != 0 {
		t.Fatalf("requests %v", r.api.hits)
	}
}

func TestAgentEvidenceOnAPullRequest(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	r.land(t, "the test merge", "")
	r.api.pulls[7] = agentPull{author: "Copilot", kind: "Bot", commits: []agentCommit{{sha: sha(1), message: "one", login: personLogin}}}
	h, code := r.gate(t, cfg, map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/7/merge"})
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	wantProvenance(t, h, permit.Provenance{
		AgentAuthored: true, Evidence: agentevidence.Complete, CommitsScanned: 1, PullRequests: []int{7},
		Identities: []string{"Copilot"}, Sources: []string{agentevidence.SourceBot},
	})
}

// Every way the evidence can be incomplete gives its reason, and none of them changes what gate
// decides or how it exits.
func TestAgentEvidenceIncompleteNeverChangesTheVerdict(t *testing.T) {
	const pullCommits = "/pulls/7/commits"
	setup := func(r *agentRepo, head string) {
		r.api.from[head] = []int{7}
		r.api.pulls[7] = agentPull{author: personLogin, commits: []agentCommit{{sha: sha(1), message: "one", login: personLogin}}}
	}
	many := func(n int) []agentCommit {
		out := make([]agentCommit, n)
		for i := range out {
			out[i] = agentCommit{sha: sha(i + 1), login: personLogin}
		}
		return out
	}
	for name, tc := range map[string]struct {
		arrange func(t *testing.T, r *agentRepo, head string)
		env     map[string]string
		reason  string
	}{
		"no token":           {nil, map[string]string{"GITHUB_TOKEN": ""}, agentevidence.ReasonNoToken},
		"server error":       {func(_ *testing.T, r *agentRepo, _ string) { r.api.failPath, r.api.failStatus = pullCommits, 500 }, nil, agentevidence.ReasonAPI},
		"not JSON":           {func(_ *testing.T, r *agentRepo, _ string) { r.api.failPath, r.api.failBody = pullCommits, "<html>" }, nil, agentevidence.ReasonAPI},
		"history unreadable": {func(_ *testing.T, r *agentRepo, _ string) { r.api.failPath, r.api.failStatus = agentCommits, 404 }, nil, agentevidence.ReasonAPI},
		"permission":         {func(_ *testing.T, r *agentRepo, _ string) { r.api.failPath, r.api.failStatus = pullCommits, 403 }, nil, agentevidence.ReasonForbidden},
		"secondary rate limit": {func(_ *testing.T, r *agentRepo, _ string) {
			r.api.failPath, r.api.failStatus, r.api.failBody = pullCommits, 403, `{"message":"You have exceeded a secondary rate limit."}`
		}, nil, agentevidence.ReasonRateLimited},
		"429": {func(_ *testing.T, r *agentRepo, _ string) { r.api.failPath, r.api.failStatus = pullCommits, 429 }, nil, agentevidence.ReasonRateLimited},
		"too slow": {func(t *testing.T, r *agentRepo, _ string) {
			old := agentReadBudget
			agentReadBudget = 50 * time.Millisecond
			t.Cleanup(func() { agentReadBudget = old })
			r.api.failPath, r.api.sleep, r.api.failBody = pullCommits, 300*time.Millisecond, "[]"
		}, nil, agentevidence.ReasonAPI},
		"author linked to nobody": {func(_ *testing.T, r *agentRepo, _ string) { r.api.pulls[7].commits[0].login = "" }, nil, "unlinked_commit:0000000"},
		"commit GitHub lacks":     {func(_ *testing.T, r *agentRepo, _ string) { r.api.main = nil }, nil, "unresolved_commit:"},
		"longest pull request": {func(_ *testing.T, r *agentRepo, _ string) {
			r.api.pulls[7] = agentPull{author: personLogin, commits: many(250)}
		}, nil, agentevidence.ReasonManyCommits},
		"more pull requests than a page": {func(_ *testing.T, r *agentRepo, _ string) { r.api.next = true }, nil, agentevidence.ReasonManyPulls},
		"more pull requests than the cap": {func(_ *testing.T, r *agentRepo, head string) {
			for n := range maxAgentPulls {
				r.api.from[head] = append(r.api.from[head], 100+n)
				r.api.pulls[100+n] = agentPull{author: personLogin}
			}
		}, nil, agentevidence.ReasonManyPulls},
		"no deployed tag": {func(t *testing.T, r *agentRepo, _ string) {
			realGit(t, r.root, "tag", "-d", "glassops/deployed/qa")
		}, nil, agentevidence.ReasonNoTag},
		"tag on another line": {func(t *testing.T, r *agentRepo, _ string) {
			realGit(t, r.root, "checkout", "-q", "--orphan", "other")
			other := commitAll(t, r.root, "other")
			realGit(t, r.root, "tag", "-f", "-a", "-m", "deployed", "glassops/deployed/qa", other)
			realGit(t, r.root, "checkout", "-q", "main")
		}, nil, agentevidence.ReasonTagNotAncestor},
	} {
		t.Run(name, func(t *testing.T) {
			codes, allow := map[bool]int{}, map[bool]bool{}
			for _, on := range []bool{false, true} {
				cfg := gateConfig
				if on {
					cfg = policyConfig(agentsOn)
				}
				r := newAgentRepo(t, cfg)
				head := r.land(t, "feat: a (#7)", personLogin)
				setup(r, head)
				if tc.arrange != nil {
					tc.arrange(t, r, head)
				}
				old := gateRemoteTag
				gateRemoteTag = func(gitref.Runner, string, string, string) (bool, error) { return false, nil }
				h, code := r.gate(t, cfg, tc.env)
				gateRemoteTag = old
				codes[on], allow[on] = code, readPermit(t, h).Allow
				if !on {
					continue
				}
				got := provenance(t, h)
				if got.Evidence != agentevidence.Incomplete || !slices.ContainsFunc(got.Reasons, func(s string) bool { return strings.HasPrefix(s, tc.reason) }) {
					t.Errorf("evidence %q, reasons %v, want %s", got.Evidence, got.Reasons, tc.reason)
				}
			}
			if codes[true] != codes[false] || allow[true] != allow[false] || codes[true] != exitcode.OK || !allow[true] {
				t.Errorf("exit %v, allow %v", codes, allow)
			}
		})
	}
}

// What was found before a read failed stays: false under incomplete evidence never replaces a
// true that was already seen.
func TestAgentEvidenceKeepsWhatItFoundBeforeAFailure(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	r.land(t, "feat: a\n\n"+claudeTrailer, personLogin)
	r.api.failPath, r.api.failStatus = "/pulls", 500
	h, code := r.gate(t, cfg, nil)
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	wantProvenance(t, h, permit.Provenance{
		AgentAuthored: true, Evidence: agentevidence.Incomplete, Reasons: []string{agentevidence.ReasonAPI}, Commits: 1, CommitsScanned: 1,
		Identities: []string{claudeIdentity}, Sources: []string{agentevidence.SourceTrailer},
	})
}

// The check names the permission the refused read needs, and repeats only a clean start of what
// the API said.
func TestAgentEvidenceErrorText(t *testing.T) {
	cfg := policyConfig(agentsOn)
	for path, want := range map[string]string{"/pulls": "pull-requests: read", agentCommits: "contents: read"} {
		r := newAgentRepo(t, cfg)
		r.land(t, "feat: a", personLogin)
		body, _ := json.Marshal(map[string]string{"message": "no\x1b[31m\n" + strings.Repeat("x", 5000)})
		r.api.failPath, r.api.failStatus, r.api.failBody = path, 403, string(body)
		h, code := r.gate(t, cfg, nil)
		if code != exitcode.OK {
			t.Fatalf("exit %d, output:\n%s", code, h.out)
		}
		provenance(t, h)
		c, _ := findCheck(readPermit(t, h).Checks, agentEvidenceCheck)
		if !strings.Contains(c.Detail, "needs the "+want+" permission") || strings.ContainsAny(c.Detail, "\x1b\n") || len(c.Detail) > 600 {
			t.Errorf("%s: %d bytes: %q", path, len(c.Detail), c.Detail)
		}
	}
}

func TestAgentEvidenceShallowCloneAndOtherCI(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	r.land(t, "feat: a", personLogin)
	r.land(t, "feat: b\n\n"+claudeTrailer, personLogin)
	clone := t.TempDir()
	realGit(t, clone, "clone", "-q", "--depth", "1", "file://"+filepath.ToSlash(r.root), "c")
	h := policyGitHarness(t, filepath.Join(clone, "c"), ".", cfg)
	h.env["GITHUB_TOKEN"], h.env["GITHUB_API_URL"] = syntheticToken, r.api.URL
	old := gateRemoteTag
	gateRemoteTag = func(gitref.Runner, string, string, string) (bool, error) { return false, nil }
	t.Cleanup(func() { gateRemoteTag = old })
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := provenance(t, h); !got.AgentAuthored || got.CommitsScanned != 1 || !slices.Contains(got.Reasons, agentevidence.ReasonShallow) {
		t.Fatalf("shallow: %+v", got)
	}

	// Outside GitHub the trailers in git are all there is.
	h = policyGitHarness(t, r.root, ".", cfg)
	args := []string{"gate", "--target", "qa", "--dir", h.dir, "--ci", "local"}
	if code := Execute(h.app, args); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := provenance(t, h); !got.AgentAuthored || got.Commits != 1 || got.CommitsScanned != 2 || !slices.Equal(got.Reasons, []string{agentevidence.ReasonCI}) {
		t.Fatalf("local: %+v", got)
	}
}

func TestAgentEvidenceTooManyCommits(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	h := policyGitHarness(t, r.root, ".", cfg)
	real := h.app.Run
	h.env["GITHUB_TOKEN"], h.env["GITHUB_API_URL"] = syntheticToken, r.api.URL
	// The range is made up, because 501 real commits take too long to write.
	head := h.env["GITHUB_SHA"]
	h.app.Run = func(dir, name string, args ...string) ([]byte, error) {
		if name != "git" || args[0] != "log" {
			return real(dir, name, args...)
		}
		var b strings.Builder
		at := head
		for i := range maxAgentCommits + 1 {
			next := sha(i + 1)
			fmt.Fprintf(&b, "%s\x00%s\x00m\x00", at, next)
			at = next
		}
		return []byte(b.String()), nil
	}
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	got := provenance(t, h)
	if got.CommitsScanned != maxAgentCommits || !slices.Contains(got.Reasons, agentevidence.ReasonManyCommits) || !slices.Contains(got.Reasons, agentevidence.ReasonManyPulls) {
		t.Fatalf("%+v", got)
	}
	if n := len(r.api.hits); n != maxAgentPulls+1 {
		t.Fatalf("%d requests", n)
	}
}

func TestAgentEvidencePanicIsIncomplete(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	r.land(t, "feat: a", personLogin)
	h := policyGitHarness(t, r.root, ".", cfg)
	real := h.app.Run
	h.app.Run = func(dir, name string, args ...string) ([]byte, error) {
		if name == "git" && args[0] == "log" {
			panic("synthetic")
		}
		return real(dir, name, args...)
	}
	if code := h.gate("--target", "qa"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if got := provenance(t, h); got.Evidence != agentevidence.Incomplete || !slices.Contains(got.Reasons, agentevidence.ReasonInternal) {
		t.Fatalf("%+v", got)
	}
}

// With the feature off, or for a target or a kind that has no evidence, nothing is written and
// nothing is read.
func TestAgentEvidenceOffWritesNothing(t *testing.T) {
	for name, tc := range map[string]struct{ cfg, target string }{
		"not configured":   {gateConfig, "qa"},
		"evidence false":   {policyConfig("  agents:\n    evidence: false\n    identities: [x]\n"), "qa"},
		"ephemeral target": {policyConfig(agentsOn), "scratch"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAgentRepo(t, tc.cfg)
			r.land(t, "feat: a\n\n"+claudeTrailer, personLogin)
			h := policyGitHarness(t, r.root, ".", tc.cfg)
			h.env["GITHUB_TOKEN"], h.env["GITHUB_API_URL"] = syntheticToken, r.api.URL
			if code := h.gate("--target", tc.target); code != exitcode.OK {
				t.Fatalf("exit %d, output:\n%s", code, h.out)
			}
			if len(r.api.hits) != 0 {
				t.Errorf("requests %v", r.api.hits)
			}
			for _, f := range []string{"permit.json", "facts.json", filepath.Join("results", "gate.json")} {
				data, err := os.ReadFile(filepath.Join(h.dir, ".glassops", f))
				if err != nil {
					t.Fatal(err)
				}
				for _, word := range []string{"provenance", "change.agent_", "agent.evidence", "gate.agent_evidence"} {
					if strings.Contains(string(data), word) {
						t.Errorf("%s holds %q", f, word)
					}
				}
			}
		})
	}
}

// A plan file cannot claim that people wrote the change.
func TestAgentFactsCannotComeFromThePlanFile(t *testing.T) {
	r := newAgentRepo(t, gateConfig)
	h := policyGitHarness(t, r.root, ".", gateConfig)
	cs := providersChangeSetForgery()
	cs.Facts[facts.ChangeAgentAuthored], cs.Facts[facts.ChangeAgentEvidence] = false, agentevidence.Complete
	writeGatePlan(t, h, cs)
	h.gate("--target", "qa")
	d := readFacts(t, h)
	for _, k := range []string{facts.ChangeAgentAuthored, facts.ChangeAgentEvidence} {
		if v, ok := d.Get(k); ok {
			t.Errorf("%s = %v from the plan file", k, v)
		}
	}
}

// The facts are set before the rules run, so a project's own rule can deny on them. No built-in
// rule reads them.
func TestAgentFactsReachTheRules(t *testing.T) {
	cfg := policyConfig(agentsOn)
	r := newAgentRepo(t, cfg)
	r.land(t, "feat: a\n\n"+claudeTrailer, personLogin)
	h := policyGitHarness(t, r.root, ".", cfg)
	h.env["GITHUB_TOKEN"], h.env["GITHUB_API_URL"] = syntheticToken, r.api.URL
	gateRules = func() []policy.Rule {
		return []policy.Rule{ruleFunc{name: "own.no_agents", fn: func(in policy.Input) []policy.Result {
			res := policy.Result{Rule: "own.no_agents", Outcome: policy.Pass}
			if v, _ := in.Facts.Bool(facts.ChangeAgentAuthored); v {
				res.Outcome = policy.Fail
			}
			return []policy.Result{res}
		}}}
	}
	if code := h.gate("--target", "qa"); code != exitcode.Fail || readPermit(t, h).Allow {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
}

func TestAgentEvidenceOnAPolicyPermit(t *testing.T) {
	h, _, code := moveGate(t, emptyPlan(), policyConfig(priorOn+agentsOn), policyConfig(priorOn+laterBlackout), nul("glassops.yaml"), map[string]string{
		"rev-parse --is-shallow-repository": "false\n",
		fmt.Sprintf("log -z --no-show-signature --no-color --encoding=UTF-8 --max-count=%d --format=%%H%%x00%%P%%x00%%B %s..%s --", maxAgentCommits+1, policyTagSHA, gateSHA): gateSHA + "\x00" + policyTagSHA + "\x00policy\n\n" + claudeTrailer + "\n\x00",
	})
	if code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	if p := readPermit(t, h); p.Kind != permit.KindPolicy {
		t.Fatalf("kind %q", p.Kind)
	}
	if got := provenance(t, h); !got.AgentAuthored || got.Commits != 1 || !slices.Equal(got.Reasons, []string{agentevidence.ReasonNoToken}) {
		t.Fatalf("%+v", got)
	}
}
