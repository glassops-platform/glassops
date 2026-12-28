package salesforce

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/glassops-platform/glassops/internal/providers"
)

// droppedReport is what sf prints when the connection drops during deploy report. The name
// and the message are from a real production run, the rest of the envelope is synthetic.
const droppedReport = `{"status":1,"name":"MetadataTransferError","message":"Metadata API request failed: fetch failed"}`

// reportSeq answers deploy report from a list, one reply a call with the last one repeated,
// and every other command from fakeExec's replies.
type reportSeq struct {
	*fakeExec
	reports []fakeReply
	cmds    []string
	onCall  func()
}

func (r *reportSeq) run(ctx context.Context, c Cmd) (Output, error) {
	key := strings.Join(append([]string{c.Name}, c.Args...), " ")
	if !strings.HasPrefix(key, reportPrefix) {
		return r.fakeExec.run(ctx, c)
	}
	r.cmds = append(r.cmds, key)
	if r.onCall != nil {
		r.onCall()
	}
	rep := r.reports[min(len(r.cmds), len(r.reports))-1]
	return Output{Stdout: rep.Stdout, ExitCode: rep.ExitCode}, rep.Err
}

func reportSetup(t *testing.T, replies map[string]fakeReply, reports ...fakeReply) (*Provider, *reportSeq, *session, *[]time.Duration) {
	t.Helper()
	seq := &reportSeq{fakeExec: newFakeExec(replies), reports: reports}
	p := NewWithOptions(Options{Exec: seq.run, TempDir: t.TempDir()})
	var waits []time.Duration
	old := reportRetry
	reportRetry.Sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	t.Cleanup(func() { reportRetry = old })
	return p, seq, newTestSession(t, providers.Target{Name: "prod", ID: "00D000000000001AAA", Tier: "prod"}), &waits
}

func dropped() fakeReply { return fakeReply{Stdout: []byte(droppedReport), ExitCode: 1} }

// The validate stopped being watched, and the first reads of its result dropped too. The org
// has the answer, so validate keeps asking and never starts a second validate.
func TestValidateReadsTheReportAgainAfterADrop(t *testing.T) {
	timeout := fakeReply{Stdout: fixture(t, "deploy-start-timeout.json"), ExitCode: 1}
	pass := fakeReply{Stdout: fixture(t, "deploy-validate-pass.json")}
	for name, reports := range map[string][]fakeReply{
		"first read":  {dropped(), dropped(), pass},
		"during wait": {{Stdout: inProgressValidate}, dropped(), pass},
	} {
		t.Run(name, func(t *testing.T) {
			p, seq, s, waits := reportSetup(t, map[string]fakeReply{validatePrefix: timeout}, reports...)
			res, err := p.Validate(context.Background(), s, testChangeSet(), providers.ValidateOptions{Dir: t.TempDir()})
			if err != nil || !res.Passed {
				t.Fatalf("result %+v, err %v", res, err)
			}
			if len(seq.cmds) != 3 || len(*waits) == 0 {
				t.Errorf("reports %v, waits %v", seq.cmds, *waits)
			}
			if n := len(seq.commands()); n != 1 {
				t.Errorf("validate ran %d times: %v", n, seq.commands())
			}
		})
	}
}

// A drop after a real deploy must not hide that the deploy succeeded, and must not deploy twice.
func TestDeployReadsTheReportAgainAfterADrop(t *testing.T) {
	dir, cs := deployProject(t)
	start := fakeReply{Stdout: []byte(`{"status":1,"name":"MetadataTransferError","message":"fetch failed","data":{"id":"0Af000000000003AAA"}}`), ExitCode: 1}
	pass := fakeReply{Stdout: fixture(t, "deploy-report-pass.json")}
	for name, opts := range map[string]providers.DeployOptions{
		"start":  {Dir: dir},
		"quick":  {Dir: dir, ValidatedID: validatedID},
		"resume": {Dir: dir, ResumeID: "0Af000000000003AAA", Wait: 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			p, seq, s, _ := reportSetup(t, map[string]fakeReply{queryPrefix: sandboxOrg(t), startPrefix: start, quickPrefix: start}, dropped(), pass)
			res, err := p.Deploy(context.Background(), s, cs, opts)
			if err != nil || !res.Passed || res.ID != "0Af000000000003AAA" {
				t.Fatalf("result %+v, err %v", res, err)
			}
			if len(seq.cmds) != 2 {
				t.Errorf("reports %v", seq.cmds)
			}
			deploys := 0
			for _, c := range seq.commands() {
				if strings.HasPrefix(c, startPrefix) || strings.HasPrefix(c, quickPrefix) {
					deploys++
				}
			}
			if want := map[string]int{"start": 1, "quick": 1, "resume": 0}[name]; deploys != want {
				t.Errorf("deployed %d times, want %d: %v", deploys, want, seq.commands())
			}
		})
	}
}

