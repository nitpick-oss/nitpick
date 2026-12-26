package scim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
)

const secret = "0123456789abcdef0123456789abcdef-scim-secret"

var bg = context.Background()

func models() []any { return append(Models(), server.Models()...) }

type audit struct {
	mu     sync.Mutex
	events []server.AuditEvent
}

func (a *audit) Record(_ context.Context, e server.AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

func (a *audit) has(action, outcome, actor string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, e := range a.events {
		if e.Action == action && e.Outcome == outcome && (actor == "" || e.Actor == actor) {
			return true
		}
	}
	return false
}

type api struct {
	t     *testing.T
	ts    *httptest.Server
	store *Store
	audit *audit
	db    *database.DB
	// client is the HTTP client to use; nil is the default. A TLS test server needs
	// its own.
	client *http.Client
}

func newAPI(t *testing.T, cfg Config) *api {
	t.Helper()
	return newAPIOn(t, databasetest.One(t, models()), cfg)
}

func newAPIOn(t *testing.T, db *database.DB, cfg Config) *api {
	t.Helper()
	if cfg.Provider == "" {
		cfg.Provider = "fake"
	}
	store := NewStore(db, cfg)
	tok, err := NewToken("okta", secret)
	if err != nil {
		t.Fatal(err)
	}
	a := &audit{}
	comp := NewComponent(store, []Token{tok}, a, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv, err := server.New(server.Config{DB: db, Components: []server.Component{comp}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &api{t: t, ts: ts, store: store, audit: a, db: db}
}

// do sends a request as the provisioning client and decodes the answer.
func (a *api) do(method, path string, body any) (int, map[string]any, http.Header) {
	a.t.Helper()
	return a.doAs("Bearer "+secret, method, path, body)
}

func (a *api) doAs(auth, method, path string, body any) (int, map[string]any, http.Header) {
	a.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case string:
		rd = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			a.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.ts.URL+"/scim/v2"+path, rd)
	if err != nil {
		a.t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/scim+json")
	}
	c := a.client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, resp.Header
}

func (a *api) mustUser(userName string, extra map[string]any) string {
	a.t.Helper()
	body := map[string]any{"schemas": []string{SchemaUser}, "userName": userName}
	for k, v := range extra {
		body[k] = v
	}
	code, out, _ := a.do("POST", "/Users", body)
	if code != http.StatusCreated {
		a.t.Fatalf("create %s = %d %v", userName, code, out)
	}
	return out["id"].(string)
}

func (a *api) mustGroup(name string, members ...string) string {
	a.t.Helper()
	refs := []map[string]string{}
	for _, m := range members {
		refs = append(refs, map[string]string{"value": m})
	}
	code, out, _ := a.do("POST", "/Groups", map[string]any{"schemas": []string{SchemaGroup}, "displayName": name, "members": refs})
	if code != http.StatusCreated {
		a.t.Fatalf("create group %s = %d %v", name, code, out)
	}
	return out["id"].(string)
}

func patch(ops ...map[string]any) map[string]any {
	return map[string]any{"schemas": []string{SchemaPatch}, "Operations": ops}
}

func TestEveryRouteRefusesARequestWithoutTheTokenAndNamesTheScheme(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", nil)
	for _, bad := range []string{"", "Bearer ", "Bearer wrong", "Basic " + secret, "bearer " + secret, "Bearer " + secret + "x"} {
		for _, rt := range []struct{ method, path string }{
			{"GET", "/Users"}, {"POST", "/Users"}, {"GET", "/Users/" + id}, {"PUT", "/Users/" + id}, {"PATCH", "/Users/" + id}, {"DELETE", "/Users/" + id},
			{"GET", "/Groups"}, {"POST", "/Groups"}, {"GET", "/ServiceProviderConfig"}, {"GET", "/Schemas"}, {"GET", "/ResourceTypes"},
		} {
			code, body, hdr := a.doAs(bad, rt.method, rt.path, map[string]any{})
			if code != http.StatusUnauthorized {
				t.Errorf("%s %s with %q = %d, want 401", rt.method, rt.path, bad, code)
			}
			if hdr.Get("WWW-Authenticate") == "" || body["status"] != "401" {
				t.Errorf("%s %s: a refusal names no scheme or is not a SCIM error: %v %v", rt.method, rt.path, hdr, body)
			}
		}
	}
	if code, _, _ := a.do("GET", "/Users/"+id, nil); code != http.StatusOK {
		t.Errorf("the right token = %d", code)
	}
}

func TestATokenSecretThatIsTooShortToBeSafeIsRefused(t *testing.T) {
	if _, err := NewToken("x", "short"); err == nil {
		t.Fatal("a 5 character secret was accepted")
	}
	if _, err := NewToken("x", strings.Repeat("a", MinSecretLen)); err != nil {
		t.Fatalf("a secret of the minimum length was refused: %v", err)
	}
	if _, err := TokenFromHash("x", "zz"); err == nil {
		t.Fatal("a bad hash was accepted")
	}
}

func TestADeniedTokenIsAuditedAtMostOncePerHalfMinute(t *testing.T) {
	a := newAPI(t, Config{})
	for i := 0; i < 20; i++ {
		a.doAs("Bearer nope", "GET", "/Users", nil)
	}
	a.audit.mu.Lock()
	n := 0
	for _, e := range a.audit.events {
		if e.Action == "scim.auth" {
			n++
		}
	}
	a.audit.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d denied-token events for 20 attempts, want 1", n)
	}
}

func TestTheDiscoveryDocumentsDescribeWhatTheServerDoes(t *testing.T) {
	a := newAPI(t, Config{})
	code, spc, _ := a.do("GET", "/ServiceProviderConfig", nil)
	if code != 200 || spc["patch"].(map[string]any)["supported"] != true || spc["bulk"].(map[string]any)["supported"] != false {
		t.Errorf("ServiceProviderConfig = %d %v", code, spc)
	}
	_, rt, _ := a.do("GET", "/ResourceTypes", nil)
	if rt["totalResults"].(float64) != 2 {
		t.Errorf("ResourceTypes = %v", rt)
	}
	if code, _, _ := a.do("GET", "/ResourceTypes/User", nil); code != 200 {
		t.Errorf("ResourceTypes/User = %d", code)
	}
	if code, _, _ := a.do("GET", "/ResourceTypes/Nope", nil); code != 404 {
		t.Errorf("an unknown resource type = %d, want 404", code)
	}
	if code, doc, _ := a.do("GET", "/Schemas/"+SchemaUser, nil); code != 200 || doc["name"] != "User" {
		t.Errorf("Schemas/User = %d %v", code, doc)
	}
	if code, _, _ := a.do("GET", "/Schemas/urn:nope", nil); code != 404 {
		t.Errorf("an unknown schema = %d, want 404", code)
	}
}

func TestCreatingAUserReturnsItWithItsLocationAndMeta(t *testing.T) {
	a := newAPI(t, Config{BaseURL: "https://nitpick.example.com"})
	code, u, hdr := a.do("POST", "/Users", map[string]any{
		"schemas": []string{SchemaUser}, "userName": "Ana.Lopez@Example.com", "externalId": "00u1", "displayName": "Ana López",
		"name": map[string]any{"givenName": "Ana", "familyName": "López"}, "emails": []map[string]any{{"value": "Ana@example.com", "primary": true}},
		"password": "must-never-be-kept",
	})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, u)
	}
	id := u["id"].(string)
	if hdr.Get("Location") != "https://nitpick.example.com/scim/v2/Users/"+id || u["meta"].(map[string]any)["location"] != hdr.Get("Location") {
		t.Errorf("location = %q, meta %v", hdr.Get("Location"), u["meta"])
	}
	if u["userName"] != "Ana.Lopez@Example.com" || u["active"] != true || u["displayName"] != "Ana López" {
		t.Errorf("user = %v", u)
	}
	if _, kept := u["password"]; kept {
		t.Error("a password the client sent came back")
	}
	if u["meta"].(map[string]any)["resourceType"] != "User" {
		t.Errorf("meta = %v", u["meta"])
	}
	if !a.audit.has("scim.user.create", "ok", "token:okta") {
		t.Error("creating a user was not audited with the token that did it")
	}
}

