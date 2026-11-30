package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// Kind is the shape a setting's value must have.
type Kind int

const (
	// KindString is a non-empty JSON string.
	KindString Kind = iota
	// KindBool is true or false.
	KindBool
	// KindDuration is a positive Go duration in a string, such as "30m".
	KindDuration
	// KindStringList is a non-empty list of non-empty strings.
	KindStringList
	// KindURL is an absolute http or https URL with a host.
	KindURL
	// KindSecretRef holds where a secret is, so that a pasted secret is refused and
	// not stored.
	KindSecretRef
)

// Spec is one setting the server knows: its key, the shape its value has, and
// the value it takes when nothing sets it. A key without a spec cannot be written
// or named in the file, since a misspelled key that was accepted would be the
// setting quietly not set.
type Spec struct {
	Key     string
	Kind    Kind
	Default json.RawMessage // nil when the setting has no default
}

// Check reports whether raw is a value this setting may hold. Its message names
// the key and what was wrong, and never repeats the value, which for a reference
// may be a secret pasted by mistake.
func (s Spec) Check(raw json.RawMessage) error {
	if err := s.check(raw); err != nil {
		return fmt.Errorf("setting %s: %w", s.Key, err)
	}
	return nil
}

func (s Spec) check(raw json.RawMessage) error {
	switch s.Kind {
	case KindBool:
		var b bool
		if err := strictUnmarshal(raw, &b); err != nil {
			return errors.New("must be true or false")
		}
	case KindString:
		if _, err := text(raw); err != nil {
			return err
		}
	case KindDuration:
		v, err := text(raw)
		if err != nil {
			return err
		}
		if d, err := time.ParseDuration(v); err != nil || d <= 0 {
			return errors.New(`must be a positive duration such as "30m"`)
		}
	case KindStringList:
		var list []string
		if err := strictUnmarshal(raw, &list); err != nil || len(list) == 0 {
			return errors.New("must be a non-empty list of strings")
		}
		for _, v := range list {
			if v == "" {
				return errors.New("must not hold an empty string")
			}
		}
	case KindURL:
		v, err := text(raw)
		if err != nil {
			return err
		}
		if u, err := url.Parse(v); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("must be an absolute http or https URL")
		}
	case KindSecretRef:
		v, err := text(raw)
		if err != nil {
			return errNotReference
		}
		if _, err := ParseSecretRef(v); err != nil {
			return err
		}
	default:
		return fmt.Errorf("has an unknown kind %d", s.Kind)
	}
	return nil
}

// text reads a non-empty JSON string. Clearing a setting is a delete, not an
// empty value, so an empty string is a mistake and not a way to unset.
func text(raw json.RawMessage) (string, error) {
	var v string
	if err := strictUnmarshal(raw, &v); err != nil || v == "" {
		return "", errors.New("must be a non-empty string")
	}
	return v, nil
}

// strictUnmarshal refuses a null and trailing data, which encoding/json would let
// through as the zero value.
func strictUnmarshal(raw json.RawMessage, into any) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("null")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// The keys of the settings the server has today. A caller names a setting by one
// of these, so a misspelled key is a compile error and not a setting that reads as
// not set.
const (
	KeySessionIdle       = "session.idle"
	KeySessionAbsolute   = "session.absolute"
	KeyTrustForwardedFor = "auth.trust_forwarded_for"

	KeyOIDCIssuer         = "auth.oidc.issuer"
	KeyOIDCClientID       = "auth.oidc.client_id"
	KeyOIDCClientSecret   = "auth.oidc.client_secret"
	KeyOIDCRedirectURL    = "auth.oidc.redirect_url"
	KeyOIDCScopes         = "auth.oidc.scopes"
	KeyOIDCGroupsClaim    = "auth.oidc.groups_claim"
	KeyOIDCDirectoryClaim = "auth.oidc.directory_claim"
	KeyOIDCLabel          = "auth.oidc.label"
)

// Specs are the settings the server has today: the session limits, the proxy
// header switch, and the OpenID Connect provider. Later changes add the rest, each
// with the code that reads it.
func Specs() []Spec {
	return []Spec{
		{Key: KeySessionIdle, Kind: KindDuration, Default: json.RawMessage(`"30m"`)},
		{Key: KeySessionAbsolute, Kind: KindDuration, Default: json.RawMessage(`"12h"`)},
		{Key: KeyTrustForwardedFor, Kind: KindBool, Default: json.RawMessage(`false`)},
		{Key: KeyOIDCIssuer, Kind: KindURL},
		{Key: KeyOIDCClientID, Kind: KindString},
		{Key: KeyOIDCClientSecret, Kind: KindSecretRef},
		{Key: KeyOIDCRedirectURL, Kind: KindURL},
		{Key: KeyOIDCScopes, Kind: KindStringList},
		{Key: KeyOIDCGroupsClaim, Kind: KindString, Default: json.RawMessage(`"groups"`)},
		{Key: KeyOIDCDirectoryClaim, Kind: KindString},
		{Key: KeyOIDCLabel, Kind: KindString},
	}
}
