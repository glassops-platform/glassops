package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/glassops-platform/glassops/internal/core/config"
	"github.com/glassops-platform/glassops/internal/core/permit"
	"github.com/glassops-platform/glassops/internal/core/policy"
	"github.com/glassops-platform/glassops/internal/providers"
)

// The checks a read PERMIT records for its login. They are named in the PERMIT's checks.
const (
	checkReadObjects = "read_only.objects"
	checkReadSystem  = "read_only.system"
	checkReadCode    = "read_only.code"
	checkReserve     = "reserve"
)

// readProof is the outcome of judging what a provider found about the read login against the
// login's read_only block.
type readProof struct {
	// checks are read_only.objects, read_only.system and read_only.code.
	checks []policy.Result
	// proof is what the PERMIT records.
	proof permit.ReadOnly
	// ok is true when every check passed.
	ok bool
}

// judgeReadOnly decides whether f shows the login read only under ro: no object write outside
// allow_write, no system permission that changes data, metadata or users, an API-enabled set,
// and no code outside the lists. It never reads the login's own describe flags, because those
// count objects every user can write whatever the permission sets say.
func judgeReadOnly(login string, ro *config.ReadOnly, f providers.ReadOnlyFacts) readProof {
	p := readProof{ok: true, proof: permit.ReadOnly{Login: login, WritableObjects: []string{}, SystemPermissions: []string{}, Code: []permit.CodeItem{}}}
	add := func(r policy.Result) {
		p.checks = append(p.checks, r)
		if r.Outcome.Denies() {
			p.ok = false
		}
	}

	// Objects.
	var objs, bad []string
	for _, g := range f.ObjectGrants {
		if !slices.Contains(objs, g.Object) {
			objs = append(objs, g.Object)
		}
		if !slices.Contains(ro.AllowWrite, g.Object) {
			bad = append(bad, fmt.Sprintf("%s (granted by %s)", g.Object, g.Via))
		}
	}
	slices.Sort(objs)
	p.proof.WritableObjects = append(p.proof.WritableObjects, objs...)
	if len(bad) > 0 {
		add(policy.Result{Rule: checkReadObjects, Outcome: policy.Fail,
			Detail: fmt.Sprintf("login %s can create, edit, delete or modify all records of %s, and read_only.allow_write does not list them", login, strings.Join(bad, ", "))})
	} else {
		add(policy.Result{Rule: checkReadObjects, Outcome: policy.Pass,
			Detail: fmt.Sprintf("no permission set of login %s grants create, edit, delete or modify all on an object outside read_only.allow_write (%d allowed). Objects every user can write, such as Chatter, files, preferences and share rows, are outside this proof", login, len(objs))})
	}

	// System permissions.
	sys := slices.Clone(f.SystemPermissions)
	slices.Sort(sys)
	p.proof.SystemPermissions = append(p.proof.SystemPermissions, sys...)
	switch {
	case len(sys) > 0:
		add(policy.Result{Rule: checkReadSystem, Outcome: policy.Fail,
			Detail: fmt.Sprintf("login %s holds the system permissions %s, which let it change data, metadata or users", login, strings.Join(sys, ", "))})
	case !f.APIEnabled:
		add(policy.Result{Rule: checkReadSystem, Outcome: policy.Fail,
			Detail: fmt.Sprintf("no permission set of login %s enables the API, so it cannot read", login)})
	default:
		add(policy.Result{Rule: checkReadSystem, Outcome: policy.Pass,
			Detail: fmt.Sprintf("login %s holds no system permission that changes data, metadata or users. ViewAllData: %v", login, f.ViewAllData)})
	}

	// Executable code.
	var unlisted []string
	for _, c := range f.Code {
		p.proof.Code = append(p.proof.Code, permit.CodeItem{Type: c.Type, Name: c.Name, SHA256: c.SHA256})
		var list []string
		label := ""
		switch c.Type {
		case providers.CodeApex:
			list, label = ro.Apex, "Apex class"
		case providers.CodePage:
			list, label = ro.Pages, "page"
		case providers.CodeFlow:
			list, label = ro.Flows, "flow"
		default:
			unlisted = append(unlisted, fmt.Sprintf("%s %s", c.Type, c.Name))
			continue
		}
		if !slices.Contains(list, c.Name) {
			unlisted = append(unlisted, fmt.Sprintf("%s %s", label, c.Name))
		}
	}
	if len(unlisted) > 0 {
		add(policy.Result{Rule: checkReadCode, Outcome: policy.Fail,
			Detail: fmt.Sprintf("login %s can run %s, which read_only does not list. Apex runs in system mode, so a class it can run may write even when the login cannot", login, strings.Join(unlisted, ", "))})
	} else {
		detail := fmt.Sprintf("login %s can run %d listed code items. Each Apex class and page is recorded with the SHA-256 of its body, and each flow with its active version", login, len(f.Code))
		add(policy.Result{Rule: checkReadCode, Outcome: policy.Pass, Detail: detail})
	}
	return p
}

