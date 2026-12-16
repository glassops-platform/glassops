package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const paramsBase = opsBase + `  publish-site:
    target: prod
    run: [sf, community, publish, --name, "{site}", --json]
    params:
      site: { enum: [Portfolio, Docs] }
    writes: true
  run-apex:
    target: prod
    login: integration
    run: [sf, apex, run, "--file={script}", --json]
    params:
      script: { file: true, pattern: '^scripts/apex/[a-z0-9-]+\.apex$' }
  braces:
    target: prod
    run: [node, "-e", "console.log('{{}}')", "{{literal}}", "{who}"]
    params:
      who: { pattern: '[a-z]+', default: world }
`

func TestParamsLoad(t *testing.T) {
	c, err := Parse([]byte(paramsBase))
	if err != nil {
		t.Fatal(err)
	}
	ps := c.Operations["publish-site"]
	if !ps.IsList() || ps.Run != "" || !slices.Equal(ps.Argv, []string{"sf", "community", "publish", "--name", "{site}", "--json"}) {
		t.Fatalf("publish-site = %+v", ps)
	}
	if got := ps.Params["site"].Enum; !slices.Equal(got, []string{"Portfolio", "Docs"}) {
		t.Fatalf("enum = %v", got)
	}
	ra := c.Operations["run-apex"]
	if !ra.Params["script"].File || ra.Params["script"].Pattern == "" || !slices.Equal(ra.FileParams(), []string{"script"}) {
		t.Fatalf("run-apex = %+v", ra)
	}
	if hb := c.Operations["heartbeat"]; hb.IsList() || hb.Run != "node scripts/heartbeat.js" {
		t.Fatalf("a string run changed: %+v", hb)
	}
	if d := c.Operations["braces"].Params["who"].Default; d == nil || *d != "world" {
		t.Fatalf("default = %v", d)
	}
}

func TestCommandResolvesEachValueToOneArgument(t *testing.T) {
	c, err := Parse([]byte(paramsBase))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Operations["publish-site"].Command(map[string]string{"site": "Portfolio"})
	if err != nil || !slices.Equal(got, []string{"sf", "community", "publish", "--name", "Portfolio", "--json"}) {
		t.Fatalf("argv %q, err %v", got, err)
	}
	got, err = c.Operations["run-apex"].Command(map[string]string{"script": "scripts/apex/fix-owner.apex"})
	if err != nil || got[3] != "--file=scripts/apex/fix-owner.apex" || len(got) != 5 {
		t.Fatalf("a placeholder inside an element: %q, err %v", got, err)
	}
	// {{ and }} are literal braces. A value is never read for placeholders again.
	got, err = c.Operations["braces"].Command(map[string]string{"who": "abc"})
	if err != nil || got[2] != "console.log('{}')" || got[3] != "{literal}" || got[4] != "abc" {
		t.Fatalf("braces: %q, err %v", got, err)
	}
}

