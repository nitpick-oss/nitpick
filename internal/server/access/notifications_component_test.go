package access

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/notify"
)

func newNotifySite(t *testing.T) *site {
	t.Helper()
	db := databasetest.One(t, append(append(server.Models(), Models()...), notify.Models()...))
	store := NewStore(db)
	disp := notify.NewDispatcher(notify.NewStore(db, nil), slog.New(slog.DiscardHandler))
	t.Cleanup(disp.Close)
	roles, err := server.NewRoleMap([]server.RoleRule{{Roles: []server.Role{RoleAdmin}, Provider: "password", User: "root"}})
	if err != nil {
		t.Fatal(err)
	}
	comp := NewComponent(store, []server.Role{RoleAdmin}, []string{"password"}, roles).WithNotifications(NotificationConfig{Dispatcher: disp})
	srv, err := server.New(server.Config{
		DB: db, Components: []server.Component{comp}, Providers: []server.Provider{passwordFakeProvider{}}, Roles: roles, Rules: store, Audit: store,
		Assets: fstest.MapFS{
			"manifest.json":         {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)},
			"app.0123456789ab.css":  {Data: []byte("x")},
			"app.0123456789ab.js":   {Data: []byte("x")},
			"theme.0123456789ab.js": {Data: []byte("x")},
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	c := ts.Client()
	c.Jar, _ = cookiejar.New(nil)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	s := &site{t: t, ts: ts, c: c, store: store}
	signInPassword(s, "root")
	return s
}

func TestATargetURLPathNeverReachesTheListTheDeliveriesOrTheAuditLog(t *testing.T) {
	s := newNotifySite(t)
	// No name under .invalid resolves, so the delivery fails with an error that names the request.
	const token = "xoxSECRETxTOKENx1234"
	code, created := s.send("POST", "/v1/admin/notifications/targets", map[string]any{
		"name": "ops", "format": "slack", "url": "https://hooks.example.invalid/services/T0AAAAAAA/" + token, "events": []string{notify.EventReviewHighRisk}})
	if code != http.StatusCreated || !strings.Contains(created, "https://hooks.example.invalid/...1234") {
		t.Fatalf("create = %d %s, want the URL masked", code, created)
	}
	var made struct {
		Target notify.Target `json:"target"`
	}
	if err := json.Unmarshal([]byte(created), &made); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/v1/admin/notifications/targets/%d", made.Target.ID)
	code, tested := s.send("POST", path+"/test", nil)
	if code != http.StatusOK || !strings.Contains(tested, `"ok":false`) || !strings.Contains(tested, `"error":`) {
		t.Fatalf("test = %d %s, want a delivery that failed and says why", code, tested)
	}
	// The form sends back the URL it was shown.
	code, updated := s.send("PUT", path, map[string]any{"name": "ops-2", "url": made.Target.URL})
	if code != http.StatusOK {
		t.Fatalf("update = %d %s", code, updated)
	}
	_, listed := s.get("/v1/admin/notifications/targets")
	_, deliveries := s.get("/v1/admin/notifications/deliveries")
	if !strings.Contains(listed, "ops-2") || !strings.Contains(deliveries, `"ok":false`) {
		t.Fatalf("listed %s, deliveries %s", listed, deliveries)
	}
	events, _, err := s.store.Events(context.Background(), EventQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	trail, failed := "", false
	for _, e := range events {
		trail += e.Target + " " + e.Detail + "\n"
		failed = failed || e.Action == "notification.test" && e.Outcome == "failed" && e.Detail != ""
	}
	if !failed {
		t.Errorf("the audit log does not say why the test failed: %s", trail)
	}
	for where, text := range map[string]string{"create": created, "test": tested, "update": updated, "list": listed, "deliveries": deliveries, "audit log": trail} {
		if strings.Contains(text, token) || strings.Contains(text, "T0AAAAAAA") {
			t.Errorf("the %s holds the path of the webhook: %s", where, text)
		}
	}
}
