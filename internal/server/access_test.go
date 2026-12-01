package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func roleNames(id Identity) []string {
	out := make([]string, 0, len(id.Roles))
	for _, r := range id.Roles {
		out = append(out, string(r))
	}
	return out
}

func sameRoles(t *testing.T, got Identity, want ...string) {
	t.Helper()
	g := roleNames(got)
	if len(g) != len(want) {
		t.Fatalf("roles = %v, want %v", g, want)
	}
	for i := range want {
		if g[i] != want[i] {
			t.Fatalf("roles = %v, want %v", g, want)
		}
	}
}

func TestADenyRuleBeatsEveryGrantOfTheSameRole(t *testing.T) {
	m := newRoles(t,
		RoleRule{Roles: []Role{"admin", "read"}, Provider: "oidc", Group: "staff"},
		RoleRule{Roles: []Role{"admin"}, Provider: "oidc", User: "mallory", Deny: true},
	)
	sameRoles(t, m.Grant(Identity{Provider: "oidc", Subject: "mallory", Groups: []string{"staff"}}), "read")
	sameRoles(t, m.Grant(Identity{Provider: "oidc", Subject: "alice", Groups: []string{"staff"}}), "admin", "read")
}

func TestADenyRuleAlsoRemovesTheRoleAHierarchyWouldAdd(t *testing.T) {
	m, err := newRoles(t,
		RoleRule{Roles: []Role{"admin"}, Provider: "oidc", Group: "ops"},
		RoleRule{Roles: []Role{"read"}, Provider: "oidc", User: "dana", Deny: true},
	).WithHierarchy(map[Role][]Role{"admin": {"write"}, "write": {"read"}})
	if err != nil {
		t.Fatal(err)
	}
	sameRoles(t, m.Grant(Identity{Provider: "oidc", Subject: "dana", Groups: []string{"ops"}}), "admin", "write")
	sameRoles(t, m.Grant(Identity{Provider: "oidc", Subject: "erin", Groups: []string{"ops"}}), "admin", "read", "write")
}

func TestADenyOfARoleAlsoRemovesTheRolesThatRoleIncludes(t *testing.T) {
	m, err := newRoles(t,
		RoleRule{Roles: []Role{"owner"}, Provider: "oidc", Group: "eng"},
		RoleRule{Roles: []Role{"owner"}, Provider: "oidc", User: "mallory", Deny: true},
	).WithHierarchy(map[Role][]Role{"owner": {"admin", "write"}, "admin": {"read"}})
	if err != nil {
		t.Fatal(err)
	}
	sameRoles(t, m.Grant(Identity{Provider: "oidc", Subject: "mallory", Groups: []string{"eng"}}))
	sameRoles(t, m.Grant(Identity{Provider: "oidc", Subject: "erin", Groups: []string{"eng"}}), "admin", "owner", "read", "write")
	// A role granted on its own is also removed when a role that includes it is denied:
	// deny wins.
	m2, _ := newRoles(t,
		RoleRule{Roles: []Role{"read"}, Provider: "oidc", Group: "eng"},
		RoleRule{Roles: []Role{"admin"}, Provider: "oidc", User: "mallory", Deny: true},
	).WithHierarchy(map[Role][]Role{"admin": {"read"}})
	sameRoles(t, m2.Grant(Identity{Provider: "oidc", Subject: "mallory", Groups: []string{"eng"}}))
}

func TestARoleHierarchyConfersTheRolesBelowItToAnyDepth(t *testing.T) {
	m, err := newRoles(t, RoleRule{Roles: []Role{"owner"}, Provider: "p", User: "u"}).
		WithHierarchy(map[Role][]Role{"owner": {"admin"}, "admin": {"write"}, "write": {"read"}})
	if err != nil {
		t.Fatal(err)
	}
	sameRoles(t, m.Grant(Identity{Provider: "p", Subject: "u"}), "admin", "owner", "read", "write")
	sameRoles(t, m.Grant(Identity{Provider: "p", Subject: "other"}))
}

func TestARoleHierarchyWithACycleIsRefusedAndNamesIt(t *testing.T) {
	_, err := newRoles(t).WithHierarchy(map[Role][]Role{"a": {"b"}, "b": {"c"}, "c": {"a"}})
	if err == nil || !contains(err.Error(), "a -> b -> c -> a") {
		t.Fatalf("err = %v, want the cycle named", err)
	}
	if _, err := newRoles(t).WithHierarchy(map[Role][]Role{"a": {"a"}}); err == nil {
		t.Fatal("a role that includes itself was accepted")
	}
}

