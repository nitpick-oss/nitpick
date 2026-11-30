package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/settings"
)

// fileSettings is what the file says, as settings. A key the file leaves out is
// left out of the map: an unset setting must not read as set to its zero, since
// that would let the file override the database with a value nobody wrote.
func (c *fileConfig) fileSettings() (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	set := func(key string, v any) {
		// A string, a bool or a list of strings always encodes.
		b, _ := json.Marshal(v)
		out[key] = b
	}
	if c.Session.Idle != 0 {
		set(settings.KeySessionIdle, c.Session.Idle.String())
	}
	if c.Session.Absolute != 0 {
		set(settings.KeySessionAbsolute, c.Session.Absolute.String())
	}
	if c.Auth.TrustForwardedFor != nil {
		set(settings.KeyTrustForwardedFor, *c.Auth.TrustForwardedFor)
	}
	if o := c.Auth.OIDC; o != nil {
		for key, v := range map[string]string{
			settings.KeyOIDCIssuer: o.Issuer, settings.KeyOIDCClientID: o.ClientID, settings.KeyOIDCRedirectURL: o.RedirectURL,
			settings.KeyOIDCGroupsClaim: o.GroupsClaim, settings.KeyOIDCDirectoryClaim: o.DirectoryClaim, settings.KeyOIDCLabel: o.Label,
		} {
			if v != "" {
				set(key, v)
			}
		}
		if len(o.Scopes) > 0 {
			set(settings.KeyOIDCScopes, o.Scopes)
		}
		if o.ClientSecretFile != "" {
			// A relative path worked from where the server runs, and the reference
			// form wants an absolute one. A path that cannot be made absolute is
			// left as written and refused with the rest.
			p := o.ClientSecretFile
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
			set(settings.KeyOIDCClientSecret, "file:"+p)
		}
	}
	return out, nil
}

// resolveSettings reads the settings in the database and settles each against the
// file. What is hidden or unknown is logged by setting name and never by value: a
// value may be a reference to a secret.
func resolveSettings(ctx context.Context, db *database.DB, cfg *fileConfig, pol settings.Policy, log *slog.Logger) (settings.Resolved, error) {
	fromFile, err := cfg.fileSettings()
	if err != nil {
		return settings.Resolved{}, err
	}
	stored, err := settings.New(db, settings.Specs(), pol).All(ctx)
	if err != nil {
		return settings.Resolved{}, err
	}
	r, err := settings.Resolve(settings.Specs(), pol, fromFile, stored)
	if err != nil {
		return settings.Resolved{}, err
	}
	keys := make([]string, 0, len(r.Values))
	for k := range r.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if r.Values[k].Overridden != nil {
			log.Warn("the configuration file overrides a different value set in the database", "setting", k)
		}
	}
	if len(r.UnknownStored) > 0 {
		log.Warn("the database holds settings this server does not know and ignores; a newer server may have written them", "settings", r.UnknownStored)
	}
	return r, nil
}

// sessionConfig is the session limits in force. Both settings have defaults, so
// both are always set.
func sessionConfig(r settings.Resolved) server.SessionConfig {
	idle, _ := r.Duration(settings.KeySessionIdle)
	abs, _ := r.Duration(settings.KeySessionAbsolute)
	return server.SessionConfig{Idle: idle, Absolute: abs}
}

// trustForwardedFor is whether a client's address is read from X-Forwarded-For. It
// defaults off, and only the file or the database turns it on.
func trustForwardedFor(r settings.Resolved) bool {
	v, _ := r.Bool(settings.KeyTrustForwardedFor)
	return v
}

// oidcConfig is the OpenID Connect provider's settings, with its client secret read
// from where the reference points. The secret is read here, at start-up, and not
// kept in the settings.
func oidcConfig(r settings.Resolved) (auth.OIDCConfig, error) {
	c := auth.OIDCConfig{TrustForwardedFor: trustForwardedFor(r)}
	c.Issuer, _ = r.String(settings.KeyOIDCIssuer)
	c.ClientID, _ = r.String(settings.KeyOIDCClientID)
	c.RedirectURL, _ = r.String(settings.KeyOIDCRedirectURL)
	c.GroupsClaim, _ = r.String(settings.KeyOIDCGroupsClaim)
	c.DirectoryClaim, _ = r.String(settings.KeyOIDCDirectoryClaim)
	c.Label, _ = r.String(settings.KeyOIDCLabel)
	c.Scopes, _ = r.Strings(settings.KeyOIDCScopes)
	if ref, ok := r.Secret(settings.KeyOIDCClientSecret); ok {
		secret, err := ref.Read()
		if err != nil {
			return auth.OIDCConfig{}, fmt.Errorf("the client secret: %w", err)
		}
		c.ClientSecret = secret
	}
	return c, nil
}

func buildOIDC(ctx context.Context, r settings.Resolved, log *slog.Logger) (*auth.OIDC, error) {
	c, err := oidcConfig(r)
	if err != nil {
		return nil, err
	}
	return auth.NewOIDC(ctx, c, log)
}
