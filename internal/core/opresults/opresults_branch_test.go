package opresults

import (
	"bytes"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/glassops-platform/glassops/schemas"
)

func branchStatement() Statement {
	s := statement()
	s.Schema, s.PullRequest = SchemaDefaultBranch, nil
	s.DefaultBranch = &DefaultBranch{Name: "main", Commit: "c0ffee", Event: "schedule"}
	return s
}

func resultsSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemas.OpResults))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("op-results.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("op-results.json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A statement fits exactly one of the two formats, and Parse and the published schema agree.
func TestStatementFormats(t *testing.T) {
	sch := resultsSchema(t)
	for _, tc := range []struct {
		name string
		edit func(*Statement)
		ok   bool
	}{
		{"v2 for the default branch", func(*Statement) {}, true},
		{"v1 for a pull request", func(s *Statement) { *s = statement() }, true},
		{"v2 with a pull request too", func(s *Statement) { s.PullRequest = statement().PullRequest }, false},
		{"v2 with no run", func(s *Statement) { s.Run = nil }, false},
		{"v2 for an event that cannot ask", func(s *Statement) { s.DefaultBranch.Event = "workflow_run" }, false},
		{"v2 with no branch", func(s *Statement) { s.DefaultBranch = nil }, false},
		{"v1 for the default branch", func(s *Statement) { s.Schema = Schema }, false},
		{"v1 with both", func(s *Statement) { s.Schema, s.PullRequest = Schema, statement().PullRequest }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := branchStatement()
			tc.edit(&s)
			canon, err := Canonical(s)
			if err != nil {
				t.Fatal(err)
			}
			_, perr := Parse(canon)
			inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(canon))
			if err != nil {
				t.Fatal(err)
			}
			serr := sch.Validate(inst)
			if (perr == nil) != tc.ok || (serr == nil) != tc.ok {
				t.Fatalf("want ok=%v, parse: %v, schema: %v", tc.ok, perr, serr)
			}
		})
	}
}
