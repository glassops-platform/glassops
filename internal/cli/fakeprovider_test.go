package cli

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/providers"
)

// fakeProvider is a provider whose behaviour each test sets. Unset funcs fail. It records
// sessions so tests can check every one was closed.
type fakeProvider struct {
	name       string
	detect     bool
	auth       func(providers.Target) error
	describe   func(providers.Target) (providers.TargetInfo, error)
	plan       func(providers.PlanRequest) (providers.ChangeSet, error)
	validateFn func(providers.Target, providers.ChangeSet, providers.ValidateOptions) (providers.ValidateResult, error)
	deploy     func(providers.Session, providers.ChangeSet, providers.DeployOptions) (providers.DeployResult, error)
	createEnv  func(hub providers.Session, req providers.EnvRequest) (providers.Env, error)
	deleteEnv  func(hub providers.Session, env providers.Env) error
	sweepEnvs  func(hub providers.Session, prefix string, maxAge time.Duration) ([]providers.Env, error)
	seed       func(providers.Session, providers.SeedRequest) (providers.SeedResult, error)
	runTests   func(providers.Session, providers.TestRequest) (providers.TestResult, error)
	verifyFn   func(providers.Session, providers.VerifyRequest) (providers.VerifyResult, error)
	// readOnly answers ReadOnlyFacts and apiReserve answers CheckAPIReserve. Unset ones fail.
	readOnly   func(inspector, subject providers.Session) (providers.ReadOnlyFacts, error)
	apiReserve func(inspector providers.Session, req providers.ReserveRequest) (providers.ReserveResult, error)
	// loginIdentity answers LoginIdentity. Unset, it fails.
	loginIdentity func(providers.Target) (providers.LoginIdentity, error)
	// configure is called by loadProject. Nil accepts every config.
	configure func(*config.Config) error
	// The agent funcs answer the AgentReleaser methods. Unset agentChanges reports no change,
	// and the others fail.
	agentChanges func(cs providers.ChangeSet, bots []string) (providers.AgentChangeReport, error)
	agentStates  func(bots []string) (map[string]providers.AgentState, error)
	planAgents   func(cs *providers.ChangeSet, rels []providers.AgentRelease) error
	releaseAgent func(rel providers.AgentRelease) (providers.AgentReleaseResult, error)

	mu          sync.Mutex
	sessions    []*fakeSession
	deployCalls int
}

type fakeSession struct {
	target providers.Target
	closed int
}

func (s *fakeSession) Target() providers.Target { return s.target }
func (s *fakeSession) Close() error             { s.closed++; return nil }

func (f *fakeProvider) Name() string {
	if f.name == "" {
		return "salesforce"
	}
	return f.name
}
func (f *fakeProvider) Detect(string) (bool, error) { return f.detect, nil }
func (f *fakeProvider) Tools() []providers.Tool     { return nil }
func (f *fakeProvider) CanonicalID(id string) string {
	if len(id) > 15 {
		return id[:15]
	}
	return id
}

func (f *fakeProvider) Authenticate(_ context.Context, t providers.Target) (providers.Session, error) {
	if f.auth == nil {
		return nil, errors.New("fake: no auth set")
	}
	if err := f.auth(t); err != nil {
		return nil, err
	}
	s := &fakeSession{target: t}
	f.mu.Lock()
	f.sessions = append(f.sessions, s)
	f.mu.Unlock()
	return s, nil
}

func (f *fakeProvider) Describe(_ context.Context, s providers.Session) (providers.TargetInfo, error) {
	if f.describe == nil {
		return providers.TargetInfo{}, errors.New("fake: no describe set")
	}
	return f.describe(s.Target())
}

func (f *fakeProvider) Plan(_ context.Context, req providers.PlanRequest) (providers.ChangeSet, error) {
	if f.plan == nil {
		return providers.ChangeSet{}, errors.New("fake: no plan set")
	}
	return f.plan(req)
}

func (f *fakeProvider) Validate(_ context.Context, s providers.Session, cs providers.ChangeSet, o providers.ValidateOptions) (providers.ValidateResult, error) {
	if f.validateFn == nil {
		return providers.ValidateResult{}, errors.New("fake: no validate set")
	}
	return f.validateFn(s.Target(), cs, o)
}

func (f *fakeProvider) Deploy(_ context.Context, s providers.Session, cs providers.ChangeSet, o providers.DeployOptions) (providers.DeployResult, error) {
	f.mu.Lock()
	f.deployCalls++
	f.mu.Unlock()
	if f.deploy == nil {
		return providers.DeployResult{}, errors.New("fake: no deploy set")
	}
	return f.deploy(s, cs, o)
}

