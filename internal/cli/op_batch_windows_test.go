//go:build windows

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/run"
)

// On Windows a .cmd program runs through cmd.exe. A value with cmd.exe syntax in it is refused
// before any login, so it never runs a command of its own. A plain value still runs.
func TestBatchProgramRefusesCmdSyntaxInAValue(t *testing.T) {
	h, _, logins := paramsHarness(t)
	bin := t.TempDir()
	fake := filepath.Join(bin, "fake-sf.cmd")
	if err := os.WriteFile(fake, []byte("@echo off\r\necho %*> \"%~dp0args.txt\"\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.write(t, "glassops.yaml", `version: 1
targets:
  prod:
    id: 00D000000000001AAA
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_AUTH_URL }
operations:
  publish:
    target: prod
    run: ['`+fake+`', community, publish, --name, "{v}"]
    params:
      v: { pattern: '.+' }
    schedule_ok: true
`)
	args := filepath.Join(bin, "args.txt")
	for _, value := range []string{`a"&echo INJECTED&"`, "a%PATH%b", "a&echo INJECTED", "a|more", "x^y", "(x)"} {
		if code := h.ops("publish", "--param", "v="+value); code != exitcode.OK {
			t.Fatalf("gate exit %d, output:\n%s", code, h.out)
		}
		*logins = 0
		if code := h.op("publish"); code != exitcode.Error {
			t.Fatalf("%s: exit %d, want 2. output:\n%s", value, code, h.out)
		}
		if *logins != 0 {
			t.Fatalf("%s: logged in before the refusal", value)
		}
		r := h.result(t, "op.publish")
		if d := checkDetail(r, "argv"); checkStatus(r, "argv") != run.StatusError || !strings.Contains(d, "run[4]") || !strings.Contains(d, "cmd.exe") {
			t.Fatalf("%s: argv check %q", value, d)
		}
		if _, err := os.Stat(args); err == nil {
			t.Fatalf("%s: the batch file ran", value)
		}
	}

	if code := h.ops("publish", "--param", "v=Portfolio"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	if code := h.op("publish"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	data, err := os.ReadFile(args)
	if err != nil || strings.TrimSpace(string(data)) != "community publish --name Portfolio" {
		t.Fatalf("the batch file got %q, err %v", data, err)
	}
}
