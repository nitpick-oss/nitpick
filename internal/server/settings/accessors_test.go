package settings

import (
	"encoding/json"
	"testing"
	"time"
)

// The accessors read what Resolve decided. A setting nothing sets is reported as
// not set, and is never a zero value that a caller could take for a choice.
func TestTheAccessorsReadEachKindAndReportASettingNothingSets(t *testing.T) {
	r, err := Resolve(Specs(), testPolicy,
		map[string]json.RawMessage{
			"auth.oidc.issuer":         raw(`"https://idp.example.com"`),
			"auth.oidc.scopes":         raw(`["openid","groups"]`),
			"auth.oidc.client_secret":  raw(`"file:/run/s"`),
			"auth.trust_forwarded_for": raw(`true`),
		},
		map[string]Stored{"session.idle": {Raw: raw(`"45m"`)}})
	if err != nil {
		t.Fatal(err)
	}

	if v, ok := r.String(KeyOIDCIssuer); !ok || v != "https://idp.example.com" {
		t.Errorf("String = %q, %v", v, ok)
	}
	if v, ok := r.Strings(KeyOIDCScopes); !ok || len(v) != 2 || v[1] != "groups" {
		t.Errorf("Strings = %v, %v", v, ok)
	}
	if v, ok := r.Bool(KeyTrustForwardedFor); !ok || !v {
		t.Errorf("Bool = %v, %v", v, ok)
	}
	if v, ok := r.Duration(KeySessionIdle); !ok || v != 45*time.Minute {
		t.Errorf("Duration from the database = %v, %v", v, ok)
	}
	if v, ok := r.Duration(KeySessionAbsolute); !ok || v != 12*time.Hour {
		t.Errorf("Duration from the default = %v, %v", v, ok)
	}
	if ref, ok := r.Secret(KeyOIDCClientSecret); !ok || ref.String() != "file:/run/s" {
		t.Errorf("Secret = %v, %v", ref, ok)
	}

	// Rule 10: unset is told apart from set to a zero.
	if v, ok := r.String(KeyOIDCClientID); ok {
		t.Errorf("an unset string reads as set: %q", v)
	}
	if _, ok := r.Strings(KeyOIDCScopes + "x"); ok {
		t.Error("a key no spec knows reads as set")
	}
}

// A caller that asks for the wrong kind gets nothing and not a misread value.
func TestAnAccessorOfTheWrongKindReportsNotSet(t *testing.T) {
	r, err := Resolve(Specs(), testPolicy, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := r.Bool(KeySessionIdle); ok {
		t.Errorf("a duration read as a bool: %v", v)
	}
	if v, ok := r.String(KeyTrustForwardedFor); ok {
		t.Errorf("a bool read as a string: %q", v)
	}
	if v, ok := r.Duration(KeyOIDCLabel); ok {
		t.Errorf("an unset string read as a duration: %v", v)
	}
}

func TestSourceNamesWhereEachSettingCameFrom(t *testing.T) {
	r, _ := Resolve(Specs(), testPolicy,
		map[string]json.RawMessage{"auth.oidc.label": raw(`"SSO"`)},
		map[string]Stored{"auth.oidc.client_id": {Raw: raw(`"c"`)}})
	for key, want := range map[string]Source{
		KeyOIDCLabel: SourceFile, KeyOIDCClientID: SourceDatabase,
		KeySessionIdle: SourceDefault, KeyOIDCIssuer: SourceNone, "no.such.key": SourceNone,
	} {
		if got := r.Source(key); got != want {
			t.Errorf("Source(%s) = %q, want %q", key, got, want)
		}
	}
}

func TestAnySetReportsWhetherAnyKeyOfAGroupHasAValueFromFileOrDatabase(t *testing.T) {
	none, _ := Resolve(Specs(), testPolicy, nil, nil)
	if none.AnySet("auth.oidc.") {
		t.Error("defaults alone count as configuring the group: groups_claim has a default")
	}
	db, _ := Resolve(Specs(), testPolicy, nil, map[string]Stored{"auth.oidc.label": {Raw: raw(`"x"`)}})
	if !db.AnySet("auth.oidc.") || db.AnySet("session.") {
		t.Error("a database value did not count for its own group, or counted for another")
	}
	file, _ := Resolve(Specs(), testPolicy, map[string]json.RawMessage{"auth.oidc.label": raw(`"x"`)}, nil)
	if !file.AnySet("auth.oidc.") {
		t.Error("a file value did not count")
	}
}
