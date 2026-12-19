package main

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
)

func extractFormInput(t *testing.T, body, name string) string {
	t.Helper()
	needle := `name="` + name + `" value="`
	idx := strings.Index(body, needle)
	if idx < 0 {
		t.Fatalf("input %q not found in HTML", name)
	}
	rest := body[idx+len(needle):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		t.Fatalf("unterminated value for %q", name)
	}
	return rest[:end]
}

func TestEndToEndInviteSignupLoginDeactivationAndPasswordReset(t *testing.T) {
	dir := t.TempDir()
	adminHash, err := auth.HashPassword("breakglass-admin-password")
	if err != nil {
		t.Fatal(err)
	}
	usersFile := writeFile(t, dir, "users", "breakglass:"+adminHash+"\n", 0o600)
	cfgFile := writeFile(t, dir, "server.yaml", `
public_url: https://np.example.com
components: [insights, access]
auth:
  password:
    users_file: `+usersFile+`
    database: true
roles:
  - {role: admin, provider: password, user: breakglass}
  - {role: insights, provider: password, user: breakglass}
`, 0o600)

	dbURL := databasetest.URL(t)
	o := &options{databaseURL: dbURL, config: cfgFile}
	sc, closeStore, err := assemble(context.Background(), o, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	defer closeStore()
	sc.Assets = fstest.MapFS{
		"manifest.json":         {Data: []byte(`{"app.css":"app.0123456789ab.css","app.js":"app.0123456789ab.js","theme.js":"theme.0123456789ab.js"}`)},
		"app.0123456789ab.css":  {Data: []byte("body{}")},
		"app.0123456789ab.js":   {Data: []byte("//")},
		"theme.0123456789ab.js": {Data: []byte("//")},
	}
	h, err := server.New(sc)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}

	ts := httptest.NewTLSServer(h)
	defer ts.Close()

	// Create an invite via the CLI subcommand.
	var cliOut, cliErr bytes.Buffer
	code := runInvite(context.Background(), []string{
		"-database-url", dbURL,
		"-email", "friend@example.com",
		"-role", "insights",
		"-public-url", ts.URL,
	}, &cliOut, &cliErr)
	if code != 0 {
		t.Fatalf("runInvite exited %d: %s", code, cliErr.String())
	}
	inviteURL := strings.TrimSpace(cliOut.String())
	if !strings.HasPrefix(inviteURL, ts.URL+"/auth/invite/npi_") {
		t.Fatalf("inviteURL = %q", inviteURL)
	}

	newClient := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		return &http.Client{
			Transport:     ts.Client().Transport,
			Jar:           jar,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}

	// Friend opens the invite link and creates a local password account.
	friend := newClient()

	resp, err := friend.Get(inviteURL)
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET invite = %d %s", resp.StatusCode, string(bodyBytes))
	}
	csrfTok := extractFormInput(t, string(bodyBytes), "csrf_token")

	form := url.Values{
		"username":         {"friend"},
		"password":         {"friend-secret-password-123"},
		"confirm_password": {"friend-secret-password-123"},
		"csrf_token":       {csrfTok},
	}
	req, _ := http.NewRequest(http.MethodPost, inviteURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	resp, err = friend.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/ui/" {
		t.Fatalf("POST invite = %d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Friend immediately holds the pre-assigned insights role.
	resp, err = friend.Get(ts.URL + "/v1/insights/overview")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/insights/overview as invited friend = %d, want 200", resp.StatusCode)
	}

	// Break-glass admin signs in and disables friend; friend's active session drops immediately.
	admin := newClient()

	resp, err = admin.Get(ts.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	loginPage, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	loginCSRF := extractFormInput(t, string(loginPage), "csrf_token")
	loginForm := url.Values{"username": {"breakglass"}, "password": {"breakglass-admin-password"}, "csrf_token": {loginCSRF}}
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/auth/password/login", strings.NewReader(loginForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	resp, err = admin.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin login = %d", resp.StatusCode)
	}

	resp, err = admin.Get(ts.URL + "/ui/")
	if err != nil {
		t.Fatal(err)
	}
	shellPage, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	metaStart := strings.Index(string(shellPage), `<meta name="nitpick-session" content="`)
	if metaStart < 0 {
		t.Fatalf("missing session meta tag in shell page")
	}
	metaRest := string(shellPage)[metaStart+len(`<meta name="nitpick-session" content="`):]
	metaEnd := strings.Index(metaRest, `">`)
	var sessInfo server.SessionInfo
	if err := json.Unmarshal([]byte(html.UnescapeString(metaRest[:metaEnd])), &sessInfo); err != nil {
		t.Fatal(err)
	}

	resp, err = admin.Get(ts.URL + "/v1/admin/users")
	if err != nil {
		t.Fatal(err)
	}
	usersJSON, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/admin/users = %d %s", resp.StatusCode, string(usersJSON))
	}
	var listed struct {
		Users []struct {
			ID       uint   `json:"id"`
			Username string `json:"username"`
			Source   string `json:"source"`
		} `json:"users"`
	}
	if err := json.Unmarshal(usersJSON, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Users) != 2 {
		t.Fatalf("listed users = %+v, want breakglass (file) + friend (database)", listed.Users)
	}
	var friendID uint
	for _, u := range listed.Users {
		if u.Username == "friend" {
			friendID = u.ID
		}
	}
	if friendID == 0 {
		t.Fatalf("friend user not found in %+v", listed.Users)
	}

	adminSend := func(method, path, payload string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", ts.URL)
		req.Header.Set(server.CSRFHeader, sessInfo.CSRF)
		resp, err := admin.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	friendPath := "/v1/admin/users/" + strconv.FormatUint(uint64(friendID), 10)

	// Disabling friend immediately drops their active session on the next request.
	if st, body := adminSend(http.MethodPatch, friendPath, `{"active":false}`); st != http.StatusOK {
		t.Fatalf("disable friend = %d %s", st, body)
	}
	resp, err = friend.Get(ts.URL + "/v1/insights/overview")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled friend still had access: %d, want 401", resp.StatusCode)
	}

	// Re-enable friend, issue password reset link, reset password, and confirm access returns.
	if st, body := adminSend(http.MethodPatch, friendPath, `{"active":true}`); st != http.StatusOK {
		t.Fatalf("re-enable friend = %d %s", st, body)
	}
	st, resetJSON := adminSend(http.MethodPost, friendPath+"/reset", `{}`)
	if st != http.StatusCreated {
		t.Fatalf("create reset = %d %s", st, resetJSON)
	}
	var resetResp struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(resetJSON), &resetResp); err != nil {
		t.Fatal(err)
	}
	resp, err = friend.Get(ts.URL + resetResp.Path)
	if err != nil {
		t.Fatal(err)
	}
	resetHTML, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET reset = %d", resp.StatusCode)
	}
	resetCSRF := extractFormInput(t, string(resetHTML), "csrf_token")
	resetForm := url.Values{
		"password":         {"brand-new-secret-password"},
		"confirm_password": {"brand-new-secret-password"},
		"csrf_token":       {resetCSRF},
	}
	req, _ = http.NewRequest(http.MethodPost, ts.URL+resetResp.Path, strings.NewReader(resetForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	resp, err = friend.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/ui/" {
		t.Fatalf("POST reset = %d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, err = friend.Get(ts.URL + "/v1/insights/overview")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/insights/overview after password reset = %d, want 200", resp.StatusCode)
	}
}

func TestConfigValidationRejectsInvalidPublicURLAndMail(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"relative public_url":     "public_url: /relative\n",
		"mail without public_url": "mail:\n  host: smtp.example.com\n  from: a@example.com\n",
		"mail bad tls":            "public_url: https://np.example.com\nmail:\n  host: smtp.example.com\n  from: a@example.com\n  tls: bogus\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			p := writeFile(t, dir, strings.ReplaceAll(name, " ", "_")+".yaml", content, 0o600)
			if _, err := loadConfig(p); err == nil {
				t.Fatalf("loadConfig(%s) succeeded, want error", name)
			}
		})
	}
}