func TestAUserNameThatDiffersOnlyInCaseIsAConflict(t *testing.T) {
	a := newAPI(t, Config{})
	a.mustUser("Ana@Example.com", nil)
	code, body, _ := a.do("POST", "/Users", map[string]any{"schemas": []string{SchemaUser}, "userName": "ana@example.COM"})
	if code != http.StatusConflict || body["scimType"] != "uniqueness" {
		t.Fatalf("duplicate = %d %v, want 409 uniqueness", code, body)
	}
	a.mustUser("bob", map[string]any{"externalId": "x1"})
	if code, body, _ := a.do("POST", "/Users", map[string]any{"schemas": []string{SchemaUser}, "userName": "carol", "externalId": "x1"}); code != http.StatusConflict {
		t.Fatalf("a repeated externalId = %d %v, want 409", code, body)
	}
	// Two users with no externalId are not a conflict.
	a.mustUser("dan", nil)
	a.mustUser("erin", nil)
}

func TestAUserThatCannotBeKeptIsRefusedWithWhy(t *testing.T) {
	a := newAPI(t, Config{})
	for name, body := range map[string]any{
		"no userName":      map[string]any{"schemas": []string{SchemaUser}},
		"a blank userName": map[string]any{"userName": "   "},
		"a long userName":  map[string]any{"userName": strings.Repeat("a", 256)},
		"a control char":   map[string]any{"userName": "a\nb"},
		"too many emails":  map[string]any{"userName": "a", "emails": make([]map[string]string, 11)},
		"active not bool":  map[string]any{"userName": "a", "active": "maybe"},
		"not json":         "{",
		"two documents":    `{"userName":"a"}{"userName":"b"}`,
	} {
		code, out, _ := a.do("POST", "/Users", body)
		if code != http.StatusBadRequest {
			t.Errorf("%s = %d %v, want 400", name, code, out)
		}
	}
	if _, total, _ := a.store.ListUsers(bg, "", 1, 10); total != 0 {
		t.Errorf("%d users kept from refused requests", total)
	}
}

