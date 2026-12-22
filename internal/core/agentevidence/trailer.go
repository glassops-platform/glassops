package agentevidence

import (
	"regexp"
	"strings"
)

// maxTrailerBlock is how many bytes of a commit message's last paragraph are read, from its end.
// A longer one is reported, so a trailer in the rest is never missed without a word.
const maxTrailerBlock = 64 << 10

var (
	tokenPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)
	cherryPick   = regexp.MustCompile(`^\(cherry picked from commit [0-9a-f]{7,64}\)$`)
)

// Trailer is one line of a commit message's trailer block.
type Trailer struct {
	Key   string
	Value string
}

// String is the trailer as "Key: value", the text a pattern is matched against.
func (t Trailer) String() string { return t.Key + ": " + t.Value }

// Trailers returns the trailers of a commit message: the unbroken run of "Token: value" lines
// that ends its last paragraph, when that paragraph is not the subject. A line that starts with a
// space continues the trailer before it, and the line git cherry-pick -x adds is skipped. Lines
// before the run may be anything, such as "Fixes #12", but a trailer with other text after it is
// part of that text and not a trailer. whole is false when the paragraph is too long to read all
// of it.
func Trailers(message string) (trailers []Trailer, whole bool) {
	lines := strings.Split(strings.ReplaceAll(message, "\r\n", "\n"), "\n")
	end := len(lines)
	for end > 0 && (blank(lines[end-1]) || cherryPick.MatchString(lines[end-1])) {
		end--
	}
	start := end
	for start > 0 && !blank(lines[start-1]) {
		start--
	}
	if blank(strings.Join(lines[:start], "")) {
		// One paragraph is the subject.
		return nil, true
	}
	first, size := end, 0
	for first > start && size+len(lines[first-1])+1 <= maxTrailerBlock {
		first--
		size += len(lines[first]) + 1
	}

	// Each trailer is the parts of its value, joined once at the end.
	type open struct {
		key   string
		parts []string
	}
	var run []open
	for _, line := range lines[first:end] {
		if line[0] == ' ' || line[0] == '\t' {
			if n := len(run); n > 0 {
				run[n-1].parts = append(run[n-1].parts, strings.TrimSpace(line))
			}
			continue
		}
		if cherryPick.MatchString(line) {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || !tokenPattern.MatchString(key) {
			run = nil
			continue
		}
		run = append(run, open{key, []string{strings.TrimSpace(value)}})
	}
	for _, o := range run {
		trailers = append(trailers, Trailer{Key: o.key, Value: strings.Join(o.parts, " ")})
	}
	return trailers, first == start
}

func blank(line string) bool { return strings.TrimSpace(line) == "" }
