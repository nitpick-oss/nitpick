package access

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type madeToken struct {
	Token  Token  `json:"token"`
	Secret string `json:"secret"`
}

func TestAPersonWithoutTheAdminRoleCannotListMakeOrRevokeTokens(t *testing.T) {
	s := newSite(t)
	staff := s.another()
	staff.signIn("ana", "staff")
	if code, _ := staff.get("/v1/admin/tokens"); code != http.StatusForbidden {
		t.Errorf("listing as staff = %d, want 403", code)
	}
	if code, _ := staff.send("POST", "/v1/admin/tokens", map[string]any{"component": "insights", "name": "x", "role": "write"}); code != http.StatusForbidden {
		t.Errorf("making one as staff = %d, want 403", code)
	}
	if code, _ := staff.send("DELETE", "/v1/admin/tokens/1", nil); code != http.StatusForbidden {
		t.Errorf("revoking as staff = %d, want 403", code)
	}
	if ts, _ := s.store.Tokens(bg); len(ts) != 0 {
		t.Errorf("a refused request made a token: %+v", ts)
	}
}

func TestAnAdministratorMakesATokenSeesItsSecretOnceAndTheServerAcceptsItAtOnce(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	code, body := s.send("POST", "/v1/admin/tokens", map[string]any{"component": "insights", "name": "github-ci", "role": "write", "expires_in_days": 90})
	if code != http.StatusCreated {
		t.Fatalf("make = %d %s", code, body)
	}
	var made madeToken
	if err := json.Unmarshal([]byte(body), &made); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(made.Secret, SecretPrefix) || made.Token.Name != "github-ci" || made.Token.Role != "write" || made.Token.ExpiresAt == nil || made.Token.CreatedBy != "fake:root" {
		t.Errorf("made = %+v", made)
	}

	// The secret is in the answer to the request that made the token and in no other.
	_, list := s.get("/v1/admin/tokens")
	if strings.Contains(list, made.Secret) || strings.Contains(list, hashOf(made.Secret)) {
		t.Errorf("the listing holds the secret or its hash: %s", list)
	}
	if !strings.Contains(list, `"hint":"`+made.Token.Hint+`"`) {
		t.Errorf("the listing does not show the hint: %s", list)
	}
	if got, ok, err := s.store.LookupToken(bg, "insights", sha256.Sum256([]byte(made.Secret))); !ok || err != nil || got.Role != "write" {
		t.Errorf("the new token is not found: %+v %v %v", got, ok, err)
	}
}

func TestTheAnswerThatHoldsASecretIsNotStoredByAnyCache(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	req, _ := http.NewRequest("POST", s.ts.URL+"/v1/admin/tokens", strings.NewReader(`{"component":"insights","name":"c","role":"read"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", s.ts.URL)
	req.Header.Set("X-CSRF-Token", s.csrf)
	resp, err := s.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("make = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestMakingAndRevokingATokenIsInTheAuditTrailWithoutTheSecret(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	_, body := s.send("POST", "/v1/admin/tokens", map[string]any{"component": "insights", "name": "ci", "role": "write"})
	var made madeToken
	_ = json.Unmarshal([]byte(body), &made)
	if code, _ := s.send("DELETE", "/v1/admin/tokens/"+itoa(made.Token.ID), nil); code != http.StatusNoContent {
		t.Fatalf("revoke = %d", code)
	}
	if code, _ := s.send("POST", "/v1/admin/tokens", map[string]any{"component": "insights", "name": "bad", "role": "nope"}); code != http.StatusBadRequest {
		t.Fatalf("a bad role = %d, want 400", code)
	}
	_, trail := s.get("/v1/admin/audit?limit=50")
	for _, want := range []string{`"token.create"`, `"token.revoke"`, `insights:ci (write) ...` + made.Token.Hint, `"outcome":"denied"`, `"actor":"fake:root"`} {
		if !strings.Contains(trail, want) {
			t.Errorf("the audit trail lacks %s: %s", want, trail)
		}
	}
	if strings.Contains(trail, made.Secret) || strings.Contains(trail, hashOf(made.Secret)) {
		t.Errorf("the audit trail holds the secret or its hash: %s", trail)
	}
}

func TestARevokedTokenStopsWorkingOnTheNextRequestAndAMissingOneIsNotFound(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	_, body := s.send("POST", "/v1/admin/tokens", map[string]any{"component": "insights", "name": "ci", "role": "write"})
	var made madeToken
	_ = json.Unmarshal([]byte(body), &made)
	if code, _ := s.send("DELETE", "/v1/admin/tokens/"+itoa(made.Token.ID), nil); code != http.StatusNoContent {
		t.Fatalf("revoke = %d", code)
	}
	if _, ok, err := s.store.LookupToken(bg, "insights", sha256.Sum256([]byte(made.Secret))); ok || err != nil {
		t.Errorf("after revoking = %v, %v, want not found and no error", ok, err)
	}
	if code, _ := s.send("DELETE", "/v1/admin/tokens/"+itoa(made.Token.ID), nil); code != http.StatusNotFound {
		t.Errorf("revoking twice = %d, want 404", code)
	}
	if code, _ := s.send("DELETE", "/v1/admin/tokens/x", nil); code != http.StatusBadRequest {
		t.Errorf("a bad id = %d, want 400", code)
	}
}

func TestTheOptionsListTheRolesATokenMayHoldForEachComponent(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	_, body := s.get("/v1/admin/options")
	var got struct {
		TokenRoles map[string][]string `json:"token_roles"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if roles := got.TokenRoles["insights"]; len(roles) != 2 || roles[0] != "write" || roles[1] != "read" {
		t.Errorf("token_roles = %+v, want insights write and read", got.TokenRoles)
	}
	// Every choice offered is one the create route accepts.
	for component, roles := range got.TokenRoles {
		for _, role := range roles {
			if code, body := s.send("POST", "/v1/admin/tokens", map[string]any{"component": component, "name": component + "-" + role, "role": role}); code != http.StatusCreated {
				t.Errorf("the offered %s role %q was refused: %d %s", component, role, code, body)
			}
		}
	}
}

func TestATokenRequestWithAnUnknownFieldIsRefused(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	if code, _ := s.send("POST", "/v1/admin/tokens", map[string]any{"component": "insights", "name": "ci", "role": "write", "secret": "mine"}); code != http.StatusBadRequest {
		t.Errorf("a request that names its own secret = %d, want 400", code)
	}
	if ts, _ := s.store.Tokens(bg); len(ts) != 0 {
		t.Errorf("a refused request made a token: %+v", ts)
	}
}

func TestTheAdminAPICannotNameAnOwnerForATokenItMakes(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	code, body := s.send("POST", "/v1/admin/tokens", map[string]any{"component": "insights", "name": "borrowed", "role": "write", "owner": "oidc:ceo"})
	if code != http.StatusBadRequest {
		t.Fatalf("a body naming an owner = %d %s, want 400: spending another person's cap is not for an administrator to choose", code, body)
	}
	_, made := s.send("POST", "/v1/admin/tokens", map[string]any{"component": "insights", "name": "plain", "role": "write"})
	var m madeToken
	if err := json.Unmarshal([]byte(made), &m); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.store.LookupToken(bg, "insights", sha256.Sum256([]byte(m.Secret)))
	if !ok || err != nil || got.Owner != "token:plain" {
		t.Errorf("lookup = %+v %v %v, want the owner token:plain", got, ok, err)
	}
}
