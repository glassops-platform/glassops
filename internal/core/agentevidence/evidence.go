// Package agentevidence decides, from commits and pull requests someone else read, whether a
// change shows the work of a coding agent, and how complete that evidence is. It reads nothing
// itself. What it finds is evidence and never a control: an agent that uses a person's token and
// leaves no trailer looks like that person.
package agentevidence

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// How a sign of an agent was found.
const (
	SourceIdentity = "configured_identity"
	SourceBot      = "bot_account"
	SourceTrailer  = "commit_trailer"
)

// Reasons the evidence is incomplete. A reason that names a commit or a pull request has a
// colon and the name after it.
const (
	ReasonNoTag          = "no_deployed_tag"
	ReasonTagNotAncestor = "tag_not_ancestor"
	ReasonShallow        = "shallow_clone"
	ReasonRange          = "range_unreadable"
	ReasonCI             = "ci_not_supported"
	ReasonNoToken        = "no_api_token"
	ReasonForbidden      = "api_forbidden"
	ReasonRateLimited    = "rate_limited"
	ReasonAPI            = "api_error"
	ReasonManyCommits    = "too_many_commits"
	ReasonManyPulls      = "too_many_pull_requests"
	ReasonInternal       = "internal_error"

	reasonUnlinkedCommit = "unlinked_commit"
	reasonUnlinkedPull   = "unlinked_pull_request"
	reasonUnresolved     = "unresolved_commit"
	reasonUnreadTrailers = "unread_trailers"
)

// Values of Result.Evidence.
const (
	Complete   = "complete"
	Incomplete = "incomplete"
)

// Caps on what a result lists. The counts are not capped.
const (
	maxIdentities   = 50
	maxIdentityLen  = 100
	maxPullsListed  = 50
	maxNamedReasons = 5
)

// webFlow is the committer GitHub records for a merge, a squash or an edit made on the web. It is
// not a person and not an agent.
const webFlow = "web-flow"

// DefaultIgnore are the bot accounts that are not agents when policy.agents.ignore is not set.
var DefaultIgnore = []string{
	"dependabot[bot]", "renovate[bot]", "github-actions[bot]", "pre-commit-ci[bot]", "github-merge-queue[bot]",
}

// DefaultTrailers are the trailers coding tools write, when policy.agents.trailers is not set.
// They match the tool's address and not the name before it, so a person called Claude is not an
// agent. Each has a real example in the tests.
var DefaultTrailers = []string{
	`^Co-Authored-By:.*<noreply@anthropic\.com>$`,
	`^Co-Authored-By:.*<([0-9]+\+)?copilot(-swe-agent\[bot\])?@users\.noreply\.github\.com>$`,
	`^Co-Authored-By:.*<cursoragent@cursor\.com>$`,
	`^Co-Authored-By:.*<noreply@openai\.com>$`,
	`^Co-Authored-By:.*<amp@ampcode\.com>$`,
	`^Co-Authored-By:.*<([0-9]+\+)?devin-ai-integration\[bot\]@users\.noreply\.github\.com>$`,
	`^Co-Authored-By:.*<[a-z]+@opencode\.ai>$`,
}

// CompileTrailer compiles one policy.agents.trailers pattern. Patterns ignore case.
func CompileTrailer(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile("(?i)" + pattern)
}

// Rules say what counts as an agent.
type Rules struct {
	identities map[string]bool
	ignore     map[string]bool
	trailers   []*regexp.Regexp
}

// NewRules returns the rules for a policy.agents block. A nil ignore or trailers means the
// built-in list, and an empty one means none.
func NewRules(identities, ignore, trailers []string) (Rules, error) {
	if ignore == nil {
		ignore = DefaultIgnore
	}
	if trailers == nil {
		trailers = DefaultTrailers
	}
	r := Rules{identities: loginSet(identities), ignore: loginSet(ignore)}
	for i, p := range trailers {
		re, err := CompileTrailer(p)
		if err != nil {
			return Rules{}, fmt.Errorf("trailers[%d]: %w", i, err)
		}
		r.trailers = append(r.trailers, re)
	}
	return r, nil
}

// IsIdentity reports whether login is a configured agent identity.
func (r Rules) IsIdentity(login string) bool {
	return login != "" && r.identities[strings.ToLower(login)]
}

func loginSet(logins []string) map[string]bool {
	set := make(map[string]bool, len(logins))
	for _, l := range logins {
		set[strings.ToLower(l)] = true
	}
	return set
}

// Account is a GitHub account. An empty Login means GitHub links the commit or the pull request
// to no account.
type Account struct {
	Login string
	Type  string
}

// Result is what a change showed.
type Result struct {
	// Authored is true when anything read shows an agent. Under incomplete evidence, false means
	// none was found in what was read.
	Authored bool
	// Evidence is Complete or Incomplete, and Reasons says why it is incomplete.
	Evidence string
	Reasons  []string
	// Commits is how many commits show an agent, of the Scanned that were read. A squash commit
	// and the commits it folds all count.
	Commits int
	Scanned int
	// PullRequests are the numbers of the pull requests read.
	PullRequests []int
	// Identities are the logins and trailer values found.
	Identities []string
	Sources    []string
}

