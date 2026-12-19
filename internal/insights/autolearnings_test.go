package insights

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/server"
)

func TestAutoLearningsStoreEnforcesProtectedClassesRetractionAndRevocation(t *testing.T) {
	store := openStore(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	// Protected class must be rejected at the server boundary too.
	_, err := store.UpsertAutoLearnings(context.Background(), "o/r", []learnings.AutoEntry{{
		ID:       "auto_sec",
		Repo:     "o/r",
		Kind:     learnings.AutoKindException,
		Path:     "auth.go",
		Class:    "security",
		Title:    "Bad",
		Guidance: "Never allowed",
	}}, 25, 3, now)
	if err == nil {
		t.Fatal("expected error rejecting protected security class")
	}

	e1 := learnings.AutoEntry{
		ID:         learnings.AutoEntryID("o/r", learnings.AutoKindException, "gen.go", "style", ""),
		Repo:       "o/r",
		Kind:       learnings.AutoKindException,
		Path:       "gen.go",
		Class:      "style",
		Title:      "Skip recurring style findings in gen.go",
		Guidance:   "Maintainers resolved 4 style findings.",
		Provenance: learnings.AutoProvenance{Signals: 4, People: 2, PullRequests: 2},
		CreatedAt:  now,
		ExpiresAt:  now.Add(90 * 24 * time.Hour),
	}
	saved, err := store.UpsertAutoLearnings(context.Background(), "o/r", []learnings.AutoEntry{e1}, 25, 3, now)
	if err != nil || len(saved) != 1 || saved[0].Status != "active" {
		t.Fatalf("saved = %+v, err = %v", saved, err)
	}

	// Self-retraction revokes active entry for (repo, path, class).
	n, err := store.RetractAutoLearnings(context.Background(), "o/r", "gen.go", "style", "confirmed fix landed", now.Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("RetractAutoLearnings = (%d, %v), want (1, nil)", n, err)
	}

	// Active listing is now empty; includeInactive shows it as revoked.
	active, err := store.ListAutoLearnings(context.Background(), "o/r", false, now.Add(2*time.Hour))
	if err != nil || len(active) != 0 {
		t.Fatalf("active = %+v, err = %v, want empty after retraction", active, err)
	}
	all, err := store.ListAutoLearnings(context.Background(), "o/r", true, now.Add(2*time.Hour))
	if err != nil || len(all) != 1 || all[0].Status != "revoked" || all[0].RevokedBy != "auto-retract" {
		t.Fatalf("all = %+v, err = %v, want 1 revoked entry", all, err)
	}

	// Re-upserting the same ID must not silently un-revoke it.
	resaved, err := store.UpsertAutoLearnings(context.Background(), "o/r", []learnings.AutoEntry{e1}, 25, 3, now.Add(3*time.Hour))
	if err != nil || len(resaved) != 0 {
		t.Fatalf("re-upsert revived revoked entry: %+v err=%v", resaved, err)
	}

	// Server-side ceiling clamps excessive TTL and per-file cap from clients.
	var excess []learnings.AutoEntry
	for i := 0; i < learnings.DefaultMaxAutoPerFile+2; i++ {
		excess = append(excess, learnings.AutoEntry{
			ID:        learnings.AutoEntryID("o/r", learnings.AutoKindException, "cap.go", "style", string(rune('a'+i))),
			Repo:      "o/r",
			Kind:      learnings.AutoKindException,
			Path:      "cap.go",
			Class:     "style",
			Title:     "Cap test",
			Guidance:  "Capped",
			CreatedAt: now,
			ExpiresAt: now.Add(10 * 365 * 24 * time.Hour),
		})
	}
	clamped, err := store.UpsertAutoLearnings(context.Background(), "o/r", excess, 9999, 9999, now)
	if err != nil {
		t.Fatalf("clamped upsert err = %v", err)
	}
	if len(clamped) != learnings.DefaultMaxAutoPerFile {
		t.Fatalf("clamped len = %d, want server ceiling %d", len(clamped), learnings.DefaultMaxAutoPerFile)
	}
	if clamped[0].ExpiresAt.After(now.Add(365*24*time.Hour + time.Minute)) {
		t.Fatalf("expires_at = %v, exceeded 365d server ceiling", clamped[0].ExpiresAt)
	}
}

type autoLearnTestProvider struct{}

func (autoLearnTestProvider) ID() string               { return "test" }
func (autoLearnTestProvider) Label() string            { return "Test" }
func (autoLearnTestProvider) Form() server.LoginForm   { return server.FormRedirect }
func (autoLearnTestProvider) CrossSitePosts() []string { return nil }
func (autoLearnTestProvider) Mount(mux *http.ServeMux, host server.Host) {
	mux.HandleFunc("GET /auth/test/signin", func(w http.ResponseWriter, r *http.Request) {
		host.SignIn(w, r, server.Identity{
			Provider: "test",
			Subject:  r.URL.Query().Get("user"),
			Name:     r.URL.Query().Get("user"),
		}, "/ui/")
	})
}

type stubAdminRoleComponent struct{}

func (stubAdminRoleComponent) Name() string                 { return "access" }
func (stubAdminRoleComponent) Prefixes() []string           { return []string{"/v1/admin/"} }
func (stubAdminRoleComponent) Routes() []server.Route       { return nil }
func (stubAdminRoleComponent) Health(context.Context) error { return nil }
func (stubAdminRoleComponent) Roles() []server.Role         { return []server.Role{"admin"} }

func TestAutoLearningsHTTPRoleGatingAndAdminRevoke(t *testing.T) {
	store, db := openServerStore(t)
	comp := NewComponent(store, []Token{
		NewToken("writer", RoleWrite, "write-secret"),
		NewToken("reader", RoleRead, "read-secret"),
	}, nil)
	roles, err := server.NewRoleMap([]server.RoleRule{
		{Provider: "test", User: "alice", Roles: []server.Role{"admin", "insights"}},
		{Provider: "test", User: "bob", Roles: []server.Role{"insights"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	assets := fstest.MapFS{
		"manifest.json":               {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js","logo.svg":"asset.logo.0123456789ab.svg"}`)},
		"app.0123456789ab.css":        {Data: []byte("body{}")},
		"app.0123456789ab.js":         {Data: []byte("//")},
		"theme.0123456789ab.js":       {Data: []byte("//")},
		"asset.logo.0123456789ab.svg": {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
	}
	srv, err := server.New(server.Config{
		DB:         db,
		Components: []server.Component{comp, stubAdminRoleComponent{}},
		Providers:  []server.Provider{autoLearnTestProvider{}},
		Roles:      roles,
		Assets:     assets,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)

	doTLS := func(method, url, token, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), method, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// Sync with write token succeeds.
	syncBody, _ := json.Marshal(autoLearningsSyncRequest{
		Repo: "o/r",
		Entries: []learnings.AutoEntry{{
			ID:         "auto_1",
			Repo:       "o/r",
			Kind:       learnings.AutoKindConvention,
			Class:      "conventions",
			Title:      "Wrap errors with %w",
			Guidance:   "100/100 sites",
			Provenance: learnings.AutoProvenance{Conforming: 100, Total: 100, ProbeID: "go-error-wrap"},
		}},
	})
	if code, body := doTLS(http.MethodPost, ts.URL+"/v1/insights/auto-learnings", "write-secret", string(syncBody)); code != http.StatusOK {
		t.Fatalf("POST sync = %d: %s", code, body)
	}

	// Read-only token cannot revoke (403).
	if code, _ := doTLS(http.MethodPost, ts.URL+"/v1/insights/auto-learnings/auto_1/revoke", "read-secret", `{"reason":"nope"}`); code != http.StatusForbidden {
		t.Fatalf("read-only revoke = %d, want 403", code)
	}

	signInClient := func(user string) (*http.Client, string) {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Transport: ts.Client().Transport, Jar: jar}
		resp, err := client.Get(ts.URL + "/auth/test/signin?user=" + user)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		pageBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		page := string(pageBytes)
		const marker = `<meta name="nitpick-session" content="`
		i := strings.Index(page, marker)
		if i < 0 {
			t.Fatalf("missing session meta tag in %q", page)
		}
		rest := page[i+len(marker):]
		end := strings.Index(rest, `">`)
		if end < 0 {
			t.Fatalf("unterminated session meta tag in %q", page)
		}
		var me server.SessionInfo
		if err := json.Unmarshal([]byte(html.UnescapeString(rest[:end])), &me); err != nil {
			t.Fatalf("decode session meta: %v", err)
		}
		return client, me.CSRF
	}

	// Non-admin viewer session cannot revoke (403).
	bobClient, bobCSRF := signInClient("bob")
	bobReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/v1/insights/auto-learnings/auto_1/revoke", strings.NewReader(`{"reason":"nope"}`))
	bobReq.Header.Set("Origin", ts.URL)
	bobReq.Header.Set("X-CSRF-Token", bobCSRF)
	bobResp, err := bobClient.Do(bobReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = bobResp.Body.Close()
	if bobResp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer session revoke = %d, want 403", bobResp.StatusCode)
	}

	// Signed-in admin session can revoke (200).
	aliceClient, aliceCSRF := signInClient("alice")
	aliceReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/v1/insights/auto-learnings/auto_1/revoke", bytes.NewReader([]byte(`{"reason":"retired"}`)))
	aliceReq.Header.Set("Origin", ts.URL)
	aliceReq.Header.Set("X-CSRF-Token", aliceCSRF)
	aliceResp, err := aliceClient.Do(aliceReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = aliceResp.Body.Close() }()
	if aliceResp.StatusCode != http.StatusOK {
		t.Fatalf("admin revoke = %d, want 200", aliceResp.StatusCode)
	}
	var got AutoLearning
	if err := json.NewDecoder(aliceResp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "revoked" || got.RevokedBy != "alice" || got.RetractReason != "retired" {
		t.Errorf("revoked item = %+v", got)
	}
}
