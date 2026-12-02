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
