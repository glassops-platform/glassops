package salesforce

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/glassops-platform/glassops/internal/providers"
)

const (
	roUser    = "005000000000001AAA"
	roSetA    = "0PS000000000001AAA"
	roSetB    = "0PS000000000002AAA"
	roGroup   = "0PG000000000001AAA"
	roClassID = "01p000000000001AAA"
	roPageID  = "066000000000001AAA"
)

func recs(rows ...string) fakeReply {
	return fakeReply{Stdout: []byte(fmt.Sprintf(`{"status":0,"result":{"totalSize":%d,"done":true,"records":[%s]}}`, len(rows), strings.Join(rows, ",")))}
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// describeFields is the PermissionSet description of an org that has every field the rule asks
// for, less the ones named in without.
func describeFields(without ...string) fakeReply {
	var names []string
	for _, n := range append(slices.Clone(refusedSystemPermissions), "ApiEnabled", "ViewAllData") {
		if !slices.Contains(without, n) {
			names = append(names, `{"name":"Permissions`+n+`"}`)
		}
	}
	names = append(names, `{"name":"Id"}`, `{"name":"Name"}`)
	return fakeReply{Stdout: []byte(`{"status":0,"result":{"fields":[` + strings.Join(names, ",") + `]}}`)}
}

const roFlowID = "300000000000001AAA"

func roReplies() map[string]fakeReply {
	q := "sf data query --query "
	return map[string]fakeReply{
		"sf org display": {Stdout: []byte(`{"status":0,"result":{"username":"site@example.org"}}`)},
		"sf sobject describe --sobject PermissionSet":                       describeFields(),
		q + "SELECT Id, IsActive FROM User":                                 recs(`{"Id":"` + roUser + `","IsActive":true}`),
		q + "SELECT PermissionSetId":                                        recs(`{"PermissionSetId":"`+roSetA+`","PermissionSetGroupId":null}`, `{"PermissionSetId":"`+roSetB+`","PermissionSetGroupId":"`+roGroup+`"}`),
		q + "SELECT PermissionSetId FROM PermissionSetGroupComponent":       recs(`{"PermissionSetId":"` + roSetA + `"}`),
		q + "SELECT Id, PermissionsModifyAllData":                           recs(`{"Id":"`+roSetA+`","PermissionsApiEnabled":true,"PermissionsViewAllData":true}`, `{"Id":"`+roSetB+`","PermissionsAuthorApex":true,"PermissionsApiEnabled":false}`),
		q + "SELECT Parent.Name, SobjectType, Permissions":                  recs(`{"SobjectType":"Account","Parent":{"Name":"Edit"}}`),
		q + "SELECT Parent.Name, SetupEntityType":                           recs(`{"SetupEntityType":"ApexClass","SetupEntityId":"`+roClassID+`"}`, `{"SetupEntityType":"ApexPage","SetupEntityId":"`+roPageID+`"}`, `{"SetupEntityType":"FlowDefinition","SetupEntityId":"`+roFlowID+`"}`),
		q + "SELECT Id, Name, NamespacePrefix, Body, LengthWithoutComments": recs(`{"Id":"` + roClassID + `","Name":"Site","NamespacePrefix":"ns","Body":"public class Site {}"}`),
		q + "SELECT Id, Name, NamespacePrefix, Markup":                      recs(`{"Id":"` + roPageID + `","Name":"Form","NamespacePrefix":null,"Markup":"<apex:page/>"}`),
		q + "SELECT DurableId, ApiName":                                     recs(`{"DurableId":"` + roFlowID + `","ApiName":"Export","NamespacePrefix":null,"ActiveVersionId":"301000000000001AAA"}`),
	}
}

func roSessions(t *testing.T, replies map[string]fakeReply) (*Provider, *fakeExec, providers.Session, providers.Session) {
	t.Helper()
	f := newFakeExec(replies)
	p := newTestProvider(t, f, nil)
	return p, f, newTestSession(t, providers.Target{Name: "prod", Login: "inspector"}), newTestSession(t, providers.Target{Name: "prod", Login: "site-build"})
}

func TestReadOnlyFactsReadsSetupDataAsTheInspector(t *testing.T) {
	p, f, insp, subj := roSessions(t, roReplies())
	got, err := p.ReadOnlyFacts(context.Background(), insp, subj)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.ObjectGrants) != 1 || got.ObjectGrants[0] != (providers.ObjectGrant{Object: "Account", Via: "Edit"}) {
		t.Fatalf("grants %+v", got.ObjectGrants)
	}
	if want := []string{"AuthorApex"}; len(got.SystemPermissions) != 1 || got.SystemPermissions[0] != want[0] {
		t.Fatalf("system %v", got.SystemPermissions)
	}
	if !got.APIEnabled || !got.ViewAllData {
		t.Fatalf("api %v view all %v", got.APIEnabled, got.ViewAllData)
	}
	want := []providers.ExecutableCode{
		{Type: providers.CodeApex, Name: "ns__Site", SHA256: sum("public class Site {}")},
		{Type: providers.CodeFlow, Name: "Export", SHA256: "301000000000001AAA"},
		{Type: providers.CodePage, Name: "Form", SHA256: sum("<apex:page/>")},
	}
	if len(got.Code) != 3 || got.Code[0] != want[0] || got.Code[1] != want[1] || got.Code[2] != want[2] {
		t.Fatalf("code %+v", got.Code)
	}
	// The group's set joined the direct ones, each once.
	if got.Facts["salesforce.read_only.permission_sets"] != 2 {
		t.Fatalf("facts %v", got.Facts)
	}
	var sawGroup bool
	for _, c := range f.commands() {
		if strings.Contains(c, "PermissionSetGroupComponent") {
			sawGroup = true
		}
		// Only the org display runs as the subject, every query as the inspector.
		if strings.HasPrefix(c, "sf data query") && !strings.Contains(c, "--target-org") {
			t.Errorf("a query without an org: %s", c)
		}
	}
	if !sawGroup {
		t.Fatal("the permission set group was not expanded")
	}
}