func TestDeployReportGivesUp(t *testing.T) {
	p, seq, s, waits := reportSetup(t, nil, dropped())
	_, err := p.deployReport(context.Background(), s, t.TempDir(), "0Af000000000003AAA", "")
	if err == nil || !strings.Contains(err.Error(), "fetch failed") {
		t.Fatalf("err %v", err)
	}
	if want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}; !reflect.DeepEqual(*waits, want) || len(seq.cmds) != 5 {
		t.Errorf("waits %v, %d reads", *waits, len(seq.cmds))
	}
}

// An answer from the org is final, even one whose words look like a dropped connection, and so
// is a failure that waiting cannot heal.
func TestDeployReportDoesNotRepeatAnAnswer(t *testing.T) {
	body := `{"id":"0Af000000000003AAA","status":"Failed","done":true,"checkOnly":false}`
	for name, out := range map[string]string{
		"body in result": `{"status":1,"name":"X","message":"callout: fetch failed","result":` + body + `}`,
		"body in data":   `{"status":1,"name":"X","message":"callout: fetch failed","data":` + body + `}`,
		"not transient":  `{"status":1,"name":"INVALID_SESSION_ID","message":"Session expired or invalid"}`,
	} {
		t.Run(name, func(t *testing.T) {
			p, seq, s, _ := reportSetup(t, nil, fakeReply{Stdout: []byte(out), ExitCode: 1})
			if _, err := p.deployReport(context.Background(), s, t.TempDir(), "0Af000000000003AAA", ""); err == nil {
				t.Error("want sf's error")
			}
			if len(seq.cmds) != 1 {
				t.Errorf("read %d times", len(seq.cmds))
			}
		})
	}
}

// The tries share one wait. Each later one asks sf for the whole minutes that are left, and
// with less than a minute left there is no later one and no sleep before giving up.
func TestDeployReportSharesOneWait(t *testing.T) {
	for _, tc := range []struct {
		name, wait string
		each       time.Duration
		// sleep is what one wait between tries takes off the clock.
		sleep time.Duration
		want  []string
		waits int
	}{
		{"whole minutes", "60", 25 * time.Minute, 0, []string{"60", "35", "10"}, 2},
		{"seconds left", "10", 9*time.Minute + 50*time.Second, 0, []string{"10"}, 0},
		{"rounds down", "10", 4*time.Minute + 30*time.Second, 0, []string{"10", "5", "1"}, 2},
		{"spent while sleeping", "10", 8*time.Minute + 50*time.Second, 16 * time.Second, []string{"10"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			old := reportNow
			reportNow = func() time.Time { return now }
			t.Cleanup(func() { reportNow = old })
			p, seq, s, waits := reportSetup(t, nil, dropped())
			seq.onCall = func() { now = now.Add(tc.each) }
			record := reportRetry.Sleep
			reportRetry.Sleep = func(ctx context.Context, d time.Duration) error {
				now = now.Add(tc.sleep)
				return record(ctx, d)
			}
			_, err := p.deployReport(context.Background(), s, t.TempDir(), "0Af000000000003AAA", tc.wait)
			var sfErr *SFError
			if !errors.As(err, &sfErr) || !strings.Contains(err.Error(), "fetch failed") {
				t.Fatalf("err %v", err)
			}
			var got []string
			for _, c := range seq.cmds {
				got = append(got, argValue(strings.Fields(c), "--wait"))
			}
			if !reflect.DeepEqual(got, tc.want) || len(*waits) != tc.waits {
				t.Errorf("waits asked of sf %v, want %v, slept %d times, want %d", got, tc.want, len(*waits), tc.waits)
			}
		})
	}
}

// A wait that ends while the validate still runs is an error, never a failed validate.
func TestValidateStillRunningAfterTheWaitIsAnError(t *testing.T) {
	p, _, s, _ := reportSetup(t, map[string]fakeReply{validatePrefix: {Stdout: fixture(t, "deploy-start-timeout.json"), ExitCode: 1}}, fakeReply{Stdout: inProgressValidate})
	_, err := p.Validate(context.Background(), s, testChangeSet(), providers.ValidateOptions{Dir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "has not finished, status InProgress") {
		t.Fatalf("err %v", err)
	}
}

// verify reads the report for the deploy's members. A drop there must not fail a good deploy.
func TestVerifyReadsTheReportAgainAfterADrop(t *testing.T) {
	p, seq, s, _ := reportSetup(t, nil, dropped(), fakeReply{Stdout: fixture(t, "deploy-report-pass.json")})
	body, err := p.readDeployReport(context.Background(), s, t.TempDir(), "0Af000000000003AAA")
	if err != nil || body.ID != "0Af000000000003AAA" || len(seq.cmds) != 2 {
		t.Fatalf("body %+v, err %v, reports %v", body.ID, err, seq.cmds)
	}
}
