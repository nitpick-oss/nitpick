package device

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/state"
)

var bg = context.Background()

func models() []any { return append(access.Models(), server.Models()...) }

// approverRole is what the tests' server names as allowed to approve.
const approverRole server.Role = "insights"

// A provider that signs in whoever it is told, with the groups it is told.
type fakeProvider struct{}

func (fakeProvider) ID() string               { return "fake" }
func (fakeProvider) Label() string            { return "Fake" }
func (fakeProvider) Form() server.LoginForm   { return server.FormCredentials }
func (fakeProvider) CrossSitePosts() []string { return nil }
func (fakeProvider) Mount(mux *http.ServeMux, host server.Host) {
	mux.HandleFunc("POST /auth/fake/login", func(w http.ResponseWriter, r *http.Request) {
		secret, ok := host.CSRF().PreSessionSecret(r)
		if !ok || host.CSRF().Token(secret) != r.PostFormValue(server.CSRFFormField) {
			http.Error(w, "csrf", http.StatusForbidden)
			return
		}
		host.SignIn(w, r, server.Identity{Provider: "fake", Subject: r.PostFormValue("username"), Groups: strings.Fields(r.PostFormValue("groups"))}, "/ui/")
	})
}

// brokenMinter makes the first n tokens and then fails, to see a half-made sign-in.
type brokenMinter struct {
	*access.Store
	left atomic.Int32
}

func (b *brokenMinter) CreateToken(ctx context.Context, req access.NewTokenRequest, by string) (access.Token, string, error) {
	if b.left.Add(-1) < 0 {
		return access.Token{}, "", errors.New("the database went away")
	}
	return b.Store.CreateToken(ctx, req, by)
}

type site struct {
	t     *testing.T
	ts    *httptest.Server
	c     *http.Client // the anonymous client: no cookies, as the command line has none
	store *access.Store
	st    *state.Store
	comp  *Component
}

type person struct {
	s    *site
	c    *http.Client
	csrf string
}

type siteOptions struct {
	clock  func() time.Time
	minter func(*access.Store) Minter
	grants []Grant
	days   int

	investigation Investigation
	log           *slog.Logger
	audit         server.Auditor
	directory     server.Directory
	trust         bool
}