func TestABodyOfTheWrongTypeOrTheWrongSizeIsRefused(t *testing.T) {
	a := newAPI(t, Config{})
	req, _ := http.NewRequest("POST", a.ts.URL+"/scim/v2/Users", strings.NewReader(`userName=a`))
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("a form body = %d, want 415", resp.StatusCode)
	}
	big := `{"userName":"a","displayName":"` + strings.Repeat("x", maxBody) + `"}`
	if code, _, _ := a.do("POST", "/Users", big); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over the limit = %d, want 413", code)
	}
}

func TestListingFiltersPagesAndCountsWithoutReturningEverything(t *testing.T) {
	a := newAPI(t, Config{})
	for i := 0; i < 7; i++ {
		a.mustUser(fmt.Sprintf("user%d@example.com", i), map[string]any{"displayName": fmt.Sprintf("User %d", i)})
	}
	_, all, _ := a.do("GET", "/Users", nil)
	if all["totalResults"].(float64) != 7 || len(all["Resources"].([]any)) != 7 {
		t.Fatalf("all = %v", all["totalResults"])
	}
	_, page2, _ := a.do("GET", "/Users?startIndex=4&count=3", nil)
	if page2["totalResults"].(float64) != 7 || page2["startIndex"].(float64) != 4 || len(page2["Resources"].([]any)) != 3 || page2["itemsPerPage"].(float64) != 3 {
		t.Errorf("page 2 = %v", page2)
	}
	_, count0, _ := a.do("GET", "/Users?count=0", nil)
	if count0["totalResults"].(float64) != 7 || len(count0["Resources"].([]any)) != 0 {
		t.Errorf("count=0 = %v", count0)
	}
	_, one, _ := a.do("GET", `/Users?filter=`+urlEscape(`userName eq "USER3@example.com"`), nil)
	if one["totalResults"].(float64) != 1 {
		t.Errorf("a case-insensitive userName filter found %v", one["totalResults"])
	}
	_, many, _ := a.do("GET", `/Users?filter=`+urlEscape(`userName sw "user" and displayName co "User 1"`), nil)
	if many["totalResults"].(float64) != 1 {
		t.Errorf("a compound filter found %v", many["totalResults"])
	}
	_, none, _ := a.do("GET", `/Users?filter=`+urlEscape(`userName eq "x\" or 1=1 --"`), nil)
	if none["totalResults"].(float64) != 0 {
		t.Errorf("an injection attempt matched %v users", none["totalResults"])
	}
	_, huge, _ := a.do("GET", "/Users?count=100000&startIndex=-5", nil)
	if huge["startIndex"].(float64) != 1 || len(huge["Resources"].([]any)) != 7 {
		t.Errorf("out of range paging = %v", huge["startIndex"])
	}
	for name, q := range map[string]string{
		"a bad filter":     `filter=` + urlEscape(`userName eq`),
		"an unknown field": `filter=` + urlEscape(`password eq "x"`),
		"a bad startIndex": `startIndex=abc`,
		"a bad count":      `count=1.5`,
	} {
		code, body, _ := a.do("GET", "/Users?"+q, nil)
		if code != http.StatusBadRequest {
			t.Errorf("%s = %d %v, want 400", name, code, body)
		}
	}
	if _, body, _ := a.do("GET", `/Users?filter=`+urlEscape(`userName eq`), nil); body["scimType"] != "invalidFilter" {
		t.Errorf("a bad filter's scimType = %v", body["scimType"])
	}
}

