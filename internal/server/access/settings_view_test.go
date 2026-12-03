package access

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/server/settings"
)

// resolvedWith settles the real specs against a file, so the test sees what the
// server would hold rather than a hand-built value.
func resolvedWith(t *testing.T, file map[string]json.RawMessage) settings.Resolved {
	t.Helper()
	r, err := settings.Resolve(settings.Specs(), settings.DefaultPolicy(), file, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type settingsAnswer struct {
	Settings []struct {
		Key    string          `json:"key"`
		Kind   string          `json:"kind"`
		Source string          `json:"source"`
		Set    bool            `json:"set"`
		Secret bool            `json:"secret"`
		Value  json.RawMessage `json:"value"`
	} `json:"settings"`
	UnknownStored []string `json:"unknown_stored"`
}

func TestAnAdministratorSeesEachSettingAndASecretReferenceOnlyAsSet(t *testing.T) {
	ref := `"file:/run/secrets/nitpick/oidc-client-secret"`
	r := resolvedWith(t, map[string]json.RawMessage{
		settings.KeyOIDCClientID:     json.RawMessage(`"abc"`),
		settings.KeyOIDCClientSecret: json.RawMessage(ref),
	})
	s := newSiteWith(t, &r)
	s.signIn("root", "root")
	code, body := s.get("/v1/admin/settings")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, body)
	}
	if strings.Contains(body, "oidc-client-secret") || strings.Contains(body, "/run/secrets") {
		t.Errorf("the listing shows where the secret lives: %s", body)
	}
	var got settingsAnswer
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Settings) != len(settings.Specs()) {
		t.Errorf("listed %d settings, the server knows %d", len(got.Settings), len(settings.Specs()))
	}
	by := map[string]int{}
	for i, v := range got.Settings {
		by[v.Key] = i
	}
	secret := got.Settings[by[settings.KeyOIDCClientSecret]]
	if !secret.Set || !secret.Secret || secret.Value != nil || secret.Source != "file" {
		t.Errorf("secret = %+v, want set, secret, no value, from the file", secret)
	}
	id := got.Settings[by[settings.KeyOIDCClientID]]
	if string(id.Value) != `"abc"` || id.Source != "file" {
		t.Errorf("client id = %+v", id)
	}
	idle := got.Settings[by[settings.KeySessionIdle]]
	if string(idle.Value) != `"30m"` || idle.Source != "default" {
		t.Errorf("session idle = %+v, want the default 30m", idle)
	}
	unset := got.Settings[by[settings.KeyOIDCIssuer]]
	if unset.Set || unset.Value != nil || unset.Source != "" {
		t.Errorf("an unset setting with no default = %+v, want not set", unset)
	}
	if got.UnknownStored == nil {
		t.Errorf("unknown_stored is null, a page maps over it")
	}
}

func TestAPersonWithoutTheAdminRoleCannotListTheSettings(t *testing.T) {
	r := resolvedWith(t, nil)
	s := newSiteWith(t, &r)
	staff := s.another()
	staff.signIn("ana", "staff")
	if code, body := staff.get("/v1/admin/settings"); code != http.StatusForbidden || strings.Contains(body, "session.idle") {
		t.Errorf("listing as staff = %d %s, want 403 and no settings", code, body)
	}
}

func TestAServerStartedWithoutSettingsAnswersNotFoundAndNotAnEmptyList(t *testing.T) {
	s := newSite(t)
	s.signIn("root", "root")
	if code, body := s.get("/v1/admin/settings"); code != http.StatusNotFound || strings.Contains(body, `"settings"`) {
		t.Errorf("no settings = %d %s, want 404", code, body)
	}
}

func TestASettingTheFileHidesIsFlaggedAndTheHiddenDatabaseValueIsNotSent(t *testing.T) {
	r, err := settings.Resolve(settings.Specs(), settings.DefaultPolicy(),
		map[string]json.RawMessage{settings.KeyOIDCLabel: json.RawMessage(`"From the file"`)},
		map[string]settings.Stored{
			settings.KeyOIDCLabel:       {Raw: json.RawMessage(`"Hidden in the database"`), UpdatedBy: "oidc:alice"},
			settings.KeyOIDCGroupsClaim: {Raw: json.RawMessage(`"roles"`), UpdatedBy: "oidc:bob"},
		})
	if err != nil {
		t.Fatal(err)
	}
	s := newSiteWith(t, &r)
	s.signIn("root", "root")
	_, body := s.get("/v1/admin/settings")
	if strings.Contains(body, "Hidden in the database") {
		t.Errorf("the listing sends the value the file hides: %s", body)
	}
	var got struct {
		Settings []struct {
			Key        string `json:"key"`
			Source     string `json:"source"`
			Overridden bool   `json:"overridden"`
			UpdatedBy  string `json:"updated_by"`
		} `json:"settings"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	for _, v := range got.Settings {
		switch v.Key {
		case settings.KeyOIDCLabel:
			if !v.Overridden || v.Source != "file" {
				t.Errorf("label = %+v, want from the file and flagged as hiding a database value", v)
			}
		case settings.KeyOIDCGroupsClaim:
			if v.Overridden || v.Source != "database" || v.UpdatedBy != "oidc:bob" {
				t.Errorf("groups claim = %+v, want from the database by oidc:bob and not flagged", v)
			}
		}
	}
}