func TestAHierarchyNamingARoleNoComponentDeclaresIsRefused(t *testing.T) {
	m, err := newRoles(t).WithHierarchy(map[Role][]Role{"admin": {"reed"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Check([]Role{"admin", "read"}); err == nil || !contains(err.Error(), `"reed"`) {
		t.Fatalf("err = %v, want the typo named", err)
	}
}

func TestAGroupSelectorMatchesByGlobAndOnlyWithALiteralPart(t *testing.T) {
	m := newRoles(t, RoleRule{Roles: []Role{"read"}, Provider: "oidc", Group: "eng-*"})
	for group, want := range map[string]bool{
		"eng-platform": true, "eng-": true, "eng": false, "xeng-a": false, "ENG-a": false, "": false,
	} {
		got := len(m.Grant(Identity{Provider: "oidc", Subject: "u", Groups: []string{group}}).Roles) == 1
		if got != want {
			t.Errorf("group %q matched = %v, want %v", group, got, want)
		}
	}
	for _, bad := range []string{"*", "**", "?*", "*?"} {
		if _, err := NewRoleMap([]RoleRule{{Roles: []Role{"read"}, Provider: "oidc", Group: bad}}); err == nil {
			t.Errorf("group %q matches every group and was accepted", bad)
		}
	}
	if globMatch("a?c", "ac") || !globMatch("a?c", "abc") || globMatch("a?c", "a/c") {
		t.Error("glob matching of ? is wrong")
	}
}

func TestAGroupGlobDoesNotReachAnotherProvider(t *testing.T) {
	m := newRoles(t, RoleRule{Roles: []Role{"read"}, Provider: "oidc", Group: "eng-*"})
	sameRoles(t, m.Grant(Identity{Provider: "saml", Subject: "u", Groups: []string{"eng-a"}}))
}

// A directory the test controls.
type fakeDirectory struct {
	mu      sync.Mutex
	entries map[string]DirectoryEntry
	err     error
}

func (d *fakeDirectory) Lookup(_ context.Context, provider, subject string) (DirectoryEntry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return DirectoryEntry{}, d.err
	}
	e, ok := d.entries[provider+":"+subject]
	if !ok {
		return DirectoryEntry{Governed: true}, nil
	}
	return e, nil
}

func (d *fakeDirectory) set(provider, subject string, e DirectoryEntry) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries == nil {
		d.entries = map[string]DirectoryEntry{}
	}
	e.Governed = true
	d.entries[provider+":"+subject] = e
}

func withDirectory(t *testing.T, dir Directory, audit Auditor) *env {
	t.Helper()
	return newEnv(t, Config{
		Components: []Component{&stubComponent{name: "stub"}},
		Providers:  []Provider{fakeProvider{id: "fake"}},
		Roles:      newRoles(t, RoleRule{Roles: []Role{"admin"}, Provider: "fake", Group: "ops"}),
		Assets:     builtAssets(),
		Directory:  dir,
		Audit:      audit,
	})
}

func TestAPersonTheDirectoryDoesNotListCannotSignIn(t *testing.T) {
	e := withDirectory(t, &fakeDirectory{}, nil)
	_, page := e.do("GET", "/auth/login", nil, nil)
	token := between(t, page, `name="csrf_token" value="`, `"`)
	resp, _ := e.do("POST", "/auth/fake/login", map[string][]string{"username": {"stranger"}, "groups": {"ops"}, "csrf_token": {token}, "next": {"/ui/"}}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an unprovisioned person got %d, want 403", resp.StatusCode)
	}
	if e.cookie(SessionCookie) != nil {
		t.Error("a session was started for a person the directory does not list")
	}
}

func TestADeactivatedPersonCannotSignIn(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: false})
	e := withDirectory(t, dir, nil)
	_, page := e.do("GET", "/auth/login", nil, nil)
	token := between(t, page, `name="csrf_token" value="`, `"`)
	resp, _ := e.do("POST", "/auth/fake/login", map[string][]string{"username": {"ana"}, "groups": {"ops"}, "csrf_token": {token}, "next": {"/ui/"}}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a deactivated person got %d, want 403", resp.StatusCode)
	}
}

func TestDeactivatingAPersonEndsTheirOpenSessionAtOnce(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true})
	e := withDirectory(t, dir, nil)
	e.signIn("ana", "ops")
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("before deactivation: %d", resp.StatusCode)
	}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: false})
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after deactivation: %d, want 401", resp.StatusCode)
	}
	// Switching them back on does not bring the old session back: it was ended.
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true})
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after reactivation the old session worked: %d", resp.StatusCode)
	}
}