func urlEscape(s string) string {
	return strings.NewReplacer(" ", "%20", `"`, "%22", "=", "%3D", "\\", "%5C").Replace(s)
}

func TestAReplaceSetsEverythingTheClientSentAndClearsWhatItLeftOut(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", map[string]any{"displayName": "Ana", "externalId": "x1", "emails": []map[string]any{{"value": "a@b.io"}}})
	code, u, _ := a.do("PUT", "/Users/"+id, map[string]any{"schemas": []string{SchemaUser}, "userName": "ana2", "active": true})
	if code != 200 || u["userName"] != "ana2" {
		t.Fatalf("put = %d %v", code, u)
	}
	if _, kept := u["displayName"]; kept {
		t.Errorf("a replace kept displayName: %v", u)
	}
	if _, kept := u["emails"]; kept {
		t.Errorf("a replace kept emails: %v", u)
	}
	if _, kept := u["externalId"]; kept {
		t.Errorf("a replace kept externalId: %v", u)
	}
	if code, _, _ := a.do("PUT", "/Users/"+id, map[string]any{"displayName": "no userName"}); code != 400 {
		t.Errorf("a replace without userName = %d, want 400", code)
	}
	if code, _, _ := a.do("PUT", "/Users/nope", map[string]any{"userName": "x"}); code != 404 {
		t.Errorf("a replace of a missing user = %d, want 404", code)
	}
}

func TestAReplaceCannotTakeAnotherUsersName(t *testing.T) {
	a := newAPI(t, Config{})
	a.mustUser("ana", nil)
	id := a.mustUser("bob", nil)
	if code, _, _ := a.do("PUT", "/Users/"+id, map[string]any{"userName": "ANA"}); code != http.StatusConflict {
		t.Fatalf("taking a name = %d, want 409", code)
	}
}