// The fake implements every optional capability. Each unset func fails.
var (
	_ providers.Environments     = (*fakeProvider)(nil)
	_ providers.Seeder           = (*fakeProvider)(nil)
	_ providers.Tester           = (*fakeProvider)(nil)
	_ providers.Verifier         = (*fakeProvider)(nil)
	_ providers.Configurable     = (*fakeProvider)(nil)
	_ providers.ReadOnlyReporter = (*fakeProvider)(nil)
	_ providers.APIReserver      = (*fakeProvider)(nil)
	_ providers.LoginIdentifier  = (*fakeProvider)(nil)
	_ providers.AgentReleaser    = (*fakeProvider)(nil)
)

func (f *fakeProvider) AgentChanges(_ string, cs providers.ChangeSet, bots []string) (providers.AgentChangeReport, error) {
	if f.agentChanges == nil {
		return providers.AgentChangeReport{}, nil
	}
	return f.agentChanges(cs, bots)
}

func (f *fakeProvider) AgentStates(_ context.Context, _ providers.Session, bots []string) (map[string]providers.AgentState, error) {
	if f.agentStates == nil {
		return nil, errors.New("fake: no agentStates set")
	}
	return f.agentStates(bots)
}

func (f *fakeProvider) PlanAgents(_ string, cs *providers.ChangeSet, rels []providers.AgentRelease) error {
	if f.planAgents == nil {
		return errors.New("fake: no planAgents set")
	}
	return f.planAgents(cs, rels)
}

func (f *fakeProvider) ReleaseAgent(_ context.Context, _ providers.Session, _ string, rel providers.AgentRelease) (providers.AgentReleaseResult, error) {
	if f.releaseAgent == nil {
		return providers.AgentReleaseResult{}, errors.New("fake: no releaseAgent set")
	}
	return f.releaseAgent(rel)
}

func (f *fakeProvider) LoginIdentity(_ context.Context, s providers.Session) (providers.LoginIdentity, error) {
	if f.loginIdentity == nil {
		return providers.LoginIdentity{}, errors.New("fake: no loginIdentity set")
	}
	return f.loginIdentity(s.Target())
}

func (f *fakeProvider) ReadOnlyFacts(_ context.Context, inspector, subject providers.Session) (providers.ReadOnlyFacts, error) {
	if f.readOnly == nil {
		return providers.ReadOnlyFacts{}, errors.New("fake: no readOnly set")
	}
	return f.readOnly(inspector, subject)
}

func (f *fakeProvider) CheckAPIReserve(_ context.Context, inspector providers.Session, req providers.ReserveRequest) (providers.ReserveResult, error) {
	if f.apiReserve == nil {
		return providers.ReserveResult{}, errors.New("fake: no apiReserve set")
	}
	return f.apiReserve(inspector, req)
}

func (f *fakeProvider) CreateEnv(_ context.Context, hub providers.Session, req providers.EnvRequest) (providers.Env, error) {
	if f.createEnv == nil {
		return providers.Env{}, errors.New("fake: no createEnv set")
	}
	return f.createEnv(hub, req)
}

func (f *fakeProvider) DeleteEnv(_ context.Context, hub providers.Session, env providers.Env) error {
	if f.deleteEnv == nil {
		return errors.New("fake: no deleteEnv set")
	}
	return f.deleteEnv(hub, env)
}

func (f *fakeProvider) SweepEnvs(_ context.Context, hub providers.Session, prefix string, maxAge time.Duration) ([]providers.Env, error) {
	if f.sweepEnvs == nil {
		return nil, errors.New("fake: no sweepEnvs set")
	}
	return f.sweepEnvs(hub, prefix, maxAge)
}

func (f *fakeProvider) Seed(_ context.Context, s providers.Session, req providers.SeedRequest) (providers.SeedResult, error) {
	if f.seed == nil {
		return providers.SeedResult{}, errors.New("fake: no seed set")
	}
	return f.seed(s, req)
}

func (f *fakeProvider) RunTests(_ context.Context, s providers.Session, req providers.TestRequest) (providers.TestResult, error) {
	if f.runTests == nil {
		return providers.TestResult{}, errors.New("fake: no runTests set")
	}
	return f.runTests(s, req)
}

// allClosed reports whether every session the fake opened was closed at least once.
func (f *fakeProvider) allClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sessions {
		if s.closed == 0 {
			return false
		}
	}
	return true
}

// reportsAs returns a describe func that reports the target's own configured Id and kind k,
// so the guard passes when k suits the tier.
func reportsAs(k providers.Kind) func(providers.Target) (providers.TargetInfo, error) {
	return func(t providers.Target) (providers.TargetInfo, error) {
		return providers.TargetInfo{ID: t.ID, Kind: k, Facts: map[string]any{}}, nil
	}
}

func (f *fakeProvider) Verify(_ context.Context, s providers.Session, req providers.VerifyRequest) (providers.VerifyResult, error) {
	if f.verifyFn == nil {
		return providers.VerifyResult{}, errors.New("fake: no verify set")
	}
	return f.verifyFn(s, req)
}

func (f *fakeProvider) Configure(cfg *config.Config) error {
	if f.configure == nil {
		return nil
	}
	return f.configure(cfg)
}