func TestASessionBegunUnderAnEarlierGenerationIsRefusedAndOneBegunUnderTheCurrentIsNot(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true, Generation: 4})
	e := withDirectory(t, dir, nil)
	e.signIn("ana", "ops")
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("a session under the current generation: %d, want 200", resp.StatusCode)
	}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true, Generation: 5})
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a session under an earlier generation: %d, want 401", resp.StatusCode)
	}
	e.signIn("ana", "ops")
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("a session begun after the revocation: %d, want 200", resp.StatusCode)
	}
}

func TestARevocationDoesNotDependOnTheClockOfTheServerThatSawIt(t *testing.T) {
	// A server whose clock runs an hour ahead or behind must reach the same answer,
	// because the answer is a count.
	for _, skew := range []time.Duration{-time.Hour, 0, time.Hour} {
		dir := &fakeDirectory{}
		dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true, Generation: 1})
		e := withDirectory(t, dir, nil)
		e.srv.state = e.srv.state.WithClock(func() time.Time { return time.Now().Add(skew) })
		e.signIn("ana", "ops")
		dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true, Generation: 2})
		if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("clock skew %v: a revoked session = %d, want 401", skew, resp.StatusCode)
		}
	}
}

func TestDirectoryGroupsAreAddedToTheGroupsTheProviderReported(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true, Groups: []string{"ops"}})
	e := withDirectory(t, dir, nil)
	e.signIn("ana") // the provider reported no group at all
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("a directory group did not grant its role: %d", resp.StatusCode)
	}
}

func TestRemovingADirectoryGroupTakesTheRoleAwayOnTheNextRequest(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true, Groups: []string{"ops"}})
	e := withDirectory(t, dir, nil)
	e.signIn("ana")
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true})
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a role outlived the group that gave it: %d, want 403", resp.StatusCode)
	}
}

func TestADirectoryThatCannotBeReadSignsEveryoneOutAndNoOneIn(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true})
	e := withDirectory(t, dir, nil)
	e.signIn("ana", "ops")
	dir.mu.Lock()
	dir.err = errors.New("the directory is down")
	dir.mu.Unlock()
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an open session with the directory down: %d, want 401", resp.StatusCode)
	}
	_, page := e.do("GET", "/auth/login", nil, nil)
	token := between(t, page, `name="csrf_token" value="`, `"`)
	resp, _ := e.do("POST", "/auth/fake/login", map[string][]string{"username": {"ana"}, "groups": {"ops"}, "csrf_token": {token}, "next": {"/ui/"}}, nil)
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatal("a sign-in succeeded with the directory down")
	}
}

type recordingAudit struct {
	mu     sync.Mutex
	events []AuditEvent
}

func (a *recordingAudit) Record(_ context.Context, e AuditEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

func (a *recordingAudit) actions() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, e := range a.events {
		out = append(out, e.Action+":"+e.Outcome)
	}
	return out
}