func TestPatchTakesTheFormsOktaAndEntraSend(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", map[string]any{"displayName": "Ana", "externalId": "x1"})
	// In order: each one sets displayName, and the last one wins.
	for _, step := range []struct {
		name string
		body map[string]any
	}{
		{"okta: no path, an object", patch(map[string]any{"op": "replace", "value": map[string]any{"displayName": "Ana B", "active": true}})},
		{"entra: a path and a string", patch(map[string]any{"op": "Replace", "path": "displayName", "value": "Ana C"})},
		{"entra: nested name", patch(map[string]any{"op": "Replace", "path": "name.givenName", "value": "Anita"})},
		{"entra: emails with a filter", patch(map[string]any{"op": "Add", "path": `emails[type eq "work"].value`, "value": "ana@work.io"})},
		{"an enterprise attribute (kept nowhere)", patch(map[string]any{"op": "replace", "path": "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department", "value": "x"})},
		{"a core-schema path", patch(map[string]any{"op": "replace", "path": SchemaUser + ":displayName", "value": "Ana D"})},
	} {
		if code, out, _ := a.do("PATCH", "/Users/"+id, step.body); code != 200 {
			t.Errorf("%s = %d %v", step.name, code, out)
		}
	}
	_, u, _ := a.do("GET", "/Users/"+id, nil)
	if u["displayName"] != "Ana D" || u["name"].(map[string]any)["givenName"] != "Anita" {
		t.Errorf("after patches: %v", u)
	}
	if em := u["emails"].([]any); em[0].(map[string]any)["value"] != "ana@work.io" {
		t.Errorf("emails = %v", u["emails"])
	}
	// Removing an attribute clears it.
	a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "remove", "path": "externalId"}))
	if _, u, _ := a.do("GET", "/Users/"+id, nil); u["externalId"] != nil {
		t.Errorf("externalId after remove = %v", u["externalId"])
	}
}

func TestPatchReadsActiveAsEntraSendsItAndRefusesWhatItCannotRead(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", nil)
	for _, v := range []any{"False", false, "false"} {
		a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "active", "value": "True"}))
		code, u, _ := a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "active", "value": v}))
		if code != 200 || u["active"] != false {
			t.Errorf("active=%v gave %d %v, want inactive", v, code, u["active"])
		}
	}
	for name, body := range map[string]map[string]any{
		"no operations":        patch(),
		"an unknown op":        patch(map[string]any{"op": "copy", "path": "displayName", "value": "x"}),
		"active not a boolean": patch(map[string]any{"op": "replace", "path": "active", "value": "soon"}),
		"remove userName":      patch(map[string]any{"op": "remove", "path": "userName"}),
		"remove active":        patch(map[string]any{"op": "remove", "path": "active"}),
		"no path, a string":    patch(map[string]any{"op": "replace", "value": "x"}),
		"no path, remove":      patch(map[string]any{"op": "remove"}),
		"emails not readable":  patch(map[string]any{"op": "add", "path": "emails", "value": 5}),
		"userName taken":       patch(map[string]any{"op": "replace", "path": "userName", "value": "ana"}),
	} {
		code, _, _ := a.do("PATCH", "/Users/"+id, body)
		if name == "userName taken" {
			if code != 200 { // renaming to the same name is not a conflict
				t.Errorf("%s = %d", name, code)
			}
			continue
		}
		if code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, code)
		}
	}
	ops := make([]map[string]any, maxPatchOps+1)
	for i := range ops {
		ops[i] = map[string]any{"op": "replace", "path": "displayName", "value": "x"}
	}
	if code, _, _ := a.do("PATCH", "/Users/"+id, patch(ops...)); code != 400 {
		t.Errorf("%d operations = %d, want 400", len(ops), code)
	}
}

func TestDeletingAUserRemovesItAndAMissingOneIs404(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", nil)
	g := a.mustGroup("eng", id)
	if code, _, _ := a.do("DELETE", "/Users/"+id, nil); code != http.StatusNoContent {
		t.Fatalf("delete = %d", code)
	}
	if code, _, _ := a.do("GET", "/Users/"+id, nil); code != 404 {
		t.Errorf("get after delete = %d", code)
	}
	if code, _, _ := a.do("DELETE", "/Users/"+id, nil); code != 404 {
		t.Errorf("a second delete = %d", code)
	}
	_, grp, _ := a.do("GET", "/Groups/"+g, nil)
	if grp["members"] != nil {
		t.Errorf("a deleted user is still a member: %v", grp["members"])
	}
	if !a.audit.has("scim.user.delete", "ok", "token:okta") {
		t.Error("the delete was not audited")
	}
}

