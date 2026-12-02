package permit

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
)

// publishSite is a list run operation with one enum param and one file param.
func publishSite() config.Operation {
	return config.Operation{
		Target: "prod",
		Argv:   []string{"sf", "community", "publish", "--name", "{site}", "--file={script}", "--json"},
		Params: map[string]config.Param{
			"site":   {Enum: []string{"Portfolio", "Docs"}},
			"script": {File: true, Pattern: `scripts/[a-z]+\.apex`},
		},
	}
}

func publishParams(site string) map[string]ParamValue {
	return map[string]ParamValue{
		"site":   {Value: site},
		"script": {Value: "scripts/run.apex", Blob: "8ab686eafeb1f44702738c8b0f24f2567c36da6d"},
	}
}

// paramsPermit is opsPermit for publish-site, binding its command with the given site.
func paramsPermit(t *testing.T, site string, edit func(*Permit)) Permit {
	t.Helper()
	cmd, err := ResolveOperation(publishSite(), publishParams(site))
	if err != nil {
		t.Fatal(err)
	}
	return opsPermit(t, func(p *Permit) {
		p.Operations = []string{"publish-site"}
		p.ExecCommandsSHA256 = []string{cmd.Digest}
		p.OperationParams = map[string]map[string]ParamValue{"publish-site": publishParams(site)}
		if edit != nil {
			edit(p)
		}
	})
}

func paramsWant() ExpectOps {
	w := opsWant()
	op := publishSite()
	w.Operation, w.ExecCommandSHA256, w.OperationConfig = "publish-site", "", &op
	return w
}

// An argv digest has its own domain, so it never equals a v1.3 run text digest or a deploy
// command digest of the same text, and the argument bounds count.
func TestArgvDigestDomain(t *testing.T) {
	argv := []string{"sf", "community", "publish"}
	d := ArgvDigest(argv)
	if len(d) != 64 || d != ArgvDigest(argv) {
		t.Fatalf("digest %q is not stable", d)
	}
	for _, other := range []string{
		DeployCommandDigest(argv),
		ExecCommandDigest("sf community publish"),
		ExecCommandDigest(`["sf","community","publish"]`),
		DeployCommandDigest([]string{argvDomain + `["sf","community","publish"]`}),
		ArgvDigest([]string{"sf community", "publish"}),
		ArgvDigest([]string{"sf", "community", "publish", ""}),
	} {
		if other == d {
			t.Fatalf("digest collides: %s", d)
		}
	}
	if ArgvDigest(nil) != "" {
		t.Fatal("an empty argv must give no digest")
	}
}

