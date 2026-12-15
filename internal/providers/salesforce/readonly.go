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

var (
	_ providers.ReadOnlyReporter = (*Provider)(nil)
	_ providers.LoginIdentifier  = (*Provider)(nil)
)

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
		TotalSize *int              `json:"totalSize"`
		Done      *bool             `json:"done"`
		Records   []json.RawMessage `json:"records"`
	}
	if err := json.Unmarshal(env.Result, &res); err != nil {
		return nil, errors.New("salesforce: could not read a setup query answer")
	}
	// A page of an answer is not the answer. Reading what a login can change from part of it
	// would pass a login whose write grant sits on the missing page.
	if res.Done == nil || !*res.Done {
		return nil, errors.New("salesforce: a setup query answer is not complete (done is not true), so it is not used")
	}
	if res.TotalSize == nil || *res.TotalSize != len(res.Records) {
		return nil, errors.New("salesforce: a setup query answer holds a different number of records than its totalSize, so it is not used")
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

// requiredSystemPermissions must exist as fields of PermissionSet, or the proof fails closed.
var requiredSystemPermissions = []string{"ModifyAllData", "ModifyMetadata", "AuthorApex", "CustomizeApplication", "ManageUsers", "ManageProfilesPermissionsets"}

// refusedSystemPermissions are the system permissions a read login may not hold: each one lets a
// user change data, metadata or users, run a flow in system mode, or reach a credential, by a
// route the object permissions do not show. A permission an org does not have cannot be held, so
// it is skipped there.
var refusedSystemPermissions = append(slices.Clone(requiredSystemPermissions),
	"AssignPermissionSets", "ManageInternalUsers", "ResetPasswords", "ManageRoles", "ManageSharing", "InstallPackaging",
	"ImportCustomObjects", "RunFlow", "ManageDataIntegrations", "TransferAnyEntity", "ManageCustomPermissions",
	"EditReadonlyFields", "ManageAuthProviders", "ManageRemoteAccess", "ManageEncryptionKeys", "ManageCertificates",
	"ManageNamedCredentials", "ManageExternalConnections")

// permissionSetFields returns the names of the fields of PermissionSet in the inspector's org.
func (p *Provider) permissionSetFields(ctx context.Context, insp *session) (map[string]bool, error) {
	env, err := p.sf(ctx, insp, "", "sobject", "describe", "--sobject", "PermissionSet", "--target-org", insp.alias)
	if err != nil {
		return nil, fmt.Errorf("salesforce: could not describe PermissionSet: %s", scrub(err.Error(), nil))
	}
	var d struct {
		Fields []struct {
			Name string `json:"name"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(env.Result, &d); err != nil || len(d.Fields) == 0 {
		return nil, errors.New("salesforce: could not read the description of PermissionSet")
	}
	m := make(map[string]bool, len(d.Fields))
	for _, f := range d.Fields {
		m[f.Name] = true
	}
	return m, nil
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

	// System permissions. The fields are read from the org's own PermissionSet description, so a
	// permission an org or API version does not have is not asked for. The permissions that
	// matter most must exist, or nothing is proved.
	fields, err := p.permissionSetFields(ctx, insp)
	if err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	for _, name := range append(slices.Clone(requiredSystemPermissions), "ApiEnabled") {
		if !fields["Permissions"+name] {
			return providers.ReadOnlyFacts{}, fmt.Errorf("salesforce: PermissionSet has no Permissions%s field in this org, so the system permissions cannot be proved", name)
		}
	}
	var sel []string
	var checked []string
	for _, name := range refusedSystemPermissions {
		if fields["Permissions"+name] {
			sel = append(sel, "Permissions"+name)
			checked = append(checked, name)
		}
	}
	sel = append(sel, "PermissionsApiEnabled")
	if fields["PermissionsViewAllData"] {
		sel = append(sel, "PermissionsViewAllData")
	}
	setRows, err := queryIn[map[string]any](ctx, p, insp, setIDs, func(list string) string {
		return "SELECT Id, " + strings.Join(sel, ", ") + " FROM PermissionSet WHERE Id IN " + list
	})
	if err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	gotSets := map[string]bool{}
	var sys []string
	for _, row := range setRows {
		if id, _ := row["Id"].(string); id != "" {
			gotSets[id] = true
		}
		for _, name := range checked {
			if on, _ := row["Permissions"+name].(bool); on {
				sys = append(sys, name)
			}
		}
		if on, _ := row["PermissionsApiEnabled"].(bool); on {
			out.APIEnabled = true
		}
		if on, _ := row["PermissionsViewAllData"].(bool); on {
			out.ViewAllData = true
		}
	}
	for _, id := range setIDs {
		if !gotSets[id] {
			return providers.ReadOnlyFacts{}, fmt.Errorf("salesforce: the permission set query returned no row for set %s, so what it grants is not known", id)
		}
	}
	out.SystemPermissions = uniqueSorted(sys)
	out.Facts["salesforce.read_only.system_permissions_checked"] = len(checked)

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

	// Executable code: Apex classes, Visualforce pages and flows. Other entity types, such as
	// tabs, do not run code.
	type accessRow struct {
		SetupEntityType string `json:"SetupEntityType"`
		SetupEntityID   string `json:"SetupEntityId"`
	}
	access, err := queryIn[accessRow](ctx, p, insp, setIDs, func(list string) string {
		return "SELECT Parent.Name, SetupEntityType, SetupEntityId FROM SetupEntityAccess WHERE ParentId IN " + list +
			" AND SetupEntityType IN ('ApexClass','ApexPage','FlowDefinition')"
	})
	if err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	var classIDs, pageIDs, flowIDs []string
	for _, a := range access {
		switch a.SetupEntityType {
		case "ApexClass":
			classIDs = append(classIDs, a.SetupEntityID)
		case "ApexPage":
			pageIDs = append(pageIDs, a.SetupEntityID)
		case "FlowDefinition":
			flowIDs = append(flowIDs, a.SetupEntityID)
		}
	}
	type codeRow struct {
		ID              string  `json:"Id"`
		Name            string  `json:"Name"`
		NamespacePrefix *string `json:"NamespacePrefix"`
		Body            *string `json:"Body"`
		Markup          *string `json:"Markup"`
		// LengthWithoutComments is -1 for a managed class whose source is hidden. Its Body
		// is then a placeholder or a stub of the global signatures, not the code that runs.
		LengthWithoutComments *int `json:"LengthWithoutComments"`
	}
	add := func(kind string, ids []string, q string, body func(codeRow) *string) error {
		if len(ids) == 0 {
			return nil
		}
		ids = uniqueSorted(ids)
		rows, err := queryIn[codeRow](ctx, p, insp, ids, func(list string) string { return q + list })
		if err != nil {
			return err
		}
		got := map[string]bool{}
		for _, r := range rows {
			got[r.ID] = true
			b := body(r)
			// A body that is null, or empty, is one the inspector cannot read, such as a
			// protected managed class. Hashing it would give every such class the same hash.
			name := r.Name
			if r.NamespacePrefix != nil && *r.NamespacePrefix != "" {
				name = *r.NamespacePrefix + "__" + name
			}
			if b == nil || *b == "" {
				return fmt.Errorf("salesforce: the %s %s came back with no body, so its hash cannot be recorded", kind, name)
			}
			// A managed class or page whose source is hidden returns a placeholder or a stub
			// in place of the code that runs. Its hash would not change when the package is
			// upgraded, so it is refused whether or not it is listed.
			if hiddenSource(*b, r.LengthWithoutComments) {
				return fmt.Errorf("salesforce: the %s %s is managed code whose source is hidden, so what it runs cannot be checked. Remove its access from the read login", kind, name)
			}
			sum := sha256.Sum256([]byte(*b))
			out.Code = append(out.Code, providers.ExecutableCode{Type: kind, Name: name, SHA256: hex.EncodeToString(sum[:])})
		}
		// A class the login can run but the inspector cannot see is not shown by the answer at
		// all, so every Id that was asked for must have come back.
		for _, id := range ids {
			if !got[id] {
				return fmt.Errorf("salesforce: the %s with Id %s was not returned to the inspector, so its body cannot be hashed", kind, id)
			}
		}
		return nil
	}
	if err := add(providers.CodeApex, classIDs, "SELECT Id, Name, NamespacePrefix, Body, LengthWithoutComments FROM ApexClass WHERE Id IN ", func(r codeRow) *string { return r.Body }); err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	if err := add(providers.CodePage, pageIDs, "SELECT Id, Name, NamespacePrefix, Markup FROM ApexPage WHERE Id IN ", func(r codeRow) *string { return r.Markup }); err != nil {
		return providers.ReadOnlyFacts{}, err
	}
	if len(flowIDs) > 0 {
		// A flow has no body to hash. Its identity is the active version, so a version that is
		// activated later changes it.
		type flowRow struct {
			DurableID       string  `json:"DurableId"`
			APIName         string  `json:"ApiName"`
			NamespacePrefix *string `json:"NamespacePrefix"`
			ActiveVersionID *string `json:"ActiveVersionId"`
		}
		flowIDs = uniqueSorted(flowIDs)
		rows, err := queryIn[flowRow](ctx, p, insp, flowIDs, func(list string) string {
			return "SELECT DurableId, ApiName, NamespacePrefix, ActiveVersionId FROM FlowDefinitionView WHERE DurableId IN " + list
		})
		if err != nil {
			return providers.ReadOnlyFacts{}, err
		}
		got := map[string]bool{}
		for _, r := range rows {
			got[r.DurableID] = true
			name := r.APIName
			if r.NamespacePrefix != nil && *r.NamespacePrefix != "" {
				name = *r.NamespacePrefix + "__" + name
			}
			ident := "inactive"
			if r.ActiveVersionID != nil && *r.ActiveVersionID != "" {
				ident = *r.ActiveVersionID
			}
			out.Code = append(out.Code, providers.ExecutableCode{Type: providers.CodeFlow, Name: name, SHA256: ident})
		}
		for _, id := range flowIDs {
			if !got[id] {
				return providers.ReadOnlyFacts{}, fmt.Errorf("salesforce: the flow with Id %s was not returned to the inspector, so its version cannot be recorded", id)
			}
		}
	}
	slices.SortFunc(out.Code, func(a, b providers.ExecutableCode) int {
		if c := strings.Compare(a.Type, b.Type); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// hiddenSourcePlaceholder is the body Salesforce returns for a managed class or page whose
// source is not visible to the org.
const hiddenSourcePlaceholder = "(hidden)"

// hiddenSource reports whether a class or page body is not the code that runs: the hidden
// placeholder, or a class whose length without comments is -1.
func hiddenSource(body string, lengthWithoutComments *int) bool {
	if strings.TrimSpace(body) == hiddenSourcePlaceholder {
		return true
	}
	return lengthWithoutComments != nil && *lengthWithoutComments == -1
}