func newSite(t *testing.T, db *database.DB, o siteOptions) *site {
	t.Helper()
	store := access.NewStore(db)
	store.AllowTokens(map[string][]string{"insights": {"write", "read"}, "notary": {"authoritative", "provisional", "read"}})
	st := state.New(db)
	if o.clock != nil {
		st = st.WithClock(o.clock)
	}
	if o.grants == nil {
		o.grants = []Grant{{Component: "insights", Role: "write"}, {Component: "notary", Role: "provisional"}}
	}
	var mint Minter = store
	if o.minter != nil {
		mint = o.minter(store)
	}
	var audit server.Auditor = store
	if o.audit != nil {
		audit = o.audit
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if o.log != nil {
		log = o.log
	}
	comp, err := NewComponent(st, mint, audit, Options{Approver: approverRole, Grants: o.grants, TokenDays: o.days, Investigation: o.investigation,
		Directory: o.directory, TrustForwardedFor: o.trust}, log)
	if err != nil {
		t.Fatal(err)
	}
	roles, err := server.NewRoleMap([]server.RoleRule{{Roles: []server.Role{approverRole}, Provider: "fake", Group: "staff"}})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Config{
		DB: db, Components: []server.Component{comp}, Providers: []server.Provider{fakeProvider{}}, Roles: roles,
		Rules: store, Audit: store, Directory: o.directory,
		Assets: fstest.MapFS{"manifest.json": {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)}, "app.0123456789ab.css": {Data: []byte("x")}, "app.0123456789ab.js": {Data: []byte("x")}, "theme.0123456789ab.js": {Data: []byte("x")}},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	anon := &http.Client{Transport: ts.Client().Transport}
	return &site{t: t, ts: ts, c: anon, store: store, st: st, comp: comp}
}

// browser is a new person at a browser of their own, not yet signed in.
func (s *site) browser() *person {
	jar, _ := cookiejar.New(nil)
	return &person{s: s, c: &http.Client{Transport: s.ts.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func between(t *testing.T, s, a, b string) string {
	t.Helper()
	i := strings.Index(s, a)
	if i < 0 {
		t.Fatalf("%q not found", a)
	}
	i += len(a)
	j := strings.Index(s[i:], b)
	if j < 0 {
		t.Fatalf("%q not found after %q", b, a)
	}
	return s[i : i+j]
}

func (p *person) get(path string) (int, string) {
	p.s.t.Helper()
	resp, err := p.c.Get(p.s.ts.URL + path)
	if err != nil {
		p.s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (p *person) signIn(user string, groups ...string) *person {
	p.s.t.Helper()
	_, page := p.get("/auth/login")
	token := between(p.s.t, page, `name="csrf_token" value="`, `"`)
	resp, err := p.c.PostForm(p.s.ts.URL+"/auth/fake/login", url.Values{"username": {user}, "groups": {strings.Join(groups, " ")}, "csrf_token": {token}})
	if err != nil {
		p.s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		p.s.t.Fatalf("sign-in answered %d", resp.StatusCode)
	}
	_, shell := p.get("/ui/")
	raw := between(p.s.t, shell, `<meta name="nitpick-session" content="`, `">`)
	var info server.SessionInfo
	if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &info); err != nil {
		p.s.t.Fatal(err)
	}
	p.csrf = info.CSRF
	return p
}

func (p *person) post(path string, body any, withCSRF bool) (int, string) {
	p.s.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", p.s.ts.URL+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", p.s.ts.URL)
	if withCSRF {
		req.Header.Set(server.CSRFHeader, p.csrf)
	}
	resp, err := p.c.Do(req)
	if err != nil {
		p.s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// anon sends a request with no session, as the command line does.
func (s *site) anon(path string, body any) (int, string) {
	s.t.Helper()
	b, _ := json.Marshal(body)
	resp, err := s.c.Post(s.ts.URL+path, "application/json", bytes.NewReader(b))
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

type started struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	Path       string `json:"verification_path"`
	ExpiresIn  int    `json:"expires_in"`
	Interval   int    `json:"interval"`
}

func (s *site) start(client, host string) started {
	s.t.Helper()
	code, body := s.anon("/v1/device/code", map[string]string{"client_name": client, "hostname": host})
	if code != http.StatusOK {
		s.t.Fatalf("start = %d %s", code, body)
	}
	var out started
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

type polled struct {
	Error  string `json:"error"`
	Tokens []struct {
		Component string     `json:"component"`
		Role      string     `json:"role"`
		Name      string     `json:"name"`
		Secret    string     `json:"secret"`
		ExpiresAt *time.Time `json:"expires_at"`
	} `json:"tokens"`
	ApprovedBy string `json:"approved_by"`
}

func (s *site) poll(device string) (int, polled) {
	s.t.Helper()
	code, body := s.anon("/v1/device/token", map[string]string{"device_code": device})
	var out polled
	_ = json.Unmarshal([]byte(body), &out)
	return code, out
}

func (s *site) approve(p *person, user string, yes bool) (int, string) {
	s.t.Helper()
	return p.post("/v1/device/decision", map[string]any{"user_code": user, "approve": yes}, true)
}

func eachSite(t *testing.T, o siteOptions, fn func(t *databasetest.Sub, s *site)) {
	t.Helper()
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		fn(t, newSite(t.T, t.DB, o))
	})
}

func TestAPersonApprovesAndTheCommandLineReceivesItsTokensOnceAndTheyWork(t *testing.T) {
	eachSite(t, siteOptions{days: 30}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "laptop-01")
		if got.Interval != PollSeconds || got.ExpiresIn != int(CodeTTL.Seconds()) || got.Path != ApprovalPath || !strings.HasPrefix(got.DeviceCode, "npd_") {
			t.Fatalf("start = %+v", got)
		}
		if len(got.UserCode) != userLen+1 || got.UserCode[4] != '-' {
			t.Fatalf("user code %q is not XXXX-XXXX", got.UserCode)
		}
		if code, p := s.poll(got.DeviceCode); code != http.StatusBadRequest || p.Error != "authorization_pending" {
			t.Fatalf("before approval: %d %+v", code, p)
		}

		ana := s.browser().signIn("ana", "staff")
		if code, body := s.approve(ana, strings.ToLower(got.UserCode), true); code != http.StatusOK {
			t.Fatalf("approve = %d %s", code, body)
		}
		// Approving made no token: nothing is stored that could be read before the
		// command line asks.
		if toks, _ := s.store.Tokens(bg); len(toks) != 0 {
			t.Fatalf("approving made tokens: %+v", toks)
		}

		code, p := s.poll(got.DeviceCode)
		if code != http.StatusOK || len(p.Tokens) != 2 || p.ApprovedBy != "fake:ana" {
			t.Fatalf("after approval: %d %+v", code, p)
		}
		for _, tok := range p.Tokens {
			if !strings.HasPrefix(tok.Secret, access.SecretPrefix) || tok.ExpiresAt == nil {
				t.Errorf("token %+v", tok)
			}
			if d := time.Until(*tok.ExpiresAt); d < 29*24*time.Hour || d > 31*24*time.Hour {
				t.Errorf("%s token lasts %v, want about 30 days", tok.Component, d)
			}
			// The server accepts what it handed out, with the role it named.
			m, ok, err := s.store.LookupToken(bg, tok.Component, sha256.Sum256([]byte(tok.Secret)))
			if err != nil || !ok || m.Role != tok.Role {
				t.Errorf("%s token is not accepted: %+v %v %v", tok.Component, m, ok, err)
			}
		}
		roles := map[string]string{}
		for _, tok := range p.Tokens {
			roles[tok.Component] = tok.Role
		}
		if roles["insights"] != "write" || roles["notary"] != "provisional" {
			t.Errorf("roles = %v, want insights write and notary provisional and nothing wider", roles)
		}
		// They are the tokens the Tokens page lists, attributed to the approver.
		listed, _ := s.store.Tokens(bg)
		if len(listed) != 2 || listed[0].CreatedBy != "fake:ana" || !strings.Contains(listed[0].Name, "laptop-01") {
			t.Errorf("listed = %+v", listed)
		}

		// One redemption: the grant is gone, so a second poll gets nothing.
		if code, again := s.poll(got.DeviceCode); code != http.StatusBadRequest || again.Error != "expired_token" || len(again.Tokens) != 0 {
			t.Errorf("second redemption: %d %+v", code, again)
		}
		if toks, _ := s.store.Tokens(bg); len(toks) != 2 {
			t.Errorf("a second poll made tokens: %d in all", len(toks))
		}
	})
}

func TestOnlyOneOfManyConcurrentPollsRedeemsAnApprovedGrant(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "laptop-01")
		s.approve(s.browser().signIn("ana", "staff"), got.UserCode, true)

		var wg sync.WaitGroup
		var won atomic.Int32
		for range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if code, p := s.poll(got.DeviceCode); code == http.StatusOK && len(p.Tokens) == 2 {
					won.Add(1)
				}
			}()
		}
		wg.Wait()
		if won.Load() != 1 {
			t.Fatalf("%d polls redeemed the grant, want exactly 1", won.Load())
		}
		if toks, _ := s.store.Tokens(bg); len(toks) != 2 {
			t.Fatalf("%d tokens exist after a race for one grant, want 2", len(toks))
		}
	})
}