func TestResolveOperation(t *testing.T) {
	cmd, err := ResolveOperation(publishSite(), publishParams("Portfolio"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sf", "community", "publish", "--name", "Portfolio", "--file=scripts/run.apex", "--json"}
	if strings.Join(cmd.Argv, "\x00") != strings.Join(want, "\x00") || cmd.Shell != "" || cmd.Digest != ArgvDigest(want) {
		t.Fatalf("cmd = %+v", cmd)
	}
	str := config.Operation{Target: "prod", Run: "node heartbeat.js"}
	cmd, err = ResolveOperation(str, nil)
	if err != nil || cmd.Shell != "node heartbeat.js" || cmd.Argv != nil || cmd.Digest != ExecCommandDigest("node heartbeat.js") {
		t.Fatalf("string run: %+v, %v", cmd, err)
	}
	if _, err := ResolveOperation(str, map[string]ParamValue{"x": {Value: "y"}}); err == nil {
		t.Fatal("a string run took a value")
	}
}

func TestParamValueJSON(t *testing.T) {
	in := map[string]ParamValue{"site": {Value: "Portfolio <&>"}, "script": {Value: "scripts/run.apex", Blob: "abc"}}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"script":{"blob":"abc","value":"scripts/run.apex"}`) && !strings.Contains(string(data), `"script":{"value":"scripts/run.apex","blob":"abc"}`) {
		t.Fatalf("encoded %s", data)
	}
	var out map[string]ParamValue
	if err := json.Unmarshal(data, &out); err != nil || out["site"] != in["site"] || out["script"] != in["script"] {
		t.Fatalf("round trip %v, %v", out, err)
	}
	for _, bad := range []string{`{"value":"x"}`, `{"value":"x","blob":"b","extra":1}`, `3`, `{"blob":"b","value":1}`} {
		var v ParamValue
		if err := json.Unmarshal([]byte(bad), &v); err == nil {
			t.Fatalf("%s was read as %+v", bad, v)
		}
	}
}

func TestVerifyOperationsWithParams(t *testing.T) {
	if err := VerifyOperations(paramsPermit(t, "Portfolio", nil), opsSigner(), paramsWant()); err != nil {
		t.Fatal(err)
	}
	// A PERMIT written and read back keeps its values, under the strict reader.
	path := filepath.Join(t.TempDir(), "permit.json")
	if err := Write(path, paramsPermit(t, "Portfolio", nil)); err != nil {
		t.Fatal(err)
	}
	p, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyOperations(p, opsSigner(), paramsWant()); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if p.OperationParams["publish-site"]["script"].Blob == "" {
		t.Fatalf("the blob was lost: %+v", p.OperationParams)
	}
}

func TestVerifyOperationsParamRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    func(t *testing.T) Permit
		is   error
		want string
	}{
		{"a value changed after signing", func(t *testing.T) Permit {
			p := paramsPermit(t, "Portfolio", nil)
			p.OperationParams["publish-site"]["site"] = ParamValue{Value: "Docs"}
			return p
		}, ErrSignature, ""},
		{"a blob changed after signing", func(t *testing.T) Permit {
			p := paramsPermit(t, "Portfolio", nil)
			p.OperationParams["publish-site"]["script"] = ParamValue{Value: "scripts/run.apex", Blob: "0000000000000000000000000000000000000000"}
			return p
		}, ErrSignature, ""},
		{"a value that is not the bound command", func(t *testing.T) Permit {
			// Signed, but the digest is of another value, as if gate bound Docs and the
			// values say Portfolio.
			docs, _ := ResolveOperation(publishSite(), publishParams("Docs"))
			return paramsPermit(t, "Portfolio", func(p *Permit) { p.ExecCommandsSHA256 = []string{docs.Digest} })
		}, ErrMismatch, "does not bind this operation's command"},
		{"a value outside the limits", func(t *testing.T) Permit {
			return paramsPermit(t, "Portfolio", func(p *Permit) {
				p.OperationParams["publish-site"]["site"] = ParamValue{Value: "Evil"}
			})
		}, ErrMismatch, "do not fit it"},
		{"a value missing", func(t *testing.T) Permit {
			return paramsPermit(t, "Portfolio", func(p *Permit) { delete(p.OperationParams["publish-site"], "site") })
		}, ErrMismatch, "site has no value"},
		{"values for an operation not listed", func(t *testing.T) Permit {
			return paramsPermit(t, "Portfolio", func(p *Permit) {
				p.OperationParams["other"] = map[string]ParamValue{"x": {Value: "y"}}
			})
		}, ErrMismatch, "which it does not list"},
		{"the run text digest of the template", func(t *testing.T) Permit {
			return paramsPermit(t, "Portfolio", func(p *Permit) {
				p.ExecCommandsSHA256 = ExecCommandDigests([]string{"sf community publish --name {site} --file={script} --json"})
			})
		}, ErrMismatch, "does not bind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifyOperations(tc.p(t), opsSigner(), paramsWant())
			if !errors.Is(err, tc.is) || !strings.Contains(fmtErr(err), tc.want) {
				t.Fatalf("err %v, want %v containing %q", err, tc.is, tc.want)
			}
		})
	}
}

// A deploy PERMIT never carries operation params.
func TestVerifyDeployRefusesOperationParams(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	p := Permit{Schema: Schema, ID: "x", Allow: true, IssuedAt: opsNow, ExpiresAt: opsNow.Add(time.Hour),
		Target: Target{Name: "prod", ID: "00D000000000001AAA"}, Commit: "c", PlanSHA256: "p", ConfigSHA256: "cfg", ChangeSetSHA256: "cs",
		OperationParams: map[string]map[string]ParamValue{"x": {"y": {Value: "z"}}}}
	if err := Sign(&p, NewHMAC(key)); err != nil {
		t.Fatal(err)
	}
	err := Verify(p, NewHMAC(key), Expect{TargetName: "prod", TargetID: "00D000000000001AAA", Commit: "c", PlanSHA256: "p",
		ConfigSHA256: "cfg", ChangeSetSHA256: "cs", Now: opsNow.Add(time.Minute)})
	if !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "operation params") {
		t.Fatalf("err %v", err)
	}
}

// The values are covered by the canonical bytes, so any edit to the file is a signature error
// for a PERMIT read from disk.
func TestOperationParamsAreSigned(t *testing.T) {
	path := filepath.Join(t.TempDir(), "permit.json")
	if err := Write(path, paramsPermit(t, "Portfolio", nil)); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	edited := strings.Replace(string(data), `"Portfolio"`, `"Docs"`, 1)
	if edited == string(data) {
		t.Fatal("the value is not in the file")
	}
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyOperations(p, opsSigner(), paramsWant()); !errors.Is(err, ErrSignature) {
		t.Fatalf("err %v, want a signature error", err)
	}
}

func fmtErr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
