package policy

import (
	"path"
	"strings"
)

// MatchProtected reports whether file matches a protected path entry. Both are slash separated
// paths relative to the same root, with no leading slash, and matching is case sensitive.
//
// A plain entry, with no glob character, names a file or a directory. A directory matches
// itself and everything under it, on a path boundary, so scripts/bench does not match
// scripts/benchmarks/run.sh.
//
// A glob entry holds * or ?. * matches any run of characters inside one path segment and ?
// matches one character inside a segment. ** as a whole segment matches zero or more
// segments. A glob matches file paths only, so scripts/* covers scripts/run.sh and not
// scripts/sub/run.sh. Write scripts/** for the whole tree.
//
// config.Check refuses every other form, such as [ ] { } and ** inside a segment, so an entry
// that reaches here has one reading. An entry this function cannot read matches nothing.
func MatchProtected(entry, file string) bool {
	if entry == "" || file == "" {
		return false
	}
	if !IsGlob(entry) {
		return file == entry || strings.HasPrefix(file, entry+"/")
	}
	return matchSegments(strings.Split(entry, "/"), strings.Split(file, "/"))
}

// IsGlob reports whether a protected path entry holds a glob character.
func IsGlob(entry string) bool { return strings.ContainsAny(entry, "*?") }

func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			rest := pat[1:]
			if len(rest) == 0 {
				// A trailing ** needs at least one segment below, so a glob matches files only.
				return len(segs) > 0
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegments(rest, segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], segs[0])
		if err != nil || !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}