func TestSignInSignOutAndARefusedSessionAreAudited(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true})
	audit := &recordingAudit{}
	e := withDirectory(t, dir, audit)
	e.signIn("ana", "ops")
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: false})
	e.do("GET", "/v1/stub/secret", nil, nil)
	got := audit.actions()
	want := []string{"sign_in:ok", "session:denied"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("audit = %v, want %v", got, want)
	}
	if actor := audit.events[0].Actor; actor != "fake:ana" {
		t.Errorf("actor = %q, want fake:ana", actor)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestTheDirectoryIsAskedByTheDirectoryKeyWhenTheProviderGivesOne(t *testing.T) {
	var asked []string
	var mu sync.Mutex
	dir := directoryFunc(func(_ context.Context, provider, subject string) (DirectoryEntry, error) {
		mu.Lock()
		asked = append(asked, subject)
		mu.Unlock()
		return DirectoryEntry{Governed: true, Known: true, Active: true}, nil
	})
	a := &access{roles: newRoles(t), directory: dir}
	if _, err := a.resolve(context.Background(), Identity{Provider: "oidc", Subject: "https://idp#abc", DirectoryKey: "ana@example.com"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.resolve(context.Background(), Identity{Provider: "oidc", Subject: "plain"}, true); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || asked[0] != "ana@example.com" || asked[1] != "plain" {
		t.Errorf("the directory was asked %v, want the key and then the subject", asked)
	}
}

type directoryFunc func(ctx context.Context, provider, subject string) (DirectoryEntry, error)

func (f directoryFunc) Lookup(ctx context.Context, provider, subject string) (DirectoryEntry, error) {
	return f(ctx, provider, subject)
}

func TestAStarStopsAtASlashAndADoubleStarDoesNot(t *testing.T) {
	for _, tc := range []struct {
		pattern, group string
		want           bool
	}{
		{"acme/*", "acme/platform", true},
		{"acme/*", "acme/platform/sub", false},
		{"acme/*", "acme/", true},
		{"acme/*/admins", "acme/teamA/admins", true},
		{"acme/*/admins", "acme/teamA/x/admins", false},
		{"acme/**", "acme/teamA/x/admins", true},
		{"acme/**/admins", "acme/teamA/x/admins", true},
		{"acme/**/admins", "acme/admins", false},
		{"**", "anything/at/all", true},
		{"eng-*", "eng-platform", true},
		{"eng-*", "eng-platform/sub", false},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXbY", false},
		{"?", "/", false},
		{"", "", true},
		{"", "x", false},
	} {
		if got := globMatch(tc.pattern, tc.group); got != tc.want {
			t.Errorf("globMatch(%q, %q) = %v, want %v", tc.pattern, tc.group, got, tc.want)
		}
	}
}

func TestMatchingManyWildcardsAgainstALongNameDoesNotTakeExponentialTime(t *testing.T) {
	pattern := strings.Repeat("*a", 40) + "b"
	name := strings.Repeat("a", 250)
	done := make(chan bool, 1)
	go func() { done <- globMatch(pattern, name) }()
	select {
	case got := <-done:
		if got {
			t.Error("the pattern matched")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("matching did not finish in two seconds")
	}
}

func TestAWildcardOnTheOAuth2ProviderIsRefusedBecauseAnyoneCanRegisterAMatchingName(t *testing.T) {
	if _, err := NewRoleMap([]RoleRule{{Roles: []Role{"read"}, Provider: "oauth2", Group: "acme*"}}); err == nil {
		t.Fatal("acme* on oauth2 was accepted, and matches an organisation named acme-evil")
	}
	if _, err := NewRoleMap([]RoleRule{{Roles: []Role{"read"}, Provider: "oauth2", Group: "acme/platform"}}); err != nil {
		t.Errorf("an exact oauth2 group was refused: %v", err)
	}
	if _, err := NewRoleMap([]RoleRule{{Roles: []Role{"read"}, Provider: "oidc", Group: "acme*"}}); err != nil {
		t.Errorf("a wildcard on a corporate provider was refused: %v", err)
	}
}

// refusingProvider refuses every sign-in through the server, as a provider does when
// its identity provider says no.
type refusingProvider struct{}

func (refusingProvider) ID() string               { return "refuser" }
func (refusingProvider) Label() string            { return "Refuser" }
func (refusingProvider) Form() LoginForm          { return FormRedirect }
func (refusingProvider) CrossSitePosts() []string { return nil }
func (refusingProvider) Mount(mux *http.ServeMux, host Host) {
	mux.HandleFunc("GET /auth/refuser/callback", func(w http.ResponseWriter, r *http.Request) {
		host.LoginFailed(w, r, http.StatusUnauthorized, "no")
	})
}

func TestRefusedSignInsAreAuditedWithoutNamingAnAccountAndAreThrottledWithACount(t *testing.T) {
	audit := &recordingAudit{}
	e := newEnv(t, Config{Providers: []Provider{refusingProvider{}}, Assets: builtAssets(), Audit: audit})
	for i := 0; i < 25; i++ {
		e.do("GET", "/auth/refuser/callback?code=guess"+strings.Repeat("x", i), nil, nil)
	}
	audit.mu.Lock()
	n := len(audit.events)
	first := audit.events[0]
	audit.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d audit entries for 25 refused sign-ins in a row, want 1", n)
	}
	if first.Action != "sign_in" || first.Outcome != "denied" || !strings.Contains(first.Detail, "refuser") || first.Actor != "" {
		t.Errorf("entry = %+v, want a denied sign_in naming the provider and no account", first)
	}
	// After the interval the next one is recorded and says how many it stands for.
	e.srv.throttleMu.Lock()
	e.srv.throttle["signin-failed"].last = time.Now().Add(-time.Minute)
	e.srv.throttleMu.Unlock()
	e.do("GET", "/auth/refuser/callback?code=again", nil, nil)
	audit.mu.Lock()
	defer audit.mu.Unlock()
	if len(audit.events) != 2 || !strings.Contains(audit.events[1].Detail, "24 more") {
		t.Errorf("second entry = %+v, want it to count the 24 it stands for", audit.events)
	}
}

func TestAnAccessCheckThatCannotBeReadIsAuditedOnceAMinuteAndNotOnceARequest(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true})
	audit := &recordingAudit{}
	e := withDirectory(t, dir, audit)
	e.signIn("ana", "ops")
	dir.mu.Lock()
	dir.err = errors.New("down")
	dir.mu.Unlock()
	for i := 0; i < 10; i++ {
		e.do("GET", "/v1/stub/secret", nil, nil)
	}
	n := 0
	audit.mu.Lock()
	for _, ev := range audit.events {
		if ev.Action == "access" && ev.Outcome == "error" {
			n++
		}
	}
	audit.mu.Unlock()
	if n != 1 {
		t.Errorf("%d access-error entries for 10 requests, want 1", n)
	}
}

func TestAGroupTheProviderReportsIsIgnoredWhenTheDirectoryIsTheAuthority(t *testing.T) {
	// The provider says ana is in "ops", and a stranger may have registered that name. The
	// directory says she is in "eng". Only the directory's word counts.
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true, Groups: []string{"eng"}, ReplaceGroups: true})
	e := newEnv(t, Config{
		Components: []Component{&stubComponent{name: "stub"}}, Providers: []Provider{fakeProvider{id: "fake"}},
		Roles:  newRoles(t, RoleRule{Roles: []Role{"admin"}, Provider: "fake", Group: "ops"}),
		Assets: builtAssets(), Directory: dir,
	})
	e.signIn("ana", "ops")
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a provider group granted a role although the directory is the authority: %d, want 403", resp.StatusCode)
	}
	// And when the two are joined, it does grant.
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: true, Groups: []string{"eng"}})
	if resp, _ := e.do("GET", "/v1/stub/secret", nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("joined groups: %d, want 200", resp.StatusCode)
	}
}

