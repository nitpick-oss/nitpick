package observability

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// EnableOptions is one request to turn Investigation tracing on.
type EnableOptions struct {
	// URL is the Investigation server.
	URL string
	// Key is a key to keep in the keystore. Leave it empty when KeyEnv or
	// KeyFile names where the key lives, or when the keystore already has it.
	Key         string
	KeyEnv      string
	KeyFile     string
	ServiceName string
	// CaptureContent is nil to leave the setting as it is.
	CaptureContent *bool
	// ConfigPath is the user-level file to edit.
	ConfigPath string
}

// EnableResult says what Enable did, in words that carry no key.
type EnableResult struct {
	URL    string
	Source Source
	// Stored names where a supplied key was kept; empty when none was.
	Stored string
	// KeyReady is false when the config was written but the key does not
	// resolve yet, as when key_env names a variable not set in this shell.
	KeyReady bool
	Warning  string
}

// Enable keeps the key, if one is given, and writes the observability block
// of the user-level file. It is the one place that does this, so a sign-in
// that mints a key calls it and gets the same file as the command does.
func Enable(ctx context.Context, keys *Keys, getenv func(string) string, o EnableOptions) (EnableResult, error) {
	if o.ConfigPath == "" {
		return EnableResult{}, errors.New("there is no user-level configuration file here (CI, or NITPICK_NO_USER_CONFIG); name one with NITPICK_USER_CONFIG")
	}
	server, err := NormalizeURL(o.URL)
	if err != nil {
		return EnableResult{}, err
	}
	n := 0
	for _, s := range []string{o.Key, o.KeyEnv, o.KeyFile} {
		if s != "" {
			n++
		}
	}
	if n > 1 {
		return EnableResult{}, errors.New("give one key source: stdin, a variable name, or a file")
	}
	probe := config.InvestigationExport{URL: server, KeyEnv: o.KeyEnv, KeyFile: o.KeyFile}
	if err := probe.Validate(); err != nil {
		return EnableResult{}, err
	}
	res := EnableResult{URL: server}
	if o.Key != "" {
		if res.Stored, err = keys.Save(server, o.Key); err != nil {
			return EnableResult{}, fmt.Errorf("the key could not be kept: %w", err)
		}
	}
	got, rerr := ResolveKey(ctx, probe, getenv, keys)
	if rerr != nil && n == 0 {
		return EnableResult{}, fmt.Errorf("give a key with -key-stdin, -key-env or -key-file: %w", rerr)
	}
	res.Source, res.KeyReady = got.Source, rerr == nil
	if rerr != nil {
		res.Warning = rerr.Error()
	}
	err = config.SetInvestigation(o.ConfigPath, config.InvestigationSetting{
		URL: server, KeyEnv: o.KeyEnv, KeyFile: o.KeyFile,
		ServiceName: o.ServiceName, CaptureContent: o.CaptureContent,
	})
	if err != nil {
		return EnableResult{}, err
	}
	return res, nil
}

// DisableResult says what Disable removed.
type DisableResult struct {
	ConfigChanged bool
	KeyRemoved    bool
	URL           string
}

// Disable turns the exporter off and deletes the keystore entry for the
// server the file names.
func Disable(keys *Keys, configPath string) (DisableResult, error) {
	var r DisableResult
	if configPath == "" {
		return r, errors.New("there is no user-level configuration file here (CI, or NITPICK_NO_USER_CONFIG)")
	}
	cfg, err := config.ReadObservability(configPath)
	if err != nil {
		return r, err
	}
	r.URL = cfg.Investigation.URL
	if r.ConfigChanged, err = config.DisableObservability(configPath); err != nil {
		return r, err
	}
	if r.URL != "" {
		if r.KeyRemoved, err = keys.Delete(r.URL); err != nil {
			return r, err
		}
	}
	return r, nil
}

// NormalizeURL checks and canonicalises an Investigation address with the rule
// sign-in uses: https, or http to a loopback host, with no credentials.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("give the Investigation server with -url, for example https://investigation.example.com")
	}
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		return "", errors.New("the Investigation address must not carry a user name or password")
	}
	got, err := config.NormalizeServerURL(raw)
	if err != nil {
		return "", err
	}
	return got, nil
}