func TestGroupsHoldMembersAndTheirNamesAreUnique(t *testing.T) {
	a := newAPI(t, Config{})
	ana, bob := a.mustUser("ana", nil), a.mustUser("bob", nil)
	g := a.mustGroup("eng", ana)
	_, got, _ := a.do("GET", "/Groups/"+g, nil)
	if m := got["members"].([]any); len(m) != 1 || m[0].(map[string]any)["value"] != ana || m[0].(map[string]any)["display"] != "ana" {
		t.Fatalf("members = %v", got["members"])
	}
	// Group names are exact, as a role rule's group is, so only "eng" twice is a conflict.
	if code, _, _ := a.do("POST", "/Groups", map[string]any{"displayName": "eng"}); code != http.StatusConflict {
		t.Errorf("a repeated group name = %d, want 409", code)
	}
	if code, body, _ := a.do("POST", "/Groups", map[string]any{"displayName": "x", "members": []map[string]string{{"value": "no-such-user"}}}); code != 400 {
		t.Errorf("a member that is not a user = %d %v, want 400", code, body)
	}
	if code, _, _ := a.do("POST", "/Groups", map[string]any{"members": []map[string]string{}}); code != 400 {
		t.Errorf("a group with no name = %d", code)
	}
	_, mine, _ := a.do("GET", "/Users/"+ana, nil)
	if gr := mine["groups"].([]any); len(gr) != 1 || gr[0].(map[string]any)["display"] != "eng" {
		t.Errorf("the user's groups = %v", mine["groups"])
	}
	_ = bob
}

func TestPatchingGroupMembersAddsRemovesAndReplaces(t *testing.T) {
	a := newAPI(t, Config{})
	ana, bob, cy := a.mustUser("ana", nil), a.mustUser("bob", nil), a.mustUser("cy", nil)
	g := a.mustGroup("eng")
	members := func() []string {
		_, got, _ := a.do("GET", "/Groups/"+g, nil)
		var out []string
		for _, m := range asList(got["members"]) {
			out = append(out, m.(map[string]any)["display"].(string))
		}
		return out
	}
	step := func(name string, op map[string]any, want ...string) {
		t.Helper()
		if code, out, _ := a.do("PATCH", "/Groups/"+g, patch(op)); code != 200 {
			t.Fatalf("%s = %d %v", name, code, out)
		}
		got := members()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: members = %v, want %v", name, got, want)
		}
	}
	step("add two", map[string]any{"op": "add", "path": "members", "value": []map[string]string{{"value": ana}, {"value": bob}}}, "ana", "bob")
	step("add one already there", map[string]any{"op": "add", "path": "members", "value": []map[string]string{{"value": ana}, {"value": cy}}}, "ana", "bob", "cy")
	step("remove by filter (Entra)", map[string]any{"op": "remove", "path": fmt.Sprintf(`members[value eq "%s"]`, bob)}, "ana", "cy")
	step("remove by value", map[string]any{"op": "remove", "path": "members", "value": []map[string]string{{"value": cy}}}, "ana")
	step("replace", map[string]any{"op": "replace", "path": "members", "value": []map[string]string{{"value": bob}, {"value": cy}}}, "bob", "cy")
	step("remove all", map[string]any{"op": "remove", "path": "members"})
	step("okta: no path", map[string]any{"op": "add", "value": map[string]any{"members": []map[string]string{{"value": ana}}}}, "ana")
	if code, _, _ := a.do("PATCH", "/Groups/"+g, patch(map[string]any{"op": "add", "path": "members", "value": []map[string]string{{"value": "ghost"}}})); code != 400 {
		t.Errorf("adding a ghost = %d, want 400", code)
	}
	if got := members(); strings.Join(got, ",") != "ana" {
		t.Errorf("a refused patch changed the members: %v", got)
	}
	if code, out, _ := a.do("PATCH", "/Groups/"+g, patch(map[string]any{"op": "replace", "path": "displayName", "value": "platform"})); code != 200 || out["displayName"] != "platform" {
		t.Errorf("rename = %d %v", code, out)
	}
}