func TestAnUnlistedPersonLetInOnTheProvidersWordHasNoneOfTheProvidersGroupsWhenTheDirectoryOwnsGroups(t *testing.T) {
	// SCIM never listed ana, and is set to let her in. The provider says she is in "admins",
	// which a stranger may have registered.
	dir := directoryFunc(func(_ context.Context, _, _ string) (DirectoryEntry, error) {
		return DirectoryEntry{Governed: true, Provisional: true, Active: true, ReplaceGroups: true}, nil
	})
	a := &access{roles: newRoles(t, RoleRule{Roles: []Role{"admin"}, Provider: "oidc", Group: "admins"}), directory: dir}
	res, err := a.resolve(context.Background(), Identity{Provider: "oidc", Subject: "ana", Groups: []string{"admins"}}, true)
	if err != nil || res.Denial != denyNone {
		t.Fatalf("an unlisted person who may be let in: %v %v", res.Denial, err)
	}
	if res.Identity.Has("admin") || len(res.Identity.Groups) != 0 {
		t.Errorf("roles %v groups %v: a group the provider reported reached the rules", res.Identity.Roles, res.Identity.Groups)
	}
	// Without ReplaceGroups the provider's groups count, as the operator chose.
	dir2 := directoryFunc(func(_ context.Context, _, _ string) (DirectoryEntry, error) {
		return DirectoryEntry{Governed: true, Provisional: true, Active: true}, nil
	})
	b := &access{roles: a.roles, directory: dir2}
	res, _ = b.resolve(context.Background(), Identity{Provider: "oidc", Subject: "ana", Groups: []string{"admins"}}, true)
	if !res.Identity.Has("admin") {
		t.Errorf("with the provider's groups allowed, roles = %v", res.Identity.Roles)
	}
	// And a governed person who is neither listed nor provisional is still refused.
	dir3 := directoryFunc(func(_ context.Context, _, _ string) (DirectoryEntry, error) {
		return DirectoryEntry{Governed: true}, nil
	})
	if res, _ := (&access{roles: a.roles, directory: dir3}).resolve(context.Background(), Identity{Provider: "oidc", Subject: "x"}, true); res.Denial != denyNotProvision {
		t.Errorf("an unlisted person with no provisional entry: %v, want a refusal", res.Denial)
	}
}