// sameProof returns what differs between the proof the PERMIT recorded and a new one, or nil.
// It compares the writable objects, the system permissions and each code item with its hash, so
// a class body that changed after gate, or a new class, is named.
func sameProof(was, now permit.ReadOnly) []string {
	var diffs []string
	setDiff := func(label string, a, b []string) {
		for _, x := range b {
			if !slices.Contains(a, x) {
				diffs = append(diffs, fmt.Sprintf("%s %s was added", label, x))
			}
		}
		for _, x := range a {
			if !slices.Contains(b, x) {
				diffs = append(diffs, fmt.Sprintf("%s %s was removed", label, x))
			}
		}
	}
	setDiff("writable object", was.WritableObjects, now.WritableObjects)
	setDiff("system permission", was.SystemPermissions, now.SystemPermissions)
	byKey := func(items []permit.CodeItem) map[string]string {
		m := map[string]string{}
		for _, c := range items {
			m[c.Type+" "+c.Name] = c.SHA256
		}
		return m
	}
	w, n := byKey(was.Code), byKey(now.Code)
	for k, sum := range n {
		old, had := w[k]
		switch {
		case !had:
			diffs = append(diffs, k+" was added")
		case old != sum:
			diffs = append(diffs, k+" has a different body than at gate")
		}
	}
	for k := range w {
		if _, has := n[k]; !has {
			diffs = append(diffs, k+" was removed")
		}
	}
	slices.Sort(diffs)
	return diffs
}

// readInspector returns the inspector login of the read login, as a target that logs in with
// it, after the config check has made sure it exists.
func (app *App) readInspector(cfg *config.Config, target, login string) (providers.Target, string, error) {
	ct, ok := cfg.Targets[target]
	if !ok {
		return providers.Target{}, "", fmt.Errorf("target %s is not configured", target)
	}
	ro, ok := ct.LoginReadOnly(login)
	if !ok {
		return providers.Target{}, "", fmt.Errorf("login %q of target %s is not read only", login, target)
	}
	t, err := app.targetWithLogin(cfg, target, ro.Inspector)
	return t, ro.Inspector, err
}

// inspectLogin reads the read-only facts about subject with the inspector's rights, or says why
// it could not.
func inspectLogin(ctx context.Context, p providers.Provider, inspector, subject providers.Session) (providers.ReadOnlyFacts, error) {
	rep, ok := p.(providers.ReadOnlyReporter)
	if !ok {
		return providers.ReadOnlyFacts{}, fmt.Errorf("provider %s cannot say what a login can change, so a read PERMIT cannot be made on it", p.Name())
	}
	return rep.ReadOnlyFacts(ctx, inspector, subject)
}

// readReserve reads the API requests left as the inspector, when the target or the login sets a
// reserve. It returns nil and no error when none is set. reached is true when fewer are left
// than the reserve.
func readReserve(ctx context.Context, p providers.Provider, ct config.Target, login string, inspector providers.Session) (res *providers.ReserveResult, reached bool, err error) {
	rv := ct.ReserveFor(login)
	if rv == nil {
		return nil, false, nil
	}
	ar, ok := p.(providers.APIReserver)
	if !ok {
		return nil, false, fmt.Errorf("provider %s cannot read the API requests left, so remove the reserve or use a provider that can", p.Name())
	}
	r, err := ar.CheckAPIReserve(ctx, inspector, providers.ReserveRequest{APIRequests: rv.APIRequests})
	if err != nil {
		return nil, false, err
	}
	return &r, r.Reached, nil
}
