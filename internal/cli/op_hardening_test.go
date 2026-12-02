package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/core/exitcode"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/pipeline"
	"github.com/glassops-platform/glassops/internal/core/run"
)

func TestBatchArgProblem(t *testing.T) {
	if err := batchArgProblem([]string{`C:\tools\sf.cmd`, "community", "publish", "--name", "Portfolio", "scripts/apex/x.apex", "a=b,c;d"}); err != nil {
		t.Fatalf("safe arguments refused: %v", err)
	}
	for _, c := range []string{`"`, "%", "&", "|", "<", ">", "^", "!", "(", ")", "\r", "\n", "\t"} {
		err := batchArgProblem([]string{"sf.cmd", "ok", "a" + c + "b"})
		if err == nil || !strings.Contains(err.Error(), "run[2]") || !strings.Contains(err.Error(), "holds '") {
			t.Fatalf("%q: err %v", c, err)
		}
	}
	// The program itself is fixed by the config and is not checked.
	if err := batchArgProblem([]string{`C:\Program Files (x86)\sf\bin\sf.cmd`, "x"}); err != nil {
		t.Fatalf("the program was checked: %v", err)
	}
}

// checkBatchArgv acts only on Windows and only for a .cmd or .bat program, whatever its case.
func TestCheckBatchArgvOnlyForBatchFilesOnWindows(t *testing.T) {
	savedOS, savedLook := argvGOOS, argvLookPath
	t.Cleanup(func() { argvGOOS, argvLookPath = savedOS, savedLook })
	bad := []string{"sf", "--name", `a"&echo INJECTED&"`}
	var looked []string
	resolve := func(to string) func(string) (string, error) {
		return func(name string) (string, error) { looked = append(looked, name); return to, nil }
	}
	for _, tc := range []struct {
		goos, path string
		refused    bool
	}{
		{"windows", `C:\sf\bin\sf.cmd`, true},
		{"windows", `C:\sf\bin\SF.CMD`, true},
		{"windows", `C:\sf\bin\sf.bat`, true},
		{"windows", `C:\sf\bin\sf.exe`, false},
		{"linux", "/usr/local/bin/sf", false},
		{"linux", "/usr/local/bin/sf.cmd", false},
	} {
		argvGOOS, argvLookPath = tc.goos, resolve(tc.path)
		err := checkBatchArgv(`C:\project`, bad)
		if (err != nil) != tc.refused {
			t.Fatalf("%s %s: err %v", tc.goos, tc.path, err)
		}
		if tc.refused && !strings.Contains(err.Error(), `'"'`) {
			t.Fatalf("the refusal does not name the character: %v", err)
		}
	}
	// A relative program path is looked up from the project dir, as the run resolves it.
	looked = nil
	argvGOOS, argvLookPath = "windows", resolve(`C:\project\bin\run.bat`)
	_ = checkBatchArgv(`C:\project`, []string{`bin\run.bat`, "x"})
	if len(looked) != 1 || looked[0] != filepath.Join(`C:\project`, `bin\run.bat`) {
		t.Fatalf("looked up %q", looked)
	}
	// A program that cannot be found is left to the run, which reports it.
	argvLookPath = func(string) (string, error) { return "", errors.New("not found") }
	if err := checkBatchArgv(`C:\project`, bad); err != nil {
		t.Fatalf("err %v", err)
	}
}

// A command holding a session never sees the PERMIT key or the OIDC token request variables.
func TestOpStepDropsTheProtectedVariables(t *testing.T) {
	h, _, _ := paramsHarness(t)
	if code := h.ops("publish-site", "--param", "site=Portfolio"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	t.Setenv(permit.KeyEnv, syntheticKey)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "https://token.example.invalid/request")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "synthetic-request-token")
	ar := fakeSessionArgv(t, 0)
	if code := h.op("publish-site"); code != exitcode.OK {
		t.Fatalf("exit %d, output:\n%s", code, h.out)
	}
	for _, kv := range ar.env {
		for _, k := range []string{permit.KeyEnv, "ACTIONS_ID_TOKEN_REQUEST_URL", "ACTIONS_ID_TOKEN_REQUEST_TOKEN"} {
			if strings.HasPrefix(kv, k+"=") {
				t.Fatalf("the command saw %s", k)
			}
		}
	}
	// Every exec step with a target filters its environment the same way, whatever the case.
	if got := withoutProtectedEnv([]string{"A=1", "GLASSOPS_PERMIT_KEY=k", "actions_id_token_request_url=u", "ACTIONS_ID_TOKEN_REQUEST_TOKEN=t"}); len(got) != 1 || got[0] != "A=1" {
		t.Fatalf("kept %v", got)
	}
}

