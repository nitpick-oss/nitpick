package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/notary"
)

const deviceAuth = "auth:\n  password:\n    users_file: USERS\n"

// deviceConfig builds options for a configuration. Insights gets a static token, so
// that it starts on its own and the only component left to object is the device one.
func deviceConfig(t *testing.T, body string) *options {
	t.Helper()
	users := writeFile(t, t.TempDir(), "users", quickUser, 0o600)
	o := &options{addr: "x", databaseURL: databasetest.URL(t), oidcIssuer: notary.GitHubIssuer}
	if err := o.insightsTokens.Set("ci:write:" + strings.Repeat("s", 32)); err != nil {
		t.Fatal(err)
	}
	o.config = writeFile(t, t.TempDir(), "server.yaml", strings.ReplaceAll(body, "USERS", users), 0o600)
	return o
}

func TestTheDeviceComponentStartsWithAnApproverAndShowsInHealth(t *testing.T) {
	o := deviceConfig(t, "components: [notary, insights, access, device]\n"+deviceAuth+
		"device:\n  token_days: 30\nroles:\n  - {role: admin, provider: password, user: alice}\n  - {role: insights, provider: password, user: alice}\n")
	handler, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatalf("a valid device configuration was refused: %v", err)
	}
	defer closeStore()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "device") {
		t.Fatalf("/healthz = %d %s, want it to list device", rec.Code, rec.Body.String())
	}
	// Its start route answers with no session: that is what a command line has.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/device/code", strings.NewReader("{}")))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "device_code") {
		t.Fatalf("POST /v1/device/code = %d %s", rec.Code, rec.Body.String())
	}
}

func TestADeviceComponentNobodyCouldUseIsRefusedAtStartAndNamesWhy(t *testing.T) {
	for name, tc := range map[string]struct{ config, want string }{
		"no insights or access": {"components: [notary, device]\n" + deviceAuth + "roles:\n  - {role: admin, provider: password, user: alice}\n", "insights or the access component"},
		"no sign-in at all":     {"components: [insights, device]\n", "role rule"},
		"no role for approvers": {"components: [insights, device]\n" + deviceAuth, "role rule"},
		"a deny is not a grant": {"components: [insights, device]\n" + deviceAuth + "roles:\n  - {role: insights, provider: password, user: alice, deny: true}\n", "role rule"},
	} {
		t.Run(name, func(t *testing.T) {
			_, closeStore, err := build(context.Background(), deviceConfig(t, tc.config), quiet)
			if err == nil {
				closeStore()
				t.Fatal("a device sign-in nobody could approve was started")
			}
			if !strings.Contains(err.Error(), "device") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to name device and %q", err, tc.want)
			}
		})
	}
}

func TestDeviceSettingsForAComponentThatIsOffOrOutOfRangeAreErrors(t *testing.T) {
	for name, body := range map[string]string{
		"token_days with the component off": "components: [insights]\ndevice:\n  token_days: 30\n",
		"negative token_days":               "components: [insights, device]\ndevice:\n  token_days: -1\n",
		"token_days past the limit":         "components: [insights, device]\ndevice:\n  token_days: 99999\n",
		"an unknown key":                    "components: [insights, device]\ndevice:\n  ttl_days: 30\n",
	} {
		path := writeFile(t, t.TempDir(), "server.yaml", body, 0o600)
		if _, err := loadConfig(path); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	path := writeFile(t, t.TempDir(), "server.yaml", "components: [insights, device]\ndevice:\n  token_days: 30\n", 0o600)
	if cfg, err := loadConfig(path); err != nil || cfg.Device.TokenDays != 30 {
		t.Errorf("a valid device block: %+v %v", cfg, err)
	}
}

func TestTheDeviceInvestigationSettingsAreCheckedAtStart(t *testing.T) {
	key := writeFile(t, t.TempDir(), "issuer", "inv_issuer_"+strings.Repeat("k", 24), 0o600)
	open := writeFile(t, t.TempDir(), "open", "inv_issuer_"+strings.Repeat("k", 24), 0o644)
	base := "components: [notary, insights, access, device]\n" + deviceAuth +
		"roles:\n  - {role: admin, provider: password, user: alice}\n  - {role: insights, provider: password, user: alice}\n"
	for name, tc := range map[string]struct{ device, want string }{
		"plain http remote": {"device:\n  investigation:\n    url: http://inv.example.com\n    issuer_key_file: " + key + "\n", "https"},
		"no key file":       {"device:\n  investigation:\n    url: https://inv.example.com\n", "issuer_key_file"},
		"missing file":      {"device:\n  investigation:\n    url: https://inv.example.com\n    issuer_key_file: " + key + ".none\n", "issuer key file"},
		"world readable":    {"device:\n  investigation:\n    url: https://inv.example.com\n    issuer_key_file: " + open + "\n", "chmod 600"},
		"unknown field":     {"device:\n  investigation:\n    url: https://inv.example.com\n    key: x\n", "key"},
	} {
		t.Run(name, func(t *testing.T) {
			_, closeStore, err := build(context.Background(), deviceConfig(t, base+tc.device), quiet)
			if err == nil {
				closeStore()
				t.Fatal("a configuration that could never issue a key was started")
			}
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), strings.Repeat("k", 24)) {
				t.Errorf("err = %v, want it to mention %q and not the key", err, tc.want)
			}
		})
	}
	t.Run("off device", func(t *testing.T) {
		cfg := "components: [insights]\n" + deviceAuth + "device:\n  investigation:\n    url: https://inv.example.com\n    issuer_key_file: " + key + "\n"
		if _, closeStore, err := build(context.Background(), deviceConfig(t, cfg), quiet); err == nil {
			closeStore()
			t.Fatal("a setting for a component that is off was accepted")
		}
	})
	t.Run("valid", func(t *testing.T) {
		cfg := base + "device:\n  investigation:\n    url: https://inv.example.com\n    issuer_key_file: " + key + "\n"
		_, closeStore, err := build(context.Background(), deviceConfig(t, cfg), quiet)
		if err != nil {
			t.Fatalf("refused: %v", err)
		}
		closeStore()
	})
}