func TestCommandRefusals(t *testing.T) {
	c, err := Parse([]byte(paramsBase))
	if err != nil {
		t.Fatal(err)
	}
	ps := c.Operations["publish-site"]
	for _, tc := range []struct {
		name   string
		op     Operation
		values map[string]string
		want   string
	}{
		{"missing value", ps, map[string]string{}, "site has no value"},
		{"undeclared value", ps, map[string]string{"site": "Portfolio", "other": "x"}, "other is not declared"},
		{"value outside enum", ps, map[string]string{"site": "Evil"}, "not one of"},
		{"string run", c.Operations["heartbeat"], map[string]string{}, "is a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.op.Command(tc.values); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestParamValueRules(t *testing.T) {
	enum := Param{Enum: []string{"Portfolio", "--all"}}
	pattern := Param{Pattern: `[a-z]+`}
	file := Param{File: true, Pattern: `scripts/apex/[a-z0-9-]+\.apex`}
	anyFile := Param{File: true}
	for _, tc := range []struct {
		name  string
		p     Param
		value string
		want  string // "" means allowed
	}{
		{"enum value", enum, "Portfolio", ""},
		{"enum is exact", enum, "portfolio", "not one of"},
		{"a leading - listed in enum", enum, "--all", ""},
		{"a leading - with a pattern", Param{Pattern: `.*`}, "--target-org=other", "starts with -"},
		{"pattern match", pattern, "abc", ""},
		{"pattern is anchored at the end", pattern, "abc;rm", "does not match"},
		{"pattern is anchored at the start", pattern, "1abc", "does not match"},
		{"pattern alternation stays anchored", Param{Pattern: `a|b`}, "ab", "does not match"},
		{"a pattern that closes the group never matches", Param{Pattern: `scripts/apex/[a-z0-9-]+\.apex)|(.+`}, "etc/passwd", "is not valid RE2"},
		{"a pattern that closes the group, short form", Param{Pattern: `a)|(b`}, "zzz", "is not valid RE2"},
		{"256 bytes", Param{Pattern: `.*`}, strings.Repeat("a", 256), ""},
		{"257 bytes", Param{Pattern: `.*`}, strings.Repeat("a", 257), "the limit is 256"},
		{"NUL", Param{Pattern: `(?s).*`}, "a\x00b", "NUL"},
		{"not UTF-8", Param{Pattern: `(?s).*`}, "a\xffb", "UTF-8"},
		{"shell text stays a value", Param{Pattern: `.*`}, `a; rm -rf / $(id) | x && 'y' "z"`, ""},
		{"file path", file, "scripts/apex/fix.apex", ""},
		{"file outside the pattern", file, "scripts/other.apex", "does not match"},
		{"file with ..", anyFile, "scripts/../../etc/passwd", "not a clean path"},
		{"file starting with ..", anyFile, "../secret", "outside the project"},
		{"absolute file", anyFile, "/etc/passwd", "absolute"},
		{"drive letter", anyFile, "C:/x.apex", "colon"},
		{"backslash", anyFile, `scripts\x.apex`, "backslash"},
		{"file starting with -", anyFile, "-x.apex", "starts with -"},
		{"file with ./", anyFile, "./x.apex", "not a clean path"},
		{"empty file", anyFile, "", "empty"},
		{"dot", anyFile, ".", "outside the project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.p.CheckValue(tc.value)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestParamsRefusals(t *testing.T) {
	op := func(body string) string {
		return opsBase + "  op1:\n    target: prod\n" + body
	}
	for _, tc := range []struct {
		name, yaml, want string
	}{
		{"placeholder not declared", op("    run: [sf, x, \"{site}\"]\n"), "{site} is not declared under operations.op1.params"},
		{"param not used", op("    run: [sf, x, \"{site}\"]\n    params:\n      site: { enum: [a] }\n      other: { enum: [b] }\n"), "operations.op1.params.other: run never uses {other}"},
		{"param with no limit", op("    run: [sf, \"{site}\"]\n    params:\n      site: {}\n"), "/operations/op1/params/site"},
		{"file: false is no limit", op("    run: [sf, \"{site}\"]\n    params:\n      site: { file: false }\n"), "/operations/op1/params/site"},
		{"empty enum", op("    run: [sf, \"{site}\"]\n    params:\n      site: { enum: [] }\n"), "/operations/op1/params/site/enum"},
		{"bad pattern", op("    run: [sf, \"{site}\"]\n    params:\n      site: { pattern: '[a-z' }\n"), "is not a valid RE2 expression"},
		{"pattern closing the group to escape the anchors", op("    run: [sf, \"{site}\"]\n    params:\n      site: { pattern: 'a)|(b' }\n"), "is not a valid RE2 expression"},
		{"file pattern escaping the anchors", op("    run: [sf, \"{script}\"]\n    params:\n      script: { file: true, pattern: 'scripts/apex/[a-z0-9-]+\\.apex)|(.+' }\n"), "is not a valid RE2 expression"},
		{"pattern quoting the closing anchor", op("    run: [sf, \"{site}\"]\n    params:\n      site: { pattern: '\\Qabc' }\n"), "is not a valid RE2 expression"},
		{"placeholder as the program", op("    run: [\"{prog}\", x]\n    params:\n      prog: { enum: [sf] }\n"), "operations.op1.run[0]: the program cannot hold a placeholder"},
		{"placeholder inside the program", op("    run: [\"./bin/{prog}\", x]\n    params:\n      prog: { enum: [sf] }\n"), "operations.op1.run[0]: the program cannot hold a placeholder"},
		{"params with a string run", op("    run: sf x {site}\n    params:\n      site: { enum: [a] }\n"), "/operations/op1/run"},
		{"default outside enum", op("    run: [sf, \"{site}\"]\n    params:\n      site: { enum: [a], default: b }\n"), "operations.op1.params.site.default: it must pass the param's own limits"},
		{"default outside pattern", op("    run: [sf, \"{site}\"]\n    params:\n      site: { pattern: '[a-z]+', default: 'A1' }\n"), "operations.op1.params.site.default"},
		{"default starting with -", op("    run: [sf, \"{site}\"]\n    params:\n      site: { pattern: '.*', default: '--x' }\n"), "starts with -"},
		{"a lone }", op("    run: [sf, \"a}b\"]\n"), "operations.op1.run[1]: a } has no opening {"},
		{"an open {", op("    run: [sf, \"{site\"]\n"), "a { has no closing }"},
		{"a bad placeholder name", op("    run: [sf, \"{Site}\"]\n"), "{Site} is not a placeholder"},
		{"empty program", op("    run: [\"\", x]\n"), "operations.op1.run: a list run needs the program"},
		{"empty list", op("    run: []\n"), "/operations/op1/run"},
		{"a param name breaks the name rule", op("    run: [sf, \"{site}\"]\n    params:\n      Site: { enum: [a] }\n"), "Site"},
		{"enum is not strings", op("    run: [sf, \"{site}\"]\n    params:\n      site: { enum: [1] }\n"), "/operations/op1/params/site/enum/0"},
		{"unknown param key", op("    run: [sf, \"{site}\"]\n    params:\n      site: { enum: [a], regex: x }\n"), "/operations/op1/params/site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestToolsPlugins(t *testing.T) {
	c, err := Parse([]byte(`version: 1
tools:
  sf:
    plugins:
      "@salesforce/plugin-flow": 2.0.1
      sfdx-git-delta: { version: 6.1.0, unsigned: true }
      "@salesforce/plugin-beta": 1.0.0-beta.3
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Tools.PluginNames(); !slices.Equal(got, []string{"@salesforce/plugin-beta", "@salesforce/plugin-flow", "sfdx-git-delta"}) {
		t.Fatalf("names = %v", got)
	}
	if p := c.Tools.SF.Plugins["@salesforce/plugin-flow"]; p.Version != "2.0.1" || p.Unsigned {
		t.Fatalf("flow = %+v", p)
	}
	if p := c.Tools.SF.Plugins["sfdx-git-delta"]; p.Version != "6.1.0" || !p.Unsigned {
		t.Fatalf("sgd = %+v", p)
	}
	for _, tc := range []struct{ name, yaml string }{
		{"a range", `"@salesforce/plugin-flow": ^2.0.1`},
		{"a partial version", `"@salesforce/plugin-flow": "2.0"`},
		{"a number", `"@salesforce/plugin-flow": 2`},
		{"x range", `"@salesforce/plugin-flow": 2.x.1`},
		{"latest", `"@salesforce/plugin-flow": latest`},
		{"upper case name", `"@Salesforce/plugin-flow": 2.0.1`},
		{"a name starting with -", `"-plugin": 2.0.1`},
		{"unsigned is not a bool", `sgd: { version: 1.0.0, unsigned: "yes" }`},
		{"an unknown key", `sgd: { version: 1.0.0, signed: false }`},
		{"no version", `sgd: { unsigned: true }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte("version: 1\ntools:\n  sf:\n    plugins:\n      " + tc.yaml + "\n")); err == nil {
				t.Fatal("loaded, want refused")
			}
		})
	}
}

// A config built in code is checked by the same rules the schema holds.
func TestCheckToolsInCode(t *testing.T) {
	c := &Config{Version: 1, Tools: Tools{SF: SFTools{Plugins: map[string]Plugin{"Bad Name": {Version: "~1.0.0"}}}}}
	got := strings.Join(Check(c), "\n")
	if !strings.Contains(got, "is not an npm package name") || !strings.Contains(got, "is not one exact version") {
		t.Fatalf("problems:\n%s", got)
	}
}

// A config with no tools hashes as it did before tools existed, so a PERMIT made with no
// config file still verifies.
func TestDefaultConfigHashIgnoresEmptyTools(t *testing.T) {
	l := &Loaded{Config: Default("salesforce")}
	if l.SHA256() == "" {
		t.Fatal("no hash")
	}
	data := mustJSON(t, l.Config)
	if strings.Contains(data, `"tools"`) {
		t.Fatalf("an empty tools block is encoded: %s", data)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// An operation built in code with a placeholder in the program never resolves.
func TestCommandRefusesAPlaceholderInTheProgram(t *testing.T) {
	op := Operation{Target: "prod", Argv: []string{"{prog}", "x"}, Params: map[string]Param{"prog": {Enum: []string{"sf"}}}}
	if _, err := op.Command(map[string]string{"prog": "sf"}); err == nil || !strings.Contains(err.Error(), "run[0]") {
		t.Fatalf("err %v", err)
	}
}

func TestOutputPlaceholder(t *testing.T) {
	read := Operation{Target: "prod", Read: true, Argv: []string{"node", "read.mjs", "{reads}", "{output}/results.json"},
		Params: map[string]Param{"reads": {Pattern: "[a-z.]+"}}}
	if p := checkParams("operations.r", read); len(p) != 0 {
		t.Fatalf("a read op with {output}: %v", p)
	}
	if !read.UsesOutput() {
		t.Fatal("UsesOutput is false")
	}
	// Until op runs, {output} stays as written, which is what the PERMIT's digest binds.
	got, err := read.Command(map[string]string{"reads": "a.json"})
	if err != nil || !slices.Equal(got, []string{"node", "read.mjs", "a.json", "{output}/results.json"}) {
		t.Fatalf("argv %q, err %v", got, err)
	}
	got, err = read.CommandWithPaths(map[string]string{"reads": "a.json"}, map[string]string{OutputPlaceholder: "/r/op.r.out"})
	if err != nil || !slices.Equal(got, []string{"node", "read.mjs", "a.json", "/r/op.r.out/results.json"}) {
		t.Fatalf("argv %q, err %v", got, err)
	}
	// A value never fills {output}.
	if _, err := read.Command(map[string]string{"reads": "a.json", "output": "/tmp"}); err == nil {
		t.Fatal("a value for output was taken")
	}

	plain := read
	plain.Read = false
	if p := strings.Join(checkParams("operations.w", plain), "; "); !strings.Contains(p, "{output} is not declared") {
		t.Fatalf("an operation that is not a read used {output}: %s", p)
	}
	if plain.UsesOutput() {
		t.Fatal("UsesOutput is true for an operation that is not a read")
	}

	declared := read
	declared.Params = map[string]Param{"reads": {Pattern: "[a-z.]+"}, "output": {Pattern: ".+"}}
	if p := strings.Join(checkParams("operations.r", declared), "; "); !strings.Contains(p, "operations.r.params.output: {output} is the output folder") {
		t.Fatalf("a read op declared a param called output: %s", p)
	}

	none := Operation{Target: "prod", Read: true, Argv: []string{"node", "read.mjs"}}
	if none.UsesOutput() {
		t.Fatal("UsesOutput is true with no {output}")
	}
}