// Collector gathers what was read of one change.
type Collector struct {
	rules      Rules
	messages   map[string]bool
	resolved   map[string]bool
	wanted     map[string]bool
	flagged    map[string]bool
	pulls      map[int]bool
	authored   bool
	identities map[string]bool
	sources    map[string]bool
	reasons    map[string]bool
	named      map[string]map[string]bool
}

// NewCollector returns an empty Collector.
func NewCollector(rules Rules) *Collector {
	return &Collector{
		rules: rules, messages: map[string]bool{}, resolved: map[string]bool{}, wanted: map[string]bool{},
		flagged: map[string]bool{}, pulls: map[int]bool{}, identities: map[string]bool{}, sources: map[string]bool{},
		reasons: map[string]bool{}, named: map[string]map[string]bool{},
	}
}

// Message reads the trailers of a commit's message.
func (c *Collector) Message(sha, message string) {
	c.messages[sha] = true
	trailers, whole := Trailers(message)
	if !whole {
		c.name(reasonUnreadTrailers, short(sha))
	}
	for _, t := range trailers {
		line := t.String()
		for _, re := range c.rules.trailers {
			if re.MatchString(line) {
				c.found(SourceTrailer, t.Value)
				c.flagged[sha] = true
				break
			}
		}
	}
}

// Accounts reads the GitHub accounts of a commit's author and committer.
func (c *Collector) Accounts(sha string, author, committer Account) {
	c.resolved[sha] = true
	for _, a := range []Account{author, committer} {
		switch {
		case a.Login == "":
			c.name(reasonUnlinkedCommit, short(sha))
		case c.account(a):
			c.flagged[sha] = true
		}
	}
}

// Pull reads a pull request's author.
func (c *Collector) Pull(number int, author Account) {
	c.pulls[number] = true
	if author.Login == "" {
		c.name(reasonUnlinkedPull, fmt.Sprint(number))
		return
	}
	c.account(author)
}

// HasPull reports whether the pull request was read.
func (c *Collector) HasPull(number int) bool { return c.pulls[number] }

// Want says that the accounts of this commit are part of the evidence.
func (c *Collector) Want(sha string) { c.wanted[sha] = true }

// Unresolved returns how many wanted commits have no accounts yet.
func (c *Collector) Unresolved() int {
	n := 0
	for sha := range c.wanted {
		if !c.resolved[sha] {
			n++
		}
	}
	return n
}

// Wants reports whether sha is wanted and has no accounts yet.
func (c *Collector) Wants(sha string) bool { return c.wanted[sha] && !c.resolved[sha] }

// NameUnresolved records each wanted commit with no accounts as a reason. The caller calls it
// only when it read everything it meant to, since a read that failed has a reason of its own.
func (c *Collector) NameUnresolved() {
	for sha := range c.wanted {
		if !c.resolved[sha] {
			c.name(reasonUnresolved, short(sha))
		}
	}
}

// Reason records that the evidence is incomplete.
func (c *Collector) Reason(code string) { c.reasons[code] = true }

func (c *Collector) name(code, what string) {
	if c.named[code] == nil {
		c.named[code] = map[string]bool{}
	}
	c.named[code][what] = true
}

// account records a when it is an agent, and reports whether it is.
func (c *Collector) account(a Account) bool {
	login := strings.ToLower(a.Login)
	switch {
	case login == webFlow:
		return false
	case c.rules.identities[login]:
		c.found(SourceIdentity, a.Login)
		return true
	case a.Type == "Bot" && !c.rules.ignore[login]:
		c.found(SourceBot, a.Login)
		return true
	}
	return false
}

func (c *Collector) found(source, identity string) {
	c.authored = true
	c.sources[source] = true
	if identity = Clean(identity); identity != "" {
		c.identities[identity] = true
	}
}

// Result returns what was gathered. Its lists are sorted and never nil.
func (c *Collector) Result() Result {
	reasons := keys(c.reasons)
	for code, set := range c.named {
		names := keys(set)
		for i, n := range names {
			if i == maxNamedReasons {
				reasons = append(reasons, fmt.Sprintf("%s:+%d more", code, len(names)-i))
				break
			}
			reasons = append(reasons, code+":"+n)
		}
	}
	slices.Sort(reasons)
	scanned := map[string]bool{}
	for _, set := range []map[string]bool{c.messages, c.resolved} {
		for sha := range set {
			scanned[sha] = true
		}
	}
	pulls := make([]int, 0, len(c.pulls))
	for n := range c.pulls {
		pulls = append(pulls, n)
	}
	slices.Sort(pulls)
	res := Result{
		Authored: c.authored, Evidence: Complete, Reasons: reasons,
		Commits: len(c.flagged), Scanned: len(scanned),
		PullRequests: pulls[:min(len(pulls), maxPullsListed)],
		Sources:      keys(c.sources),
	}
	ids := keys(c.identities)
	res.Identities = ids[:min(len(ids), maxIdentities)]
	if len(reasons) > 0 {
		res.Evidence = Incomplete
	}
	return res
}

// Clean makes a value taken from a commit or an account safe to sign and to print: valid text,
// no control or formatting characters, and at most 100 characters.
func Clean(s string) string { return CleanText(s, maxIdentityLen) }

// CleanText is Clean for a longer text, of at most limit characters. A line break becomes a space.
func CleanText(s string, limit int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case r == unicode.ReplacementChar || !unicode.IsPrint(r):
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > limit {
		s = strings.TrimSpace(string(r[:limit]))
	}
	return s
}

func keys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