func TestADeniedSignInGetsAccessDeniedAndNoToken(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "laptop-01")
		if code, body := s.approve(s.browser().signIn("ana", "staff"), got.UserCode, false); code != http.StatusOK {
			t.Fatalf("deny = %d %s", code, body)
		}
		if code, p := s.poll(got.DeviceCode); code != http.StatusBadRequest || p.Error != "access_denied" {
			t.Fatalf("poll after deny: %d %+v", code, p)
		}
		if toks, _ := s.store.Tokens(bg); len(toks) != 0 {
			t.Fatalf("a denied sign-in made tokens: %+v", toks)
		}
		// A denial is final: the code cannot then be approved.
		if code, p := s.poll(got.DeviceCode); p.Error != "expired_token" {
			t.Errorf("a second poll after denial: %d %+v", code, p)
		}
	})
}

func TestApprovingNeedsASessionTheRoleAndACSRFToken(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "laptop-01")

		if code, _ := s.anon("/v1/device/decision", map[string]any{"user_code": got.UserCode, "approve": true}); code != http.StatusUnauthorized {
			t.Errorf("approving with no session = %d, want 401", code)
		}
		bob := s.browser().signIn("bob") // signed in, but not in the approving group
		if code, _ := s.approve(bob, got.UserCode, true); code != http.StatusForbidden {
			t.Errorf("approving without the role = %d, want 403", code)
		}
		if code, _ := bob.get("/v1/device/pending?user_code=" + got.UserCode); code != http.StatusForbidden {
			t.Errorf("looking up without the role = %d, want 403", code)
		}
		ana := s.browser().signIn("ana", "staff")
		if code, _ := ana.post("/v1/device/decision", map[string]any{"user_code": got.UserCode, "approve": true}, false); code != http.StatusForbidden {
			t.Errorf("approving with no CSRF token = %d, want 403", code)
		}
		// None of those moved the grant.
		if code, p := s.poll(got.DeviceCode); p.Error != "authorization_pending" {
			t.Errorf("after refused approvals: %d %+v", code, p)
		}
	})
}