// The step's target and login must be the operation's own, or it refuses before any login.
func TestVerifyOpsPermitRefusesAStepThatIsNotTheOperation(t *testing.T) {
	h, _, logins := paramsHarness(t)
	if code := h.ops("publish-site", "--param", "site=Portfolio"); code != exitcode.OK {
		t.Fatalf("gate exit %d, output:\n%s", code, h.out)
	}
	*logins = 0
	g := &globals{dir: h.dir, ciName: "github"}
	proj, err := h.app.loadProject(g)
	if err != nil {
		t.Fatal(err)
	}
	c, err := h.app.detectCI(g)
	if err != nil {
		t.Fatal(err)
	}
	tg, err := h.app.target(proj.cfg, "prod")
	if err != nil {
		t.Fatal(err)
	}
	res := run.New("exec.1", h.app.Now)
	s := pipeline.Step{Name: "exec", Op: "publish-site", Target: "prod", Login: "site-build"}
	if _, err := h.app.verifyOpsPermit(g, c, proj, tg, s, res); err == nil || !strings.Contains(err.Error(), `login "site-build"`) {
		t.Fatalf("err %v", err)
	}
	if *logins != 0 || checkStatus(*res, "operation") != run.StatusError {
		t.Fatalf("logins %d, checks %+v", *logins, res.Checks)
	}
}

// gate reaches the file path check itself when the pattern would let .. through.
func TestGateFileParamPathCheckWithALoosePattern(t *testing.T) {
	h, _, _ := paramsHarness(t)
	cfg, _ := os.ReadFile(filepath.Join(h.dir, "glassops.yaml"))
	h.write(t, "glassops.yaml", strings.Replace(string(cfg), "pipelines:\n", `  loose:
    target: prod
    run: [sf, apex, run, --file, "{script}"]
    params:
      script: { file: true, pattern: '.*' }
    schedule_ok: true
pipelines:
`, 1))
	for value, want := range map[string]string{
		"scripts/../../etc/passwd": "not a clean path",
		"../outside.apex":          "outside the project",
		"/etc/passwd":              "absolute",
	} {
		if code := h.ops("loose", "--param", "script="+value); code != exitcode.Error {
			t.Fatalf("%s: exit %d, want 2", value, code)
		}
		noPermitFile(t, h)
		if d := checkDetail(h.result(t, "gate"), "params"); !strings.Contains(d, want) {
			t.Fatalf("%s: detail %q, want %q", value, d, want)
		}
	}
}

// gitRepo makes a real git repository with scripts/x.apex and sub/y.apex committed with LF
// endings, and returns its dir and a function that runs git in it.
func gitRepo(t *testing.T) (string, func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=glassops-test", "GIT_COMMITTER_NAME=glassops-test",
			"GIT_AUTHOR_EMAIL=glassops-test", "GIT_COMMITTER_EMAIL=glassops-test")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "core.autocrlf", "false")
	git("config", "core.hooksPath", filepath.Join(dir, ".no-hooks"))
	git("config", "commit.gpgsign", "false")
	for rel, body := range map[string]string{"scripts/x.apex": "System.debug('x');\nSystem.debug('y');\n", "sub/y.apex": "System.debug('y');\n"} {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "init")
	return dir, git
}

// The blob check against a real repository: a matching file passes, a modified one is refused,
// a project in a subdirectory works, and a checkout whose line endings were converted is
// refused rather than read through git's filters.
func TestFileBlobAgainstARealRepository(t *testing.T) {
	dir, git := gitRepo(t)
	app := NewApp("test")
	g := &globals{dir: dir}

	want := git("rev-parse", "HEAD:scripts/x.apex")
	got, err := app.fileBlob(g, "HEAD", "scripts/x.apex")
	if err != nil || got != want {
		t.Fatalf("blob %q, err %v, want %q", got, err, want)
	}
	head := git("rev-parse", "HEAD")
	if got, err := app.fileBlob(g, head, "scripts/x.apex"); err != nil || got != want {
		t.Fatalf("at the commit: blob %q, err %v", got, err)
	}

	sub := &globals{dir: filepath.Join(dir, "sub")}
	if got, err := app.fileBlob(sub, "HEAD", "y.apex"); err != nil || got != git("rev-parse", "HEAD:sub/y.apex") {
		t.Fatalf("from a subdirectory: blob %q, err %v", got, err)
	}

	if _, err := app.fileBlob(g, "HEAD", "scripts/missing.apex"); err == nil || !strings.Contains(err.Error(), "not tracked") {
		t.Fatalf("an untracked file: %v", err)
	}

	path := filepath.Join(dir, "scripts", "x.apex")
	if err := os.WriteFile(path, []byte("System.debug('changed');\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.fileBlob(g, "HEAD", "scripts/x.apex"); err == nil || !strings.Contains(err.Error(), "differs from") {
		t.Fatalf("a modified file: %v", err)
	}

	// Check the file out again with autocrlf on, so the working copy has CRLF endings. git's
	// own filters would hash it as the committed blob, and the raw bytes do not match.
	git("config", "core.autocrlf", "true")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	git("checkout", "--", "scripts/x.apex")
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "\r\n") {
		t.Skip("this git did not convert the line endings on checkout")
	}
	if filtered := git("hash-object", "--", "scripts/x.apex"); filtered != want {
		t.Logf("git's filters hash the CRLF copy as %s", filtered)
	}
	if _, err := app.fileBlob(g, "HEAD", "scripts/x.apex"); err == nil || !strings.Contains(err.Error(), "differs from") {
		t.Fatalf("a CRLF checkout was accepted: %v", err)
	}
}