// A person the directory refuses has one audit entry, the one that names who it was and
// why. A second, generic one would double the count and spend the budget that caps how
// many failed sign-ins the trail takes in ten seconds.
func TestAPersonTheDirectoryRefusesIsAuditedOnceByNameAndDoesNotUseTheFailureBudget(t *testing.T) {
	dir := &fakeDirectory{}
	dir.set("fake", "ana", DirectoryEntry{Known: true, Active: false})
	audit := &recordingAudit{}
	e := withDirectory(t, dir, audit)
	_, page := e.do("GET", "/auth/login", nil, nil)
	token := between(t, page, `name="csrf_token" value="`, `"`)
	resp, _ := e.do("POST", "/auth/fake/login", map[string][]string{"username": {"ana"}, "groups": {"ops"}, "csrf_token": {token}, "next": {"/ui/"}}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a deactivated person got %d, want 403", resp.StatusCode)
	}
	if got := audit.actions(); len(got) != 1 || got[0] != "sign_in:denied" {
		t.Fatalf("audit = %v, want one sign_in:denied", got)
	}
	if actor := audit.events[0].Actor; actor != "fake:ana" {
		t.Errorf("the entry names %q, want fake:ana", actor)
	}

	// Rule 10: a refusal by the provider, which names no one, is still audited, so the
	// single entry above is the directory's and not "nothing is audited".
	_, page = e.do("GET", "/auth/login", nil, nil)
	token = between(t, page, `name="csrf_token" value="`, `"`)
	e.do("POST", "/auth/fake/login", map[string][]string{"username": {""}, "groups": {""}, "csrf_token": {token}, "next": {"/ui/"}}, nil)
	if got := audit.actions(); len(got) != 2 {
		t.Errorf("a failed sign-in at the provider added %d entries, want 1: %v", len(got)-1, got)
	}
}

// Rules given to GrantWith, such as bindings read from the database, are checked as the
// map's own were when it was built. A binding written through the API was already
// checked; one written around it must not grant what the checks exist to refuse.
func TestAGrantGivenToGrantWithThatFailsValidationGrantsNothing(t *testing.T) {
	m := newRoles(t)
	person := Identity{Provider: "fake", Subject: "ana", Groups: []string{"anything", "acme-evil"}}
	for name, rule := range map[string]RoleRule{
		"a group of only wildcards":      {Roles: []Role{"read"}, Provider: "fake", Group: "*"},
		"both selectors":                 {Roles: []Role{"read"}, Provider: "fake", User: "ana", Group: "nobody"},
		"no provider":                    {Roles: []Role{"read"}, Group: "anything"},
		"a wildcard on the oauth2 group": {Roles: []Role{"read"}, Provider: "oauth2", Group: "acme*"},
		"no role at all":                 {Provider: "fake", Group: "anything"},
	} {
		who := person
		if rule.Provider == "oauth2" {
			who.Provider = "oauth2"
		}
		if got := m.GrantWith(who, []RoleRule{rule}); len(got.Roles) != 0 {
			t.Errorf("%s: an invalid grant gave %v", name, got.Roles)
		}
	}
	// Rule 10: a valid grant of the same shape does grant, so the refusals above are the
	// validation's and not a GrantWith that grants nothing.
	valid := []RoleRule{{Roles: []Role{"read"}, Provider: "fake", Group: "anything"}}
	if got := m.GrantWith(person, valid); !got.Has("read") {
		t.Errorf("a valid grant gave %v, want read", got.Roles)
	}
}

// A deny that would fail validation is still applied: what makes it invalid (a group of
// only wildcards, both selectors) makes it match more people, never fewer, so skipping
// it would let a role through that someone meant to take away.
func TestADenyGivenToGrantWithThatFailsValidationIsStillApplied(t *testing.T) {
	m := newRoles(t, RoleRule{Roles: []Role{"read"}, Provider: "fake", Group: "staff"})
	person := Identity{Provider: "fake", Subject: "ana", Groups: []string{"staff"}}
	if !m.GrantWith(person, nil).Has("read") {
		t.Fatal("the map's own rule did not grant")
	}
	for name, deny := range map[string]RoleRule{
		"a group of only wildcards": {Roles: []Role{"read"}, Provider: "fake", Group: "*", Deny: true},
		"both selectors":            {Roles: []Role{"read"}, Provider: "fake", User: "ana", Group: "nobody", Deny: true},
	} {
		if got := m.GrantWith(person, []RoleRule{deny}); got.Has("read") {
			t.Errorf("%s: the deny was skipped and the role stayed: %v", name, got.Roles)
		}
	}
}