func TestAnApproverIsShownWhoIsAskingAndWhatTheyWouldGet(t *testing.T) {
	eachSite(t, siteOptions{days: 45}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "laptop-01")
		code, body := s.browser().signIn("ana", "staff").get("/v1/device/pending?user_code=" + url.QueryEscape(strings.ToLower(strings.ReplaceAll(got.UserCode, "-", " "))))
		if code != http.StatusOK {
			t.Fatalf("lookup = %d %s", code, body)
		}
		var v struct {
			UserCode   string  `json:"user_code"`
			ClientName string  `json:"client_name"`
			Hostname   string  `json:"hostname"`
			Grants     []Grant `json:"grants"`
			TokenDays  int     `json:"token_days"`
		}
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		if v.ClientName != "nitpick login" || v.Hostname != "laptop-01" || v.UserCode != got.UserCode || v.TokenDays != 45 || len(v.Grants) != 2 {
			t.Errorf("lookup = %+v", v)
		}
		if strings.Contains(body, got.DeviceCode) {
			t.Errorf("the lookup leaks the device code: %s", body)
		}
	})
}

func TestPollingBeforeTheIntervalIsToldToSlowDownAndTheIntervalGrows(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "h")
		if _, p := s.poll(got.DeviceCode); p.Error != "authorization_pending" {
			t.Fatalf("first poll = %+v", p)
		}
		if _, p := s.poll(got.DeviceCode); p.Error != "slow_down" {
			t.Fatalf("an immediate second poll = %+v, want slow_down", p)
		}
		g := mustGrant(t.T, s, got.DeviceCode)
		if g.Interval != PollSeconds+PollSeconds {
			t.Errorf("interval = %d, want it grown by %d", g.Interval, PollSeconds)
		}
	})
}

func mustGrant(t *testing.T, s *site, device string) grant {
	t.Helper()
	e, ok, err := s.st.Get(bg, state.Key(codeKind, device))
	if err != nil || !ok {
		t.Fatalf("no grant: %v %v", ok, err)
	}
	g, ok := decodeGrant(&e)
	if !ok {
		t.Fatal("grant unreadable")
	}
	return g
}

func TestAnUnknownOrMalformedDeviceCodeIsRefusedWithoutSayingWhichIsWhich(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		for name, body := range map[string]any{
			"unknown":    map[string]string{"device_code": "npd_" + strings.Repeat("A", 43)},
			"no prefix":  map[string]string{"device_code": "x"},
			"empty":      map[string]string{},
			"extra keys": map[string]any{"device_code": "npd_x", "admin": true},
		} {
			code, raw := s.anon("/v1/device/token", body)
			var p polled
			_ = json.Unmarshal([]byte(raw), &p)
			want := "invalid_request"
			if name == "unknown" {
				want = "expired_token"
			}
			if code != http.StatusBadRequest || p.Error != want {
				t.Errorf("%s: %d %q, want 400 %q", name, code, p.Error, want)
			}
		}
	})
}

func TestAnExpiredGrantCannotBeApprovedOrRedeemed(t *testing.T) {
	var offset atomic.Int64
	clock := func() time.Time { return time.Now().UTC().Add(time.Duration(offset.Load())) }
	eachSite(t, siteOptions{clock: clock}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "h")
		ana := s.browser().signIn("ana", "staff")
		offset.Store(int64(CodeTTL + time.Minute))
		if code, _ := s.approve(ana, got.UserCode, true); code != http.StatusNotFound {
			t.Errorf("approving an expired code = %d, want 404", code)
		}
		if code, p := s.poll(got.DeviceCode); p.Error != "expired_token" {
			t.Errorf("polling an expired grant: %d %+v", code, p)
		}
		offset.Store(0)
	})
}

