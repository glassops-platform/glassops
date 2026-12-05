package salesforce

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	return fakeReply{Stdout: []byte(`{"status":0,"result":{"totalSize":` + string(rune('0'+len(rows))) + `,"records":[` + strings.Join(rows, ",") + `]}}`)}
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func roReplies() map[string]fakeReply {
	q := "sf data query --query "
	return map[string]fakeReply{
		"sf org display":                                              {Stdout: []byte(`{"status":0,"result":{"username":"site@example.org"}}`)},
		q + "SELECT Id, IsActive FROM User":                           recs(`{"Id":"` + roUser + `","IsActive":true}`),
		q + "SELECT PermissionSetId":                                  recs(`{"PermissionSetId":"`+roSetA+`","PermissionSetGroupId":null}`, `{"PermissionSetId":"`+roSetB+`","PermissionSetGroupId":"`+roGroup+`"}`),
		q + "SELECT PermissionSetId FROM PermissionSetGroupComponent": recs(`{"PermissionSetId":"` + roSetA + `"}`),
		q + "SELECT Name, PermissionsModifyAllData":                   recs(`{"Name":"Read","PermissionsApiEnabled":true,"PermissionsViewAllData":true}`, `{"Name":"Edit","PermissionsAuthorApex":true,"PermissionsApiEnabled":false}`),
		q + "SELECT Parent.Name, SobjectType, Permissions":            recs(`{"SobjectType":"Account","Parent":{"Name":"Edit"}}`),
		q + "SELECT Parent.Name, SetupEntityType":                     recs(`{"SetupEntityType":"ApexClass","SetupEntityId":"`+roClassID+`"}`, `{"SetupEntityType":"ApexPage","SetupEntityId":"`+roPageID+`"}`),
		q + "SELECT Id, Name, NamespacePrefix, Body":                  recs(`{"Name":"Site","NamespacePrefix":"ns","Body":"public class Site {}"}`),
		q + "SELECT Id, Name, NamespacePrefix, Markup":                recs(`{"Name":"Form","NamespacePrefix":null,"Markup":"<apex:page/>"}`),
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
		{Type: providers.CodePage, Name: "Form", SHA256: sum("<apex:page/>")},
	}
	if len(got.Code) != 2 || got.Code[0] != want[0] || got.Code[1] != want[1] {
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
		"no user":           {q + "SELECT Id, IsActive FROM User", recs(), "0 users"},
		"two users":         {q + "SELECT Id, IsActive FROM User", recs(`{"Id":"`+roUser+`","IsActive":true}`, `{"Id":"`+roUser+`","IsActive":true}`), "2 users"},
		"inactive":          {q + "SELECT Id, IsActive FROM User", recs(`{"Id":"` + roUser + `","IsActive":false}`), "not an active user"},
		"bad id":            {q + "SELECT Id, IsActive FROM User", recs(`{"Id":"x' OR '1'='1","IsActive":true}`), "no user Id"},
		"no permission set": {q + "SELECT PermissionSetId, PermissionSet.Name", recs(), "no permission set"},
		"hidden body":       {q + "SELECT Id, Name, NamespacePrefix, Body", recs(`{"Name":"Hidden","Body":null}`), "no body"},
		"a bad set id":      {q + "SELECT PermissionSetId, PermissionSet.Name", recs(`{"PermissionSetId":"a' OR Id != '","PermissionSetGroupId":null}`), "not a record Id"},
		"a query error":     {q + "SELECT Name, PermissionsModifyAllData", fakeReply{ExitCode: 1, Stdout: []byte(`{"status":1,"name":"INSUFFICIENT_ACCESS","message":"no"}`)}, "setup query failed"},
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