func TestAUserWithoutTheMatchAttributeIsRefused(t *testing.T) {
	a := newAPI(t, Config{Match: "externalId"})
	user := "/Users/" + a.mustUser("ana", map[string]any{"externalId": "subject-ana"})
	status, before, _ := a.do("GET", user, nil)
	if status != http.StatusOK || before["externalId"] != "subject-ana" {
		t.Fatalf("initial user = %d %v", status, before)
	}
	for _, fields := range []map[string]any{
		{}, {"externalId": nil}, {"externalId": ""}, {"externalId": " \t"},
	} {
		fields["userName"] = "bob"
		for _, op := range []struct{ method, path string }{{"POST", "/Users"}, {"PUT", user}} {
			status, body, _ := a.do(op.method, op.path, fields)
			if status != http.StatusBadRequest || body["scimType"] != "invalidValue" {
				t.Errorf("%s without a usable externalId (%v) = %d %v, want 400 invalidValue", op.method, fields, status, body)
			}
		}
	}
	status, users, _ := a.do("GET", "/Users", nil)
	if status != http.StatusOK || users["totalResults"] != float64(1) {
		t.Errorf("users after refused creates = %d %v, want exactly one user", status, users)
	}
	status, after, _ := a.do("GET", user, nil)
	if status != http.StatusOK || !reflect.DeepEqual(before, after) {
		t.Errorf("user after refused replacements = %d %v, want unchanged %v", status, after, before)
	}
}

func TestAnUnsupportedMemberPathIsRefusedAndChangesNothing(t *testing.T) {
	a := newAPI(t, Config{})
	ana, bob := a.mustUser("ana", nil), a.mustUser("bob", nil)
	group := "/Groups/" + a.mustGroup("eng", ana)
	status, before, _ := a.do("GET", group, nil)
	if status != http.StatusOK || len(asList(before["members"])) != 1 {
		t.Fatalf("initial group = %d %v", status, before)
	}
	for _, path := range []string{"members.display", "MeMbErSExtra", SchemaGroup + ":MEMBERS.value"} {
		status, body, _ := a.do("PATCH", group, patch(
			map[string]any{"op": "add", "path": "members", "value": []map[string]string{{"value": bob}}},
			map[string]any{"op": "remove", "path": path},
		))
		if status != http.StatusBadRequest || body["scimType"] != "invalidPath" {
			t.Errorf("PATCH path %q = %d %v, want 400 invalidPath", path, status, body)
		}
		status, after, _ := a.do("GET", group, nil)
		if status != http.StatusOK || !reflect.DeepEqual(before, after) {
			t.Fatalf("group after path %q = %d %v, want unchanged %v", path, status, after, before)
		}
	}
}