func TestAStalledMintLeavesNoHalfMadeSignInAndTheNextPollRetries(t *testing.T) {
	var broken *brokenMinter
	eachSite(t, siteOptions{minter: func(st *access.Store) Minter {
		broken = &brokenMinter{Store: st}
		return broken
	}}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "h")
		s.approve(s.browser().signIn("ana", "staff"), got.UserCode, true)

		broken.left.Store(1) // the first token is made, the second fails
		if code, p := s.poll(got.DeviceCode); code != http.StatusInternalServerError || p.Error != "server_error" || len(p.Tokens) != 0 {
			t.Fatalf("a failed mint: %d %+v", code, p)
		}
		if toks, _ := s.store.Tokens(bg); len(toks) != 0 {
			t.Fatalf("a failed sign-in left %d token(s) behind: %+v", len(toks), toks)
		}
		broken.left.Store(10)
		code, p := s.poll(got.DeviceCode)
		if code != http.StatusOK || len(p.Tokens) != 2 {
			t.Fatalf("the retry: %d %+v", code, p)
		}
	})
}

func TestWrongCodesLockTheApproverOutEvenForARightCode(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "h")
		ana := s.browser().signIn("ana", "staff")
		for i := range 5 {
			if code, _ := s.approve(ana, "BBBB-BBBB", true); code != http.StatusNotFound {
				t.Fatalf("guess %d = %d, want 404", i, code)
			}
		}
		if code, _ := s.approve(ana, got.UserCode, true); code != http.StatusTooManyRequests {
			t.Fatalf("the right code after five wrong ones = %d, want 429", code)
		}
		// Another person is not locked by ana's guesses.
		if code, _ := s.approve(s.browser().signIn("cy", "staff"), got.UserCode, true); code != http.StatusOK {
			t.Errorf("a different approver = %d, want 200", code)
		}
	})
}

func TestTheServerKeepsNoSecretBeforeDuringOrAfterASignIn(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "h")
		s.approve(s.browser().signIn("ana", "staff"), got.UserCode, true)
		_, p := s.poll(got.DeviceCode)
		if len(p.Tokens) != 2 {
			t.Fatalf("poll = %+v", p)
		}
		events, _, err := s.store.Events(bg, access.EventQuery{Limit: 100})
		if err != nil || len(events) == 0 {
			t.Fatalf("audit = %d events, %v", len(events), err)
		}
		seen := map[string]bool{}
		for _, e := range events {
			seen[e.Action] = true
			text := e.Actor + e.Action + e.Target + e.Detail
			for _, tok := range p.Tokens {
				if strings.Contains(text, tok.Secret) || strings.Contains(text, tok.Secret[len(access.SecretPrefix):]) {
					t.Errorf("event %s carries a secret: %s", e.Action, text)
				}
			}
			if strings.Contains(text, got.DeviceCode) {
				t.Errorf("event %s carries the device code", e.Action)
			}
		}
		for _, want := range []string{"device.request", "device.approve", "device.redeem"} {
			if !seen[want] {
				t.Errorf("no %s event in %v", want, seen)
			}
		}
		// What is left in the shared state is nothing of this sign-in.
		if n, _ := s.st.Count(bg, codeKind+":"); n != 0 {
			t.Errorf("%d grants remain after redemption", n)
		}
		if n, _ := s.st.Count(bg, userKind+":"); n != 0 {
			t.Errorf("%d user codes remain after redemption", n)
		}
	})
}

func TestNoMoreThanMaxPendingSignInsAreKept(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		exp := s.st.Now().Add(time.Hour)
		for i := range MaxPending {
			key := state.Key(codeKind, "filler"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+time.Duration(i).String())
			if err := s.st.Put(bg, key, state.Entry{Value: []byte(`{}`), Expires: exp}); err != nil {
				t.Fatal(err)
			}
		}
		code, body := s.anon("/v1/device/code", map[string]string{})
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "temporarily_unavailable") {
			t.Fatalf("start over the cap = %d %s", code, body)
		}
	})
}

func TestWhatAClientSaysAboutItselfIsShownCleanAndShort(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		got := s.start("<script>alert(1)</script>\nnitpick", "lap\x00top`"+strings.Repeat("z", 200))
		g := mustGrant(t.T, s, got.DeviceCode)
		for _, field := range []string{g.ClientName, g.Hostname} {
			if strings.ContainsAny(field, "<>`\"\n\x00") || len(field) > 60 {
				t.Errorf("%q was kept as it was sent", field)
			}
		}
		if code, _ := s.anon("/v1/device/code", map[string]any{"client_name": "x", "admin": true}); code != http.StatusBadRequest {
			t.Errorf("an unknown field was accepted: %d", code)
		}
		if g2 := mustGrant(t.T, s, s.start("", "").DeviceCode); g2.ClientName != "nitpick" {
			t.Errorf("an empty client name became %q", g2.ClientName)
		}
	})
}