func TestReadOnlyFactsFailsClosed(t *testing.T) {
	q := "sf data query --query "
	cases := map[string]struct {
		key   string
		reply fakeReply
		want  string
	}{
		"no user":               {q + "SELECT Id, IsActive FROM User", recs(), "0 users"},
		"two users":             {q + "SELECT Id, IsActive FROM User", recs(`{"Id":"`+roUser+`","IsActive":true}`, `{"Id":"`+roUser+`","IsActive":true}`), "2 users"},
		"inactive":              {q + "SELECT Id, IsActive FROM User", recs(`{"Id":"` + roUser + `","IsActive":false}`), "not an active user"},
		"bad id":                {q + "SELECT Id, IsActive FROM User", recs(`{"Id":"x' OR '1'='1","IsActive":true}`), "no user Id"},
		"no permission set":     {q + "SELECT PermissionSetId, PermissionSet.Name", recs(), "no permission set"},
		"hidden body":           {q + "SELECT Id, Name, NamespacePrefix, Body, LengthWithoutComments", recs(`{"Name":"Hidden","Body":null}`), "no body"},
		"a bad set id":          {q + "SELECT PermissionSetId, PermissionSet.Name", recs(`{"PermissionSetId":"a' OR Id != '","PermissionSetGroupId":null}`), "not a record Id"},
		"an answer in pages":    {q + "SELECT Id, IsActive FROM User", fakeReply{Stdout: []byte(`{"status":0,"result":{"totalSize":1,"done":false,"records":[{"Id":"` + roUser + `","IsActive":true}]}}`)}, "not complete"},
		"a total that differs":  {q + "SELECT Id, IsActive FROM User", fakeReply{Stdout: []byte(`{"status":0,"result":{"totalSize":3,"done":true,"records":[{"Id":"` + roUser + `","IsActive":true}]}}`)}, "totalSize"},
		"no done":               {q + "SELECT Id, IsActive FROM User", fakeReply{Stdout: []byte(`{"status":0,"result":{"totalSize":1,"records":[{"Id":"` + roUser + `","IsActive":true}]}}`)}, "not complete"},
		"a missing set row":     {q + "SELECT Id, PermissionsModifyAllData", recs(`{"Id":"` + roSetA + `","PermissionsApiEnabled":true}`), "no row for set"},
		"an empty body":         {q + "SELECT Id, Name, NamespacePrefix, Body, LengthWithoutComments", recs(`{"Id":"` + roClassID + `","Name":"Hidden","Body":""}`), "no body"},
		"a hidden class":        {q + "SELECT Id, Name, NamespacePrefix, Body, LengthWithoutComments", recs(`{"Id":"` + roClassID + `","Name":"Utils","NamespacePrefix":"pkg","Body":"(hidden)","LengthWithoutComments":-1}`), "pkg__Utils is managed code whose source is hidden"},
		"a hidden stub":         {q + "SELECT Id, Name, NamespacePrefix, Body, LengthWithoutComments", recs(`{"Id":"` + roClassID + `","Name":"Utils","NamespacePrefix":"pkg","Body":"global class Utils { global static void run() {} }","LengthWithoutComments":-1}`), "source is hidden"},
		"a hidden page":         {q + "SELECT Id, Name, NamespacePrefix, Markup", recs(`{"Id":"` + roPageID + `","Name":"Form","NamespacePrefix":"pkg","Markup":"(hidden)"}`), "pkg__Form is managed code"},
		"a class not returned":  {q + "SELECT Id, Name, NamespacePrefix, Body, LengthWithoutComments", recs(), "was not returned"},
		"a flow not returned":   {q + "SELECT DurableId, ApiName", recs(), "flow with Id"},
		"a required field gone": {"sf sobject describe --sobject PermissionSet", describeFields("ModifyMetadata"), "PermissionsModifyMetadata"},
		"no API field":          {"sf sobject describe --sobject PermissionSet", describeFields("ApiEnabled"), "PermissionsApiEnabled"},
		"a query error":         {q + "SELECT Id, PermissionsModifyAllData", fakeReply{ExitCode: 1, Stdout: []byte(`{"status":1,"name":"INSUFFICIENT_ACCESS","message":"no"}`)}, "setup query failed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := roReplies()
			r[tc.key] = tc.reply
			p, _, insp, subj := roSessions(t, r)
			_, err := p.ReadOnlyFacts(context.Background(), insp, subj)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSoqlQuote(t *testing.T) {
	if got := soqlQuote(`a'b\c` + "\n"); got != `'a\'b\\c\n'` {
		t.Fatalf("got %s", got)
	}
}

func TestCheckAPIReserveReadsOnlyTheDailyRequests(t *testing.T) {
	body := `{"status":0,"result":[{"name":"DailyApiRequests","max":100,"remaining":39}]}`
	p, f, sess := reserveSetup(t, fakeReply{Stdout: []byte(body)})
	r, err := p.CheckAPIReserve(context.Background(), sess, providers.ReserveRequest{APIRequests: 0.4})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Reached || r.Remaining != 39 || r.Max != 100 || r.Floor != 40 || len(f.commands()) != 1 {
		t.Fatalf("%+v, calls %v", r, f.commands())
	}
	body = `{"status":0,"result":[{"name":"DailyApiRequests","max":100,"remaining":40}]}`
	p, _, sess = reserveSetup(t, fakeReply{Stdout: []byte(body)})
	if r, err = p.CheckAPIReserve(context.Background(), sess, providers.ReserveRequest{APIRequests: 0.4}); err != nil || r.Reached {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestReadOnlyFactsRefusesTheFlowAndSystemPermissions(t *testing.T) {
	r := roReplies()
	q := "sf data query --query "
	r[q+"SELECT Id, PermissionsModifyAllData"] = recs(`{"Id":"`+roSetA+`","PermissionsApiEnabled":true,"PermissionsRunFlow":true,"PermissionsManageSharing":true}`, `{"Id":"`+roSetB+`","PermissionsApiEnabled":true}`)
	p, f, insp, subj := roSessions(t, r)
	got, err := p.ReadOnlyFacts(context.Background(), insp, subj)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.SystemPermissions) != 2 || got.SystemPermissions[0] != "ManageSharing" || got.SystemPermissions[1] != "RunFlow" {
		t.Fatalf("system %v", got.SystemPermissions)
	}
	// Every refused permission the org has is asked for, and ManageFlow, which does not exist, is not.
	for _, c := range f.commands() {
		if strings.Contains(c, "FROM PermissionSet WHERE") {
			for _, n := range refusedSystemPermissions {
				if !strings.Contains(c, "Permissions"+n) {
					t.Errorf("the query leaves out %s", n)
				}
			}
			if strings.Contains(c, "ManageFlow") {
				t.Error("the query asks for ManageFlow")
			}
		}
	}
}

func TestReadOnlyFactsSkipsAPermissionTheOrgLacks(t *testing.T) {
	r := roReplies()
	r["sf sobject describe --sobject PermissionSet"] = describeFields("ManageExternalConnections", "ManageEncryptionKeys")
	p, f, insp, subj := roSessions(t, r)
	if _, err := p.ReadOnlyFacts(context.Background(), insp, subj); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.commands() {
		if strings.Contains(c, "FROM PermissionSet WHERE") && (strings.Contains(c, "ManageExternalConnections") || strings.Contains(c, "ManageEncryptionKeys")) {
			t.Fatalf("asked for a field the org lacks: %s", c)
		}
	}
}
