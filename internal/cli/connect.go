package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/guard"
	"github.com/glassops-platform/glassops/internal/providers"
)

// ErrLogin marks a failure to log in, as opposed to a guard mismatch. validate uses it to
// decide whether a fallback target applies.
var ErrLogin = errors.New("login failed")

// connect logs in to t, reads what the target reports and runs the guard. On any error the
// session is already closed. A guard mismatch comes back as *guard.MismatchError, and the
// caller must stop before doing anything else with the target.
func (app *App) connect(ctx context.Context, p providers.Provider, t providers.Target) (providers.Session, providers.TargetInfo, error) {
	s, err := p.Authenticate(ctx, t)
	if err != nil {
		return nil, providers.TargetInfo{}, fmt.Errorf("%w: target %s: %w", ErrLogin, t.Name, err)
	}
	info, err := p.Describe(ctx, s)
	if err != nil {
		_ = s.Close()
		return nil, providers.TargetInfo{}, fmt.Errorf("describe target %s: %w", t.Name, err)
	}
	if err := guard.Check(t, info, p.CanonicalID); err != nil {
		_ = s.Close()
		return nil, info, err
	}
	return s, info, nil
}

// isReadOnlyLogin reports whether t logs in as a read-only login of cfg.
func isReadOnlyLogin(cfg *config.Config, t providers.Target) bool {
	if t.Login == "" {
		return false
	}
	ct, ok := cfg.Targets[t.Name]
	if !ok {
		return false
	}
	_, ok = ct.LoginReadOnly(t.Login)
	return ok
}

// connectRead is connect for a read-only login. A least-privilege read login often cannot read
// the target's own record, so it is never asked to. Its Id comes from its own login, and its
// kind and the other facts come from insp, what its inspector reported after it passed the
// full guard on the same target. Then the guard runs as connect runs it, so the Id must be the
// target's configured Id, which the inspector's Id already matched, and the kind must suit the
// tier. On any error the session is already closed.
func (app *App) connectRead(ctx context.Context, p providers.Provider, t providers.Target, insp providers.TargetInfo) (providers.Session, providers.TargetInfo, error) {
	idr, ok := p.(providers.LoginIdentifier)
	if !ok {
		return nil, providers.TargetInfo{}, fmt.Errorf("describe target %s: provider %s cannot read which target a login is on without the rights a read login lacks, so read login %s cannot be guarded", t.Name, p.Name(), t.Login)
	}
	if insp.ID == "" {
		return nil, providers.TargetInfo{}, fmt.Errorf("describe target %s: the inspector did not pass the guard, so the kind of target read login %s is on is unknown", t.Name, t.Login)
	}
	s, err := p.Authenticate(ctx, t)
	if err != nil {
		return nil, providers.TargetInfo{}, fmt.Errorf("%w: target %s: %w", ErrLogin, t.Name, err)
	}
	id, err := idr.LoginIdentity(ctx, s)
	if err != nil {
		_ = s.Close()
		return nil, providers.TargetInfo{}, fmt.Errorf("describe target %s: %w", t.Name, err)
	}
	info := providers.TargetInfo{ID: id.ID, Kind: insp.Kind, Facts: map[string]any{}}
	for k, v := range insp.Facts {
		info.Facts[k] = v
	}
	for k, v := range id.Facts {
		info.Facts[k] = v
	}
	if p.CanonicalID(id.ID) != p.CanonicalID(insp.ID) {
		_ = s.Close()
		return nil, info, &guard.MismatchError{Target: t.Name, Want: insp.ID, Got: id.ID, Reason: "the read login is not on the org its inspector is on"}
	}
	if err := guard.Check(t, info, p.CanonicalID); err != nil {
		_ = s.Close()
		return nil, info, err
	}
	return s, info, nil
}

// connectInspector logs in as the inspector of read-only login t and runs the full guard. It
// returns the session, what the target reported and the inspector's name. On any error the
// session is already closed, and the error names the inspector.
func (app *App) connectInspector(ctx context.Context, cfg *config.Config, p providers.Provider, t providers.Target) (providers.Session, providers.TargetInfo, string, error) {
	it, name, err := app.readInspector(cfg, t.Name, t.Login)
	if err != nil {
		return nil, providers.TargetInfo{}, "", err
	}
	s, info, err := app.connect(ctx, p, it)
	if err != nil {
		return nil, info, name, fmt.Errorf("inspector login %s: %w", name, err)
	}
	return s, info, name, nil
}

// connectLogin is connect for any login of cfg. A read-only login is guarded through its
// inspector, as connectRead says, and the inspector's session is closed before it returns.
func (app *App) connectLogin(ctx context.Context, cfg *config.Config, p providers.Provider, t providers.Target) (providers.Session, providers.TargetInfo, error) {
	if !isReadOnlyLogin(cfg, t) {
		return app.connect(ctx, p, t)
	}
	is, info, _, err := app.connectInspector(ctx, cfg, p, t)
	if err != nil {
		return nil, info, err
	}
	_ = is.Close()
	return app.connectRead(ctx, p, t, info)
}

// targetWithLogin resolves target name as app.target does, then swaps in the auth of the
// named login. An empty login is the target's default auth and returns exactly what
// app.target returns. A login on a target that is only under environments is refused,
// because those logins come from env create. Everything else on the provider target stays
// the same, so the guard still checks the target's own org Id, tier and kind.
func (app *App) targetWithLogin(cfg *config.Config, name, login string) (providers.Target, error) {
	t, err := app.target(cfg, name)
	if err != nil {
		return t, err
	}
	if login == "" {
		return t, nil
	}
	ct, ok := cfg.Targets[name]
	if !ok {
		return providers.Target{}, fmt.Errorf("target %s: login %q: logins are defined under targets, and %s is not one", name, login, name)
	}
	auth, err := ct.LoginAuth(login)
	if err != nil {
		return providers.Target{}, fmt.Errorf("target %s: %w", name, err)
	}
	t.Auth = auth
	t.Login = login
	return t, nil
}
