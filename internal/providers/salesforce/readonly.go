package salesforce

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/glassops-platform/glassops/internal/providers"
)

// The read-only check reads the setup data about the subject's user with the inspector's rights,
// through the data API with SOQL. A user on an integration license cannot query its own
// permission sets or Apex classes, which is why a second login does it.

var _ providers.ReadOnlyReporter = (*Provider)(nil)

// sfIDPattern is a 15 or 18 character record Id. Every Id is checked before it goes into SOQL.
var sfIDPattern = regexp.MustCompile(`^[a-zA-Z0-9]{15,18}$`)

// soqlQuote returns s as a quoted SOQL string literal.
func soqlQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`)
	return "'" + r.Replace(s) + "'"
}

// soqlIDs returns ids as an IN list, or an error when one is not a record Id.
func soqlIDs(ids []string) (string, error) {
	q := make([]string, len(ids))
	for i, id := range ids {
		if !sfIDPattern.MatchString(id) {
			return "", fmt.Errorf("salesforce: %q is not a record Id", id)
		}
		q[i] = "'" + id + "'"
	}
	return "(" + strings.Join(q, ",") + ")", nil
}

// query runs a SOQL query as sess and returns its records.
func (p *Provider) query(ctx context.Context, sess *session, soql string) ([]json.RawMessage, error) {
	env, err := p.sf(ctx, sess, "", "data", "query", "--query", soql, "--target-org", sess.alias)
	if err != nil {
		return nil, fmt.Errorf("salesforce: setup query failed: %s", scrub(err.Error(), nil))
	}
	var res struct {
		Records []json.RawMessage `json:"records"`
	}
	if err := json.Unmarshal(env.Result, &res); err != nil {
		return nil, errors.New("salesforce: could not read a setup query answer")
	}
	return res.Records, nil
}

// queryIn runs build(list) for ids in chunks, so no query is too long, and decodes each record
// into T.
func queryIn[T any](ctx context.Context, p *Provider, sess *session, ids []string, build func(list string) string) ([]T, error) {
	var out []T
	for _, chunk := range slices.Collect(slices.Chunk(ids, 100)) {
		list, err := soqlIDs(chunk)
		if err != nil {
			return nil, err
		}
		recs, err := p.query(ctx, sess, build(list))
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			var v T
			if err := json.Unmarshal(r, &v); err != nil {
				return nil, errors.New("salesforce: could not read a setup record")
			}
			out = append(out, v)
		}
	}
	return out, nil
}

func uniqueSorted(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// ReadOnlyFacts reads, as the inspector, what the subject's user can change: the objects its
// permission sets let it create, edit, delete or modify all of, the system permissions that
// change data, metadata or users, and the Apex classes and pages it can run with the SHA-256 of
// each body as returned. The user must be exactly one active user.
func (p *Provider) ReadOnlyFacts(ctx context.Context, inspector, subject providers.Session) (providers.ReadOnlyFacts, error) {
	insp, ok := asSession(inspector)
	if !ok {
		return providers.ReadOnlyFacts{}, errors.New("salesforce: the inspector session was not made by this provider")
	}
	subj, ok := asSession(subject)
	if !ok {
		return providers.ReadOnlyFacts{}, errors.New("salesforce: the session to inspect was not made by this provider")
	}
	disp, err := p.sf(ctx, subj, "", "org", "display", "--target-org", subj.alias)
	if err != nil {
		return providers.ReadOnlyFacts{}, fmt.Errorf("salesforce: could not read the login's user name: %s", scrub(err.Error(), nil))
	}
	var who struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(disp.Result, &who); err != nil || who.Username == "" {
		return providers.ReadOnlyFacts{}, errors.New("salesforce: org display gave no user name for the login to inspect")
	}

	recs, err := p.query(ctx, insp, "SELECT Id, IsActive FROM User WHERE Username = "+soqlQuote(who.Username))
	if err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	if len(recs) != 1 {
		return providers.ReadOnlyFacts{}, fmt.Errorf("salesforce: the user query returned %d users, want exactly 1", len(recs))
	}
	var user struct {
		ID       string `json:"Id"`
		IsActive bool   `json:"IsActive"`
	}
	if err := json.Unmarshal(recs[0], &user); err != nil || !user.IsActive {
		return providers.ReadOnlyFacts{}, errors.New("salesforce: the user to inspect is not an active user")
	}
	if !sfIDPattern.MatchString(user.ID) {
		return providers.ReadOnlyFacts{}, errors.New("salesforce: the user query returned no user Id")
	}

	// Permission sets, with the sets of any permission set group.
	type assignment struct {
		PermissionSetID      string  `json:"PermissionSetId"`
		PermissionSetGroupID *string `json:"PermissionSetGroupId"`
	}
	assigns, err := queryIn[assignment](ctx, p, insp, []string{user.ID}, func(list string) string {
		return "SELECT PermissionSetId, PermissionSet.Name, PermissionSet.IsOwnedByProfile, PermissionSetGroupId FROM PermissionSetAssignment WHERE AssigneeId IN " + list
	})
	if err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	var setIDs, groupIDs []string
	for _, a := range assigns {
		setIDs = append(setIDs, a.PermissionSetID)
		if a.PermissionSetGroupID != nil && *a.PermissionSetGroupID != "" {
			groupIDs = append(groupIDs, *a.PermissionSetGroupID)
		}
	}
	if len(groupIDs) > 0 {
		type component struct {
			PermissionSetID string `json:"PermissionSetId"`
		}
		comps, err := queryIn[component](ctx, p, insp, uniqueSorted(groupIDs), func(list string) string {
			return "SELECT PermissionSetId FROM PermissionSetGroupComponent WHERE PermissionSetGroupId IN " + list
		})
		if err != nil {
			return providers.ReadOnlyFacts{}, err
		}
		for _, c := range comps {
			setIDs = append(setIDs, c.PermissionSetID)
		}
	}
	setIDs = uniqueSorted(setIDs)
	if len(setIDs) == 0 {
		return providers.ReadOnlyFacts{}, errors.New("salesforce: the user has no permission set, not even its profile's, so nothing can be shown about it")
	}

	out := providers.ReadOnlyFacts{Facts: map[string]any{
		"salesforce.read_only.permission_sets": len(setIDs),
	}}

	// System permissions.
	type setRow struct {
		Name                  string `json:"Name"`
		ModifyAllData         bool   `json:"PermissionsModifyAllData"`
		ViewAllData           bool   `json:"PermissionsViewAllData"`
		ModifyMetadata        bool   `json:"PermissionsModifyMetadata"`
		AuthorApex            bool   `json:"PermissionsAuthorApex"`
		CustomizeApplication  bool   `json:"PermissionsCustomizeApplication"`
		ManageUsers           bool   `json:"PermissionsManageUsers"`
		ManageProfilesPermSet bool   `json:"PermissionsManageProfilesPermissionsets"`
		APIEnabled            bool   `json:"PermissionsApiEnabled"`
	}
	sets, err := queryIn[setRow](ctx, p, insp, setIDs, func(list string) string {
		return "SELECT Name, PermissionsModifyAllData, PermissionsViewAllData, PermissionsModifyMetadata, PermissionsAuthorApex, PermissionsCustomizeApplication, PermissionsManageUsers, PermissionsManageProfilesPermissionsets, PermissionsApiEnabled FROM PermissionSet WHERE Id IN " + list
	})
	if err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	var sys []string
	for _, s := range sets {
		for _, f := range []struct {
			on   bool
			name string
		}{
			{s.ModifyAllData, "ModifyAllData"}, {s.ModifyMetadata, "ModifyMetadata"}, {s.AuthorApex, "AuthorApex"},
			{s.CustomizeApplication, "CustomizeApplication"}, {s.ManageUsers, "ManageUsers"},
			{s.ManageProfilesPermSet, "ManageProfilesPermissionsets"},
		} {
			if f.on {
				sys = append(sys, f.name)
			}
		}
		out.APIEnabled = out.APIEnabled || s.APIEnabled
		out.ViewAllData = out.ViewAllData || s.ViewAllData
	}
	out.SystemPermissions = uniqueSorted(sys)

	// Objects.
	type objRow struct {
		SobjectType string `json:"SobjectType"`
		Parent      struct {
			Name string `json:"Name"`
		} `json:"Parent"`
	}
	objs, err := queryIn[objRow](ctx, p, insp, setIDs, func(list string) string {
		return "SELECT Parent.Name, SobjectType, PermissionsCreate, PermissionsEdit, PermissionsDelete, PermissionsModifyAllRecords FROM ObjectPermissions WHERE ParentId IN " + list +
			" AND (PermissionsCreate = true OR PermissionsEdit = true OR PermissionsDelete = true OR PermissionsModifyAllRecords = true)"
	})
	if err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	for _, o := range objs {
		out.ObjectGrants = append(out.ObjectGrants, providers.ObjectGrant{Object: o.SobjectType, Via: o.Parent.Name})
	}
	slices.SortFunc(out.ObjectGrants, func(a, b providers.ObjectGrant) int {
		if c := strings.Compare(a.Object, b.Object); c != 0 {
			return c
		}
		return strings.Compare(a.Via, b.Via)
	})

	// Executable code: Apex classes and Visualforce pages. Other entity types, such as tabs,
	// do not run code.
	type accessRow struct {
		SetupEntityType string `json:"SetupEntityType"`
		SetupEntityID   string `json:"SetupEntityId"`
	}
	access, err := queryIn[accessRow](ctx, p, insp, setIDs, func(list string) string {
		return "SELECT Parent.Name, SetupEntityType, SetupEntityId FROM SetupEntityAccess WHERE ParentId IN " + list +
			" AND SetupEntityType IN ('ApexClass','ApexPage')"
	})
	if err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	var classIDs, pageIDs []string
	for _, a := range access {
		switch a.SetupEntityType {
		case "ApexClass":
			classIDs = append(classIDs, a.SetupEntityID)
		case "ApexPage":
			pageIDs = append(pageIDs, a.SetupEntityID)
		}
	}
	type codeRow struct {
		Name            string  `json:"Name"`
		NamespacePrefix *string `json:"NamespacePrefix"`
		Body            *string `json:"Body"`
		Markup          *string `json:"Markup"`
	}
	add := func(kind string, ids []string, q string, body func(codeRow) *string) error {
		if len(ids) == 0 {
			return nil
		}
		rows, err := queryIn[codeRow](ctx, p, insp, uniqueSorted(ids), func(list string) string { return q + list })
		if err != nil {
			return err
		}
		for _, r := range rows {
			b := body(r)
			if b == nil {
				return fmt.Errorf("salesforce: the %s %s came back with no body, so its hash cannot be recorded", kind, r.Name)
			}
			name := r.Name
			if r.NamespacePrefix != nil && *r.NamespacePrefix != "" {
				name = *r.NamespacePrefix + "__" + name
			}
			sum := sha256.Sum256([]byte(*b))
			out.Code = append(out.Code, providers.ExecutableCode{Type: kind, Name: name, SHA256: hex.EncodeToString(sum[:])})
		}
		return nil
	}
	if err := add(providers.CodeApex, classIDs, "SELECT Id, Name, NamespacePrefix, Body FROM ApexClass WHERE Id IN ", func(r codeRow) *string { return r.Body }); err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	if err := add(providers.CodePage, pageIDs, "SELECT Id, Name, NamespacePrefix, Markup FROM ApexPage WHERE Id IN ", func(r codeRow) *string { return r.Markup }); err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	slices.SortFunc(out.Code, func(a, b providers.ExecutableCode) int {
		if c := strings.Compare(a.Type, b.Type); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}
