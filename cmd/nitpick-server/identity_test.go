package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/notary"
)

const scimSecret = "0123456789abcdef0123456789abcdef-scim-secret"

const oauthSection = `
auth:
  oauth2:
    preset: github
    client_id: abc
    redirect_url: https://nitpick.example.com/auth/oauth2/callback
    directory_field: id
`

func identityOpts(t *testing.T, yaml string) *options {
	t.Helper()
	o := &options{addr: "127.0.0.1:0", databaseURL: databasetest.URL(t), oidcIssuer: notary.GitHubIssuer}
	if err := o.scimTokens.Set("okta:" + scimSecret); err != nil {
		t.Fatal(err)
	}
	if err := o.tokens.Set("ci:authoritative:secret"); err != nil {
		t.Fatal(err)
	}
	o.config = writeFile(t, t.TempDir(), "server.yaml", yaml, 0o600)
	return o
}

func TestAnIdentityConfigurationThatCouldNotWorkIsRefusedAtStartUp(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"scim listed with no section":        {"components: [notary, scim]\n" + oauthSection, "no scim section"},
		"a scim section with no component":   {"components: [notary]\n" + oauthSection + "scim: {provider: oauth2}\n", "not listed under components"},
		"scim governing a password account":  {"components: [notary, scim]\nauth:\n  password: {users_file: /nonexistent}\nscim: {provider: password}\n", "password"},
		"scim governing an unconfigured one": {"components: [notary, scim]\n" + oauthSection + "scim: {provider: saml}\n", "configured"},
		"scim matching on something else":    {"components: [notary, scim]\n" + oauthSection + "scim: {provider: oauth2, match: email}\n", "userName or externalId"},
		"a role group of only wildcards":     {"components: [notary]\n" + oauthSection + "roles:\n  - {role: read, provider: oauth2, group: \"*\"}\n", "wildcards"},
		"a role hierarchy with a cycle":      {"components: [notary]\n" + oauthSection + "roles:\n  - {role: read, provider: oauth2, user: x}\nrole_hierarchy:\n  read: [authoritative]\n  authoritative: [read]\n", "cycle"},
		"a hierarchy naming an unknown role": {"components: [notary]\n" + oauthSection + "roles:\n  - {role: read, provider: oauth2, user: x}\nrole_hierarchy:\n  authoritative: [reed]\n", "reed"},
		"a negative audit retention":         {"components: [notary]\naudit: {retention: -1h}\n", "retention"},
		"an oauth2 endpoint over http":       {"components: [notary]\nauth:\n  oauth2:\n    client_id: a\n    redirect_url: https://n/cb\n    auth_url: http://p/a\n    token_url: https://p/t\n    user_url: https://p/u\n", "https"},
		"the admin component with no admin":  {"components: [notary, access]\n" + oauthSection + "roles:\n  - {role: read, provider: oauth2, user: x}\n", "admin"},
		"a wildcard group on oauth2":         {"components: [notary]\n" + oauthSection + "roles:\n  - {role: read, provider: oauth2, group: \"acme*\"}\n", "exactly"},
		"an unknown yaml key":                {"components: [notary]\nscim: {provider: oauth2, mach: userName}\n", "mach"},
	} {
		o := identityOpts(t, tc.yaml)
		_, closeStore, err := build(context.Background(), o, quiet)
		if err == nil {
			closeStore()
			t.Errorf("%s: the server started", name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tc.want)
		}
	}
}

