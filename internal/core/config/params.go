package config

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Param is one value an operation takes, declared under operations.<name>.params. The value is
// given to gate --ops, checked against the limits here, and recorded in the PERMIT. It reaches
// the command as exactly one argument of a list run.
type Param struct {
	// Enum lists the only values allowed.
	Enum []string `yaml:"enum,omitempty" json:"enum,omitempty"`
	// Pattern is a Go RE2 expression the whole value must match. It is anchored, so it is
	// compiled as ^(?:pattern)$.
	Pattern string `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	// File makes the value a clean relative path to a file tracked in git at the PERMIT's
	// commit. The PERMIT records the file's blob, so its contents are bound too.
	File bool `yaml:"file,omitempty" json:"file,omitempty"`
	// Data makes the value a clean relative path to a file that need not be tracked in git,
	// such as an artifact an earlier job wrote. gate reads it once, checks it against MaxBytes
	// and Format, and the PERMIT records its SHA-256. op refuses to run when the file's digest
	// differs, and the digest is part of the digest of the command the PERMIT binds.
	Data bool `yaml:"data,omitempty" json:"data,omitempty"`
	// MaxBytes is the most a data file may hold. It is required with Data.
	MaxBytes int `yaml:"max_bytes,omitempty" json:"max_bytes,omitempty"`
	// Format, with Data, says what the file must be. The only value is json: it must parse as
	// JSON. Empty means no check of the content.
	Format string `yaml:"format,omitempty" json:"format,omitempty"`
	// Default is the value gate --ops uses when no --param gives one. It must pass the limits
	// above. Nil means there is none, and the value must be given.
	Default *string `yaml:"default,omitempty" json:"default,omitempty"`
}

// MaxParamValueBytes is the longest value a param takes.
const MaxParamValueBytes = 256

// MaxDataBytes is the largest max_bytes a data param may set.
const MaxDataBytes = 16 << 20

// DataFormatJSON is the only format a data param may require.
const DataFormatJSON = "json"

// paramNamePattern is the rule for param and placeholder names, the same as for every other
// name in the config.
var paramNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// OutputPlaceholder is the placeholder a read operation's list run uses for its output folder,
// {output}. It is not a param: glassops op makes the folder and puts its path there, and the
// PERMIT binds the command with {output} as written. A read operation cannot declare a param
// with this name.
const OutputPlaceholder = "output"

// regexp compiles Pattern anchored at both ends. The pattern is compiled on its own first, so
// one that closes the group early, such as a)|(b, is refused instead of escaping the anchors.
func (p Param) regexp() (*regexp.Regexp, error) {
	if _, err := regexp.Compile(p.Pattern); err != nil {
		return nil, err
	}
	return regexp.Compile(`^(?:` + p.Pattern + `)$`)
}

// HasLimit reports whether the param sets at least one limit.
func (p Param) HasLimit() bool { return len(p.Enum) > 0 || p.Pattern != "" || p.File || p.Data }

// CheckValue checks v against the rules for every value and the param's own limits. It does not
// look at git: a file value is checked as a path only. The error says which rule failed.
func (p Param) CheckValue(v string) error {
	if err := checkValueBytes(v); err != nil {
		return err
	}
	if strings.HasPrefix(v, "-") && !slices.Contains(p.Enum, v) {
		return fmt.Errorf("%q starts with -, which a command would read as an option. Only a value that enum lists may start with -", v)
	}
	if len(p.Enum) > 0 && !slices.Contains(p.Enum, v) {
		return fmt.Errorf("%q is not one of the values enum allows: %s", v, strings.Join(p.Enum, ", "))
	}
	if p.Pattern != "" {
		re, err := p.regexp()
		if err != nil {
			return fmt.Errorf("pattern %q is not valid RE2: %v", p.Pattern, err)
		}
		if !re.MatchString(v) {
			return fmt.Errorf("%q does not match the pattern %s", v, p.Pattern)
		}
	}
	if p.File || p.Data {
		if err := CheckFilePath(v); err != nil {
			return err
		}
	}
	return nil
}

// DataParams returns the names of the params with data: true, sorted.
func (o Operation) DataParams() []string {
	var out []string
	for _, name := range sortedKeys(o.Params) {
		if o.Params[name].Data {
			out = append(out, name)
		}
	}
	return out
}

// checkValueBytes applies the rules every value and every enum entry follows: at most
// MaxParamValueBytes, valid UTF-8 and no NUL byte.
func checkValueBytes(v string) error {
	switch {
	case len(v) > MaxParamValueBytes:
		return fmt.Errorf("the value is %d bytes, and the limit is %d", len(v), MaxParamValueBytes)
	case strings.IndexByte(v, 0) >= 0:
		return errors.New("the value holds a NUL byte")
	case !utf8.ValidString(v):
		return errors.New("the value is not valid UTF-8")
	}
	return nil
}

// CheckFilePath checks that v is a clean relative path, such as scripts/apex/run.apex: not
// empty, not absolute, no .. segment, no backslash, no colon, and not starting with -.
func CheckFilePath(v string) error {
	switch {
	case v == "":
		return errors.New("a file value names a file, and this one is empty")
	case strings.HasPrefix(v, "-"):
		return fmt.Errorf("file %q starts with -", v)
	case strings.Contains(v, `\`):
		return fmt.Errorf("file %q uses a backslash. Separate directories with /", v)
	case strings.Contains(v, ":"):
		return fmt.Errorf("file %q holds a colon, which names a drive or a git pathspec", v)
	case path.IsAbs(v):
		return fmt.Errorf("file %q is absolute. Give a path relative to the project dir", v)
	case v == "." || v == ".." || strings.HasPrefix(v, "../"):
		return fmt.Errorf("file %q is outside the project dir or not a file", v)
	case path.Clean(v) != v:
		return fmt.Errorf("file %q is not a clean path. Write it as %s", v, path.Clean(v))
	}
	return nil
}

// argPart is one piece of a list run element: literal text, or a placeholder naming a param.
type argPart struct {
	lit   string
	param string
}

// parseArg splits one list run element into literal text and placeholders. {name} is a
// placeholder, {{ is a literal { and }} is a literal }. Any other brace is an error.
func parseArg(s string) ([]argPart, error) {
	var parts []argPart
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			parts = append(parts, argPart{lit: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '{':
			if i+1 < len(s) && s[i+1] == '{' {
				lit.WriteByte('{')
				i++
				continue
			}
			end := strings.IndexByte(s[i+1:], '}')
			if end < 0 {
				return nil, errors.New("a { has no closing }. Write {{ for a literal {")
			}
			name := s[i+1 : i+1+end]
			if !paramNamePattern.MatchString(name) {
				return nil, fmt.Errorf("{%s} is not a placeholder: a param name is lower case letters, digits, _ and -, starting with a letter. Write {{ and }} for literal braces", name)
			}
			flush()
			parts = append(parts, argPart{param: name})
			i += end + 1
		case '}':
			if i+1 < len(s) && s[i+1] == '}' {
				lit.WriteByte('}')
				i++
				continue
			}
			return nil, errors.New("a } has no opening {. Write }} for a literal }")
		default:
			lit.WriteByte(c)
		}
	}
	flush()
	return parts, nil
}

// IsList reports whether run is written as a list, which runs as an argument list with no
// shell. A string run runs with sh -c.
func (o Operation) IsList() bool { return o.Argv != nil }

// Placeholders returns the param names the list run uses, sorted and without repeats. A string
// run has none.
func (o Operation) Placeholders() ([]string, error) {
	var names []string
	for i, a := range o.Argv {
		parts, err := parseArg(a)
		if err != nil {
			return nil, fmt.Errorf("run[%d]: %w", i, err)
		}
		for _, p := range parts {
			if p.param != "" && !slices.Contains(names, p.param) {
				names = append(names, p.param)
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

// Command returns the argument list the list run resolves to with values. Each placeholder is
// replaced by its value, and an element stays one argument whatever the value holds. Every
// declared param must have a value that passes its limits, and values must name no other
// param. A string run is an error, because it takes no values.
func (o Operation) Command(values map[string]string) ([]string, error) {
	return o.CommandWithPaths(values, nil)
}

// CommandWithPaths is Command, with the value of each param named in paths replaced by the
// path there after every value has been checked. The cli uses it to hand a command a private
// copy of a data file in place of the original.
func (o Operation) CommandWithPaths(values, paths map[string]string) ([]string, error) {
	if !o.IsList() {
		return nil, errors.New("the operation's run is a string, which takes no params")
	}
	for _, name := range sortedKeys(values) {
		if _, ok := o.Params[name]; !ok {
			return nil, fmt.Errorf("param %s is not declared for this operation", name)
		}
	}
	for _, name := range sortedKeys(o.Params) {
		v, ok := values[name]
		if !ok {
			return nil, fmt.Errorf("param %s has no value", name)
		}
		if err := o.Params[name].CheckValue(v); err != nil {
			return nil, fmt.Errorf("param %s: %w", name, err)
		}
	}
	argv := make([]string, 0, len(o.Argv))
	for i, a := range o.Argv {
		parts, err := parseArg(a)
		if err != nil {
			return nil, fmt.Errorf("run[%d]: %w", i, err)
		}
		if i == 0 && slices.ContainsFunc(parts, func(p argPart) bool { return p.param != "" }) {
			return nil, errors.New("run[0]: the program cannot hold a placeholder")
		}
		var b strings.Builder
		for _, p := range parts {
			if p.param == "" {
				b.WriteString(p.lit)
				continue
			}
			if o.UsesOutput() && p.param == OutputPlaceholder {
				// The folder is known only when glassops op runs. Until then the placeholder
				// stays as written, which is what the PERMIT's digest binds.
				if alt, swap := paths[OutputPlaceholder]; swap {
					b.WriteString(alt)
				} else {
					b.WriteString("{" + OutputPlaceholder + "}")
				}
				continue
			}
			v, ok := values[p.param]
			if !ok {
				return nil, fmt.Errorf("run[%d]: {%s} is not declared under params", i, p.param)
			}
			if alt, swap := paths[p.param]; swap {
				v = alt
			}
			b.WriteString(v)
		}
		argv = append(argv, b.String())
	}
	return argv, nil
}

// UsesOutput reports whether the operation is a read operation whose list run holds {output}.
func (o Operation) UsesOutput() bool {
	if !o.Read || !o.IsList() {
		return false
	}
	names, err := o.Placeholders()
	return err == nil && slices.Contains(names, OutputPlaceholder)
}

// FileParams returns the names of the params with file: true, sorted.
func (o Operation) FileParams() []string {
	var out []string
	for _, name := range sortedKeys(o.Params) {
		if o.Params[name].File {
			out = append(out, name)
		}
	}
	return out
}

// checkParams applies the rules for the run and params of one operation, where is its path in
// the config, such as operations.publish-site.
func checkParams(where string, op Operation) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if !op.IsList() {
		if len(op.Params) > 0 {
			add("%s.params: params need run written as a list, such as [sf, community, publish, --name, \"{site}\"]. A string run is a shell command and takes no params", where)
		}
		return problems
	}
	if len(op.Argv) == 0 || strings.TrimSpace(op.Argv[0]) == "" {
		add("%s.run: a list run needs the program as its first element", where)
	} else if parts, err := parseArg(op.Argv[0]); err == nil {
		for _, p := range parts {
			if p.param != "" {
				add("%s.run[0]: the program cannot hold a placeholder, so a value never picks what runs. Found {%s}", where, p.param)
				break
			}
		}
	}
	used := map[string]bool{}
	for i, a := range op.Argv {
		parts, err := parseArg(a)
		if err != nil {
			add("%s.run[%d]: %v", where, i, err)
			continue
		}
		for _, p := range parts {
			if p.param == "" {
				continue
			}
			if op.Read && p.param == OutputPlaceholder {
				continue
			}
			if _, ok := op.Params[p.param]; !ok && !used[p.param] {
				add("%s.run[%d]: {%s} is not declared under %s.params", where, i, p.param, where)
			}
			used[p.param] = true
		}
	}
	for _, name := range sortedKeys(op.Params) {
		p := op.Params[name]
		pw := where + ".params." + name
		if !paramNamePattern.MatchString(name) {
			add("%s: a param name is lower case letters, digits, _ and -, starting with a letter", pw)
		}
		if op.Read && name == OutputPlaceholder {
			add("%s: {%s} is the output folder glassops op makes for a read operation, so it cannot be a param", pw, OutputPlaceholder)
			continue
		}
		if !used[name] {
			add("%s: run never uses {%s}", pw, name)
		}
		if !p.HasLimit() {
			add("%s: a param needs at least one limit: enum, pattern, file or data", pw)
		}
		switch {
		case p.Data && p.File:
			add("%s: a param is either file (tracked in git) or data (not tracked), not both", pw)
		case p.Data && p.MaxBytes <= 0:
			add("%s.max_bytes: a data param needs max_bytes, the most its file may hold", pw)
		case p.Data && p.MaxBytes > MaxDataBytes:
			add("%s.max_bytes: %d is more than the limit %d", pw, p.MaxBytes, MaxDataBytes)
		case !p.Data && (p.MaxBytes != 0 || p.Format != ""):
			add("%s: max_bytes and format apply only with data: true", pw)
		}
		if p.Format != "" && p.Format != DataFormatJSON {
			add("%s.format: %q is not json", pw, p.Format)
		}
		for i, e := range p.Enum {
			if err := checkValueBytes(e); err != nil {
				add("%s.enum[%d]: %v", pw, i, err)
			}
		}
		patternOK := true
		if p.Pattern != "" {
			if _, err := p.regexp(); err != nil {
				patternOK = false
				add("%s.pattern: %q is not a valid RE2 expression: %v", pw, p.Pattern, err)
			}
		}
		if p.Default != nil && patternOK {
			if err := p.CheckValue(*p.Default); err != nil {
				add("%s.default: it must pass the param's own limits: %v", pw, err)
			}
		}
	}
	return problems
}