func TestUserCodesAreReadAsTypedAndNeverSpellAWord(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"bcdf-ghjk", "BCDFGHJK"}, {" bcdf ghjk ", "BCDFGHJK"}, {"BCDFGHJK", "BCDFGHJK"}} {
		if got, ok := normalize(c.in); !ok || got != c.want {
			t.Errorf("normalize(%q) = %q %v, want %q", c.in, got, ok, c.want)
		}
	}
	for _, in := range []string{"", "BCDF-GHJ", "BCDF-GHJKL", "AEIO-UAEI", "0123-4567", "BCDF-GHJ!"} {
		if _, ok := normalize(in); ok {
			t.Errorf("normalize(%q) was accepted", in)
		}
	}
	seen := map[string]bool{}
	for range 200 {
		c, err := newUserCode()
		if err != nil || len(c) != userLen || strings.ContainsAny(c, "AEIOU01") {
			t.Fatalf("code %q, %v", c, err)
		}
		seen[c] = true
	}
	if len(seen) < 190 {
		t.Errorf("200 codes gave %d distinct: the generator is not random", len(seen))
	}
}

func TestAServerThatCouldApproveNoOneOrMakeNoTokenWillNotStart(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		st, store := state.New(t.DB), access.NewStore(t.DB)
		ok := Options{Approver: approverRole, Grants: []Grant{{Component: "insights", Role: "write"}}}
		for name, mutate := range map[string]func(*Options){
			"no approver": func(o *Options) { o.Approver = "" },
			"no grants":   func(o *Options) { o.Grants = nil },
			"negative":    func(o *Options) { o.TokenDays = -1 },
			"too long":    func(o *Options) { o.TokenDays = access.MaxExpiryDays + 1 },
		} {
			o := ok
			mutate(&o)
			if _, err := NewComponent(st, store, store, o, nil); err == nil {
				t.Errorf("%s was accepted", name)
			}
		}
		if _, err := NewComponent(st, store, store, ok, nil); err != nil {
			t.Errorf("a valid set of options was refused: %v", err)
		}
	})
}

func TestADecisionIsFinalSoADeniedCodeCannotThenBeApproved(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "h")
		ana := s.browser().signIn("ana", "staff")
		if code, _ := s.approve(ana, got.UserCode, false); code != http.StatusOK {
			t.Fatalf("deny = %d", code)
		}
		if code, body := s.approve(ana, got.UserCode, true); code != http.StatusConflict || !strings.Contains(body, "already_decided") {
			t.Errorf("approving a denied code = %d %s, want 409 already_decided", code, body)
		}
		if code, p := s.poll(got.DeviceCode); p.Error != "access_denied" {
			t.Errorf("the denial was reversed: %d %+v", code, p)
		}
		if toks, _ := s.store.Tokens(bg); len(toks) != 0 {
			t.Errorf("tokens exist after a denial: %+v", toks)
		}
	})
}

func TestMalformedAndUnknownCodesBothCountTowardTheLockout(t *testing.T) {
	for name, guess := range map[string]string{"malformed": "not-a-code", "unknown": "BBBB-BBBB"} {
		t.Run(name, func(t *testing.T) {
			eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
				got := s.start("nitpick login", "h")
				ana := s.browser().signIn("ana", "staff")
				for i := range 5 {
					if code, _ := s.approve(ana, guess, true); code != http.StatusNotFound {
						t.Fatalf("guess %d = %d, want 404", i, code)
					}
				}
				if code, _ := s.approve(ana, got.UserCode, true); code != http.StatusTooManyRequests {
					t.Errorf("after five %s guesses the right code = %d, want 429", name, code)
				}
				// The lookup counts too, so a person cannot probe codes there instead.
				other := s.browser().signIn("dee", "staff")
				for range 5 {
					other.get("/v1/device/pending?user_code=" + url.QueryEscape(guess))
				}
				if code, _ := other.get("/v1/device/pending?user_code=" + url.QueryEscape(got.UserCode)); code != http.StatusTooManyRequests {
					t.Errorf("after five %s lookups the right code = %d, want 429", name, code)
				}
			})
		})
	}
}

// stateKeyForDevice is the key a grant is kept under, for a test that removes one.
func stateKeyForDevice(deviceCode string) string { return state.Key(codeKind, deviceCode) }