func TestAnEmptyMemberFilterDoesNotRemoveEveryone(t *testing.T) {
	a := newAPI(t, Config{})
	ana, bob := a.mustUser("ana", nil), a.mustUser("bob", nil)
	group := "/Groups/" + a.mustGroup("eng", ana, bob)
	status, before, _ := a.do("GET", group, nil)
	if status != http.StatusOK || len(asList(before["members"])) != 2 {
		t.Fatalf("initial group = %d %v", status, before)
	}
	for _, path := range []string{"members[]", `MeMbErS[VaLuE EQ ""]`, `members[value eq " "]`} {
		status, body, _ := a.do("PATCH", group, patch(map[string]any{"op": "remove", "path": path}))
		if status != http.StatusBadRequest || body["scimType"] != "invalidPath" {
			t.Errorf("PATCH path %q = %d %v, want 400 invalidPath", path, status, body)
		}
		status, after, _ := a.do("GET", group, nil)
		if status != http.StatusOK || !reflect.DeepEqual(before, after) {
			t.Fatalf("group after path %q = %d %v, want unchanged %v", path, status, after, before)
		}
	}
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func TestAReplaceOfAGroupSetsItsMembersAndAFailedPatchChangesNothing(t *testing.T) {
	a := newAPI(t, Config{})
	ana, bob := a.mustUser("ana", nil), a.mustUser("bob", nil)
	g := a.mustGroup("eng", ana)
	if code, _, _ := a.do("PUT", "/Groups/"+g, map[string]any{"displayName": "eng", "members": []map[string]string{{"value": bob}}}); code != 200 {
		t.Fatal(code)
	}
	_, got, _ := a.do("GET", "/Groups/"+g, nil)
	if m := asList(got["members"]); len(m) != 1 || m[0].(map[string]any)["value"] != bob {
		t.Errorf("members = %v", got["members"])
	}
	// One bad operation in a patch rolls back the good one before it.
	code, _, _ := a.do("PATCH", "/Groups/"+g, patch(
		map[string]any{"op": "replace", "path": "displayName", "value": "renamed"},
		map[string]any{"op": "add", "path": "members", "value": []map[string]string{{"value": "ghost"}}},
	))
	if code != 400 {
		t.Fatalf("code = %d", code)
	}
	if _, got, _ := a.do("GET", "/Groups/"+g, nil); got["displayName"] != "eng" {
		t.Errorf("a refused patch renamed the group to %v", got["displayName"])
	}
	if code, _, _ := a.do("DELETE", "/Groups/"+g, nil); code != 204 {
		t.Errorf("delete = %d", code)
	}
	if code, _, _ := a.do("GET", "/Groups/"+g, nil); code != 404 {
		t.Errorf("get after delete = %d", code)
	}
}

func TestListingGroupsFiltersByName(t *testing.T) {
	a := newAPI(t, Config{})
	a.mustGroup("eng-api")
	a.mustGroup("eng-web")
	a.mustGroup("ops")
	_, out, _ := a.do("GET", "/Groups?filter="+urlEscape(`displayName sw "eng-"`), nil)
	if out["totalResults"].(float64) != 2 {
		t.Errorf("found %v, want 2", out["totalResults"])
	}
	_, one, _ := a.do("GET", "/Groups?filter="+urlEscape(`displayName eq "OPS"`), nil)
	if one["totalResults"].(float64) != 1 {
		t.Errorf("a case-insensitive name filter found %v", one["totalResults"])
	}
}

func TestAReplaceThatLeavesOutActiveKeepsAPersonDeactivated(t *testing.T) {
	a := newAPI(t, Config{})
	id := a.mustUser("ana", nil)
	a.do("PATCH", "/Users/"+id, patch(map[string]any{"op": "replace", "path": "active", "value": false}))
	code, u, _ := a.do("PUT", "/Users/"+id, map[string]any{"schemas": []string{SchemaUser}, "userName": "ana", "displayName": "Ana"})
	if code != 200 || u["active"] != false {
		t.Fatalf("a PUT with no active gave %d active=%v, want the person to stay deactivated", code, u["active"])
	}
	// Saying so explicitly still switches them on.
	if _, u, _ := a.do("PUT", "/Users/"+id, map[string]any{"userName": "ana", "active": true}); u["active"] != true {
		t.Errorf("an explicit active: true = %v", u["active"])
	}
	if code, u, _ := a.do("POST", "/Users", map[string]any{"userName": "bob"}); code != 201 || u["active"] != true {
		t.Errorf("a new user = %d active=%v, want active", code, u["active"])
	}
}

// emails.value is matched against one address per person: the one marked primary, or the
// first when none is. A filter on another address finds nobody, and that is documented
// rather than left to be found out.
func TestAnEmailFilterMatchesThePrimaryAddressOrTheFirstWhenNoneIsPrimary(t *testing.T) {
	a := newAPI(t, Config{})
	a.mustUser("ana", map[string]any{"emails": []map[string]any{{"value": "work@example.com"}, {"value": "Home@Example.com", "primary": true}}})
	a.mustUser("bob", map[string]any{"emails": []map[string]any{{"value": "first@example.com"}, {"value": "second@example.com"}}})
	found := func(email string) float64 {
		_, out, _ := a.do("GET", `/Users?filter=`+urlEscape(`emails.value eq "`+email+`"`), nil)
		return out["totalResults"].(float64)
	}
	for email, want := range map[string]float64{
		"home@example.com":   1, // the primary, matched without regard to case
		"work@example.com":   0, // a second address is not matched
		"first@example.com":  1, // no primary: the first
		"second@example.com": 0,
	} {
		if got := found(email); got != want {
			t.Errorf("emails.value eq %q found %v, want %v", email, got, want)
		}
	}
}
