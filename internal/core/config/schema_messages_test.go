package config

import (
	"errors"
	"strings"
	"testing"
)

func schemaProblemsFor(t *testing.T, yamlText string) []string {
	t.Helper()
	_, err := Parse([]byte(yamlText))
	if err == nil {
		t.Fatal("want a validation error")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want a *ValidationError, got %T: %v", err, err)
	}
	for _, p := range ve.Problems {
		if strings.Contains(p, "&{") {
			t.Errorf("problem prints a Go value: %q", p)
		}
	}
	return ve.Problems
}

func hasProblem(problems []string, want string) bool {
	for _, p := range problems {
		if p == want {
			return true
		}
	}
	return false
}

func TestSchemaErrorUnknownKey(t *testing.T) {
	got := schemaProblemsFor(t, `version: 1
provider: exec
targets:
  prod: {id: x, tier: prod, branch: main, bogus: 1}
`)
	if want := "/targets/prod: additional properties 'bogus' not allowed"; !hasProblem(got, want) {
		t.Fatalf("want %q in %q", want, got)
	}
}

func TestSchemaErrorMissingRequired(t *testing.T) {
	got := schemaProblemsFor(t, "provider: exec\n")
	if want := "/: missing property 'version'"; !hasProblem(got, want) {
		t.Fatalf("want %q in %q", want, got)
	}
}

func TestSchemaErrorEnum(t *testing.T) {
	got := schemaProblemsFor(t, "version: 1\nprovider: nope\n")
	if want := "/provider: value must be one of 'salesforce', 'exec'"; !hasProblem(got, want) {
		t.Fatalf("want %q in %q", want, got)
	}
}

func TestSchemaErrorWrongType(t *testing.T) {
	got := schemaProblemsFor(t, "version: 1\nprovider: exec\ntargets:\n  prod: {id: 5, tier: prod, branch: main}\n")
	if want := "/targets/prod/id: got number, want string"; !hasProblem(got, want) {
		t.Fatalf("want %q in %q", want, got)
	}
}

func TestSchemaErrorPattern(t *testing.T) {
	got := schemaProblemsFor(t, "version: 1\ntargets:\n  prod: {id: 'bad id!', tier: prod}\n")
	if want := "/targets/prod/id: 'bad id!' does not match pattern '^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$'"; !hasProblem(got, want) {
		t.Fatalf("want %q in %q", want, got)
	}
}

func TestSchemaErrorDependentRequired(t *testing.T) {
	got := schemaProblemsFor(t, "version: 1\npipelines:\n  p:\n    - {step: exec, permit: x, run: foo}\n")
	if want := "/pipelines/p/0: properties 'op' required, if 'permit' exists"; !hasProblem(got, want) {
		t.Fatalf("want %q in %q", want, got)
	}
}