func TestSCIMNeedsATokenAndATokenNeedsToBeLongEnoughToResistGuessing(t *testing.T) {
	o := identityOpts(t, "components: [notary, scim]\n"+oauthSection+"scim: {provider: oauth2}\n")
	o.scimTokens = nil
	if _, _, err := build(context.Background(), o, quiet); err == nil || !strings.Contains(err.Error(), "-scim-token") {
		t.Fatalf("err = %v, want the missing token named", err)
	}
	var toks scimTokens
	if err := toks.Set("okta:short"); err == nil || !strings.Contains(err.Error(), "32") {
		t.Errorf("a short secret = %v, want the length named", err)
	}
	for _, bad := range []string{"", "okta", ":secret", "okta:", "okta:sha256:zz"} {
		if err := (&scimTokens{}).Set(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if err := toks.Set("okta:sha256:" + strings.Repeat("ab", 32)); err != nil {
		t.Errorf("a hashed token was refused: %v", err)
	}
}

func TestAServerWithEveryIdentityFeatureOnProvisionsAndAuditsOverSCIMAndGuardsTheAdminAPI(t *testing.T) {
	o := identityOpts(t, `components: [notary, scim, access]
auth:
  oauth2:
    preset: github
    client_id: abc
    redirect_url: https://nitpick.example.com/auth/oauth2/callback
    directory_field: id
scim: {provider: oauth2, match: externalId}
audit: {retention: 720h}
roles:
  - {role: admin, provider: oauth2, group: acme/platform}
  - {role: read, provider: oauth2, group: acme}
  - {role: read, provider: oauth2, user: "github#666", deny: true}
role_hierarchy:
  admin: [authoritative, read]
`)
	h, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	ts := httptest.NewServer(h)
	defer ts.Close()

	do := func(method, path, auth, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		req.Header.Set("Content-Type", "application/scim+json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := do("GET", "/scim/v2/Users", "", ""); code != http.StatusUnauthorized {
		t.Errorf("SCIM with no token = %d, want 401", code)
	}
	if code, body := do("POST", "/scim/v2/Users", "Bearer "+scimSecret, `{"userName":"ana"}`); code != http.StatusCreated {
		t.Fatalf("provisioning a user = %d %s", code, body)
	}
	if code, _ := do("GET", "/v1/admin/bindings", "", ""); code != http.StatusUnauthorized {
		t.Errorf("the admin API with no session = %d, want 401", code)
	}
	if code, _ := do("GET", "/v1/admin/bindings", "Bearer "+scimSecret, ""); code != http.StatusUnauthorized {
		t.Errorf("the admin API with the SCIM token = %d, want 401: a provisioning token is not an administrator", code)
	}
	var health map[string]any
	_, body := do("GET", "/healthz", "", "")
	_ = json.Unmarshal([]byte(body), &health)
	if !strings.Contains(body, "scim") || !strings.Contains(body, "access") {
		t.Errorf("healthz = %s, want scim and access named", body)
	}

	// The audit trail is in the database, written by the SCIM call.
	db, err := database.Open(context.Background(), o.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int64
	if err := db.Table("audit_events").Where("action = ? AND actor = ?", "scim.user.create", "token:okta").Count(&n).Error; err != nil || n != 1 {
		t.Errorf("audit events for the SCIM create = %d (%v), want 1", n, err)
	}
}

func TestTheAssembledServerAsksTheSCIMDirectoryAboutPeopleAndKeepsBindingsAndAudit(t *testing.T) {
	o := identityOpts(t, "components: [notary, scim]\n"+oauthSection+"scim: {provider: oauth2}\n")
	sc, closeStore, err := assemble(context.Background(), o, quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	if sc.Directory == nil || sc.Rules == nil || sc.Audit == nil {
		t.Fatalf("directory %v, rules %v, audit %v: every one must be wired when SCIM is on", sc.Directory, sc.Rules, sc.Audit)
	}
	// The directory is the SCIM one: a person nobody provisioned is governed and unknown,
	// and one who was is known.
	e, err := sc.Directory.Lookup(context.Background(), "oauth2", "ana")
	if err != nil || !e.Governed || e.Known {
		t.Fatalf("before provisioning: %+v, %v", e, err)
	}
	h, err := newServerFrom(sc)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	req, _ := http.NewRequest("POST", ts.URL+"/scim/v2/Users", strings.NewReader(`{"userName":"ana"}`))
	req.Header.Set("Authorization", "Bearer "+scimSecret)
	req.Header.Set("Content-Type", "application/scim+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if e, _ := sc.Directory.Lookup(context.Background(), "oauth2", "ana"); !e.Known || !e.Active {
		t.Errorf("after provisioning: %+v", e)
	}
	if e, _ := sc.Directory.Lookup(context.Background(), "saml", "ana"); e.Governed {
		t.Errorf("a provider SCIM does not govern was governed: %+v", e)
	}
}

func TestWithSCIMOffNoDirectoryIsWiredAndEveryoneThePersonProviderSaysIsLetIn(t *testing.T) {
	o := identityOpts(t, "components: [notary]\n"+oauthSection)
	sc, closeStore, err := assemble(context.Background(), o, quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	if sc.Directory != nil {
		t.Error("a directory was wired with SCIM off")
	}
	if sc.Rules == nil || sc.Audit == nil {
		t.Error("bindings and the audit trail must apply whether or not the admin API is on")
	}
}

const oidcSection = `
auth:
  oidc:
    issuer: https://idp.example.com
    client_id: nitpick
    redirect_url: https://nitpick.example.com/auth/oidc/callback
%s`

func scimYAML(provider, section, scim string) string {
	switch provider {
	case "oidc":
		return "components: [notary, scim]\n" + strings.Replace(oidcSection, "%s", section, 1) + "scim: " + scim + "\n"
	default:
		return "components: [notary, scim]\nauth:\n  oauth2:\n    preset: github\n    client_id: abc\n    redirect_url: https://nitpick.example.com/auth/oauth2/callback\n" + section + "scim: " + scim + "\n"
	}
}

func TestASCIMGovernedProviderMustNameADirectoryKeyKnownToStayTheSame(t *testing.T) {
	samlSection := func(attr string) string {
		a := ""
		if attr != "" {
			a = "    directory_attribute: " + attr + "\n"
		}
		return "components: [notary, scim]\nauth:\n  saml:\n    idp_metadata_file: /x\n    entity_id: https://n/m\n    acs_url: https://n/acs\n    key_file: /k\n    cert_file: /c\n" + a + "scim: {provider: saml}\n"
	}
	for name, tc := range map[string]struct {
		yaml    string
		wantErr string // empty means it must load
	}{
		"oidc with no claim":                    {scimYAML("oidc", "", "{provider: oidc}"), "directory_claim is empty"},
		"oidc on an email":                      {scimYAML("oidc", "    directory_claim: email\n", "{provider: oidc}"), "not known to stay the same"},
		"oidc on preferred_username":            {scimYAML("oidc", "    directory_claim: preferred_username\n", "{provider: oidc}"), "not known to stay the same"},
		"oidc on a name nobody listed":          {scimYAML("oidc", "    directory_claim: mail\n", "{provider: oidc}"), "not known to stay the same"},
		"oidc on sAMAccountName":                {scimYAML("oidc", "    directory_claim: sAMAccountName\n", "{provider: oidc}"), "not known to stay the same"},
		"oidc on a name nobody listed, allowed": {scimYAML("oidc", "    directory_claim: mail\n", "{provider: oidc, allow_mutable_key: true}"), ""},
		"oidc on the object id":                 {scimYAML("oidc", "    directory_claim: oid\n", "{provider: oidc, match: externalId}"), ""},
		"oidc on the subject":                   {scimYAML("oidc", "    directory_claim: sub\n", "{provider: oidc, match: externalId}"), ""},
		"oauth2 with no field":                  {scimYAML("oauth2", "", "{provider: oauth2}"), "directory_field is empty"},
		"oauth2 on the login":                   {scimYAML("oauth2", "    directory_field: login\n", "{provider: oauth2}"), "not known to stay the same"},
		"oauth2 on a name nobody listed":        {scimYAML("oauth2", "    directory_field: login_name\n", "{provider: oauth2}"), "not known to stay the same"},
		"oauth2 on the login, allowed":          {scimYAML("oauth2", "    directory_field: login\n", "{provider: oauth2, allow_mutable_key: true}"), ""},
		"oauth2 on the numeric id":              {scimYAML("oauth2", "    directory_field: id\n", "{provider: oauth2, match: externalId}"), ""},
		"saml on the NameID":                    {samlSection(""), ""},
		"saml on a custom attribute":            {samlSection("department"), "not known to stay the same"},
		"saml on a mail attribute":              {samlSection("http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress"), "not known to stay the same"},
		"saml on the object identifier":         {samlSection("http://schemas.microsoft.com/identity/claims/objectidentifier"), ""},
		"saml on a made-up name ending in uid":  {samlSection("email:uid"), "not known to stay the same"},
		"oidc on OID in capitals":               {scimYAML("oidc", "    directory_claim: OID\n", "{provider: oidc, match: externalId}"), "not known to stay the same"},
		"scim groups from the directory":        {scimYAML("oidc", "    directory_claim: oid\n", "{provider: oidc, match: externalId, groups: directory}"), ""},
		"scim groups from both":                 {scimYAML("oidc", "    directory_claim: oid\n", "{provider: oidc, match: externalId, groups: both}"), ""},
		"scim groups from somewhere else":       {scimYAML("oidc", "    directory_claim: oid\n", "{provider: oidc, match: externalId, groups: ldap}"), "directory, provider or both"},
	} {
		path := writeFile(t, t.TempDir(), "server.yaml", tc.yaml, 0o600)
		_, err := loadConfig(path)
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: refused: %v", name, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: err = %v, want %q", name, err, tc.wantErr)
		}
	}
}

func TestAWarningNamesEveryGroupRuleWhoseMeaningSCIMChanges(t *testing.T) {
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, nil))
	load := func(groups string) *fileConfig {
		yaml := scimYAML("oidc", "    directory_claim: oid\n", "{provider: oidc, match: externalId"+groups+"}") +
			"roles:\n  - {role: read, provider: oidc, group: eng}\n  - {role: read, provider: oidc, group: contractors, deny: true}\n  - {role: read, provider: oidc, user: x}\n"
		cfg, err := loadConfig(writeFile(t, t.TempDir(), "s.yaml", yaml, 0o600))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	load("").warnAboutGroupRules(log)
	out := buf.String()
	if strings.Count(out, "matches the groups SCIM lists") != 2 || !strings.Contains(out, "group=eng") || !strings.Contains(out, "group=contractors") {
		t.Errorf("warnings = %s, want one for each of the two group rules and none for the user rule", out)
	}
	buf.Reset()
	load(", groups: both").warnAboutGroupRules(log)
	load(", groups: provider").warnAboutGroupRules(log)
	if buf.Len() != 0 {
		t.Errorf("a warning with groups both or provider: %s", buf.String())
	}
}
