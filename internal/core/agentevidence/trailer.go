package agentevidence

import (
	"regexp"
	"strings"
)

// Caps on what one commit message can make the parser do.
const (
	maxTrailerLines = 50
	maxTrailerLine  = 1000
)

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

// Trailers returns the trailers of a commit message. Only the last paragraph counts, only when
// it is not the subject, and only when every line of it is "Token: value", the start of a
// continuation, or the line git cherry-pick -x adds. That is stricter than git on purpose, so a
// sentence that mentions a trailer is never one.
func Trailers(message string) []Trailer {
	message = strings.ReplaceAll(message, "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(message, " \t\r\n"), "\n")
	start := len(lines)
	for start > 0 && strings.TrimSpace(lines[start-1]) != "" {
		start--
	}
	if start == 0 || strings.TrimSpace(strings.Join(lines[:start], "")) == "" {
		// One paragraph is the subject.
		return nil
	}
	var out []Trailer
	for i, line := range lines[start:] {
		if line[0] == ' ' || line[0] == '\t' {
			if i == 0 {
				return nil
			}
			if n := len(out); n > 0 {
				out[n-1].Value = cut(out[n-1].Value+" "+strings.TrimSpace(cut(line, maxTrailerLine)), maxTrailerLine)
			}
			continue
		}
		if cherryPick.MatchString(line) {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || !tokenPattern.MatchString(key) {
			return nil
		}
		if len(out) < maxTrailerLines {
			out = append(out, Trailer{Key: key, Value: strings.TrimSpace(cut(value, maxTrailerLine))})
		}
	}
	return out
}

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
