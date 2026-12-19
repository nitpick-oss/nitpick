package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/crewjam/saml"
	"gopkg.in/yaml.v3"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/device"
	"github.com/nitpick-oss/nitpick/internal/server/mail"
	"github.com/nitpick-oss/nitpick/internal/server/settings"
	"github.com/nitpick-oss/nitpick/internal/server/users"
)

// fileConfig is the server's configuration file. It holds how people sign in and
// what each of them may do; the notary's own flags stay flags, as they were on
// the notary command, so a deployment changes its binary name and nothing else.
//
// Keys it does not know are an error. A typo in a security setting that was
// quietly ignored is the setting off.
type fileConfig struct {
	// Components lists what to run. Empty is the notary.
	Components []string `yaml:"components"`

	Session struct {
		Idle     time.Duration `yaml:"idle"`
		Absolute time.Duration `yaml:"absolute"`
	} `yaml:"session"`

	Auth struct {
		// TrustForwardedFor reads a client's address from X-Forwarded-For, for the
		// password limiter. Only behind a proxy that overwrites the header.
		// A pointer, so a file that says false is told apart from one that says
		// nothing: only the first overrides a database value that says true.
		TrustForwardedFor *bool `yaml:"trust_forwarded_for"`

		Password *filePassword `yaml:"password"`

		OIDC *fileOIDC `yaml:"oidc"`

		OAuth2 *struct {
			Preset           string   `yaml:"preset"`
			BaseURL          string   `yaml:"base_url"`
			ClientID         string   `yaml:"client_id"`
			ClientSecretFile string   `yaml:"client_secret_file"`
			RedirectURL      string   `yaml:"redirect_url"`
			AuthURL          string   `yaml:"auth_url"`
			TokenURL         string   `yaml:"token_url"`
			UserURL          string   `yaml:"user_url"`
			GroupsURL        string   `yaml:"groups_url"`
			Scopes           []string `yaml:"scopes"`
			SubjectField     string   `yaml:"subject_field"`
			NameField        string   `yaml:"name_field"`
			DirectoryField   string   `yaml:"directory_field"`
			GroupField       string   `yaml:"group_field"`
			Label            string   `yaml:"label"`
		} `yaml:"oauth2"`

		SAML *struct {
			IDPMetadataFile    string `yaml:"idp_metadata_file"`
			EntityID           string `yaml:"entity_id"`
			ACSURL             string `yaml:"acs_url"`
			KeyFile            string `yaml:"key_file"`
			CertFile           string `yaml:"cert_file"`
			GroupsAttribute    string `yaml:"groups_attribute"`
			DirectoryAttribute string `yaml:"directory_attribute"`
			Label              string `yaml:"label"`
		} `yaml:"saml"`
	} `yaml:"auth"`

	Roles []struct {
		Role     string `yaml:"role"`
		Provider string `yaml:"provider"`
		User     string `yaml:"user"`
		Group    string `yaml:"group"`
		Deny     bool   `yaml:"deny"`
	} `yaml:"roles"`

	// RoleHierarchy maps a role to the roles holding it also confers.
	RoleHierarchy map[string][]string `yaml:"role_hierarchy"`

	Audit struct {
		// Retention is how long the audit trail is kept. Unset is 90 days; 0 keeps it
		// for ever.
		Retention *time.Duration `yaml:"retention"`
	} `yaml:"audit"`

	// Device settles the device component, which lets `nitpick login` sign a command
	// line in. It is on when "device" is in components, and these are its settings.
	Device struct {
		// TokenDays is how long the tokens a sign-in makes last. Unset is 90.
		TokenDays int `yaml:"token_days"`
		// Investigation adds an ingest key from Investigation to each sign-in. URL is its
		// address and IssuerKeyFile holds the key allowed to issue child keys.
		Investigation struct {
			URL           string `yaml:"url"`
			IssuerKeyFile string `yaml:"issuer_key_file"`
		} `yaml:"investigation"`
	} `yaml:"device"`

	// IDP is the settings of the idp component, which makes this server an OpenID Connect
	// identity provider for applications deployed with it. It is on when "idp" is in
	// components, and these are its settings.
	IDP struct {
		// Issuer is the address clients are told, such as https://nitpick.example.com,
		// with no trailing slash. It must be the address a browser and the client's
		// server reach this one at.
		Issuer string `yaml:"issuer"`
		// KeyFiles are P-256 private keys as PEM. The first signs; the others are only
		// published, so a key can be replaced without breaking a token in flight. Make one
		// with: openssl ecparam -name prime256v1 -genkey -noout
		KeyFiles []string `yaml:"key_files"`
		// EmailDomain gives a password user an address, their user name at this domain. A
		// user name that already is an address needs none.
		EmailDomain string `yaml:"email_domain"`
		// Clients are the applications allowed to sign people in.
		Clients []struct {
			ID string `yaml:"id"`
			// SecretHash is the hex SHA-256 of the client's secret: echo -n "$secret" | sha256sum.
			SecretHash   string   `yaml:"secret_hash"`
			RedirectURIs []string `yaml:"redirect_uris"`
			// Role is the role a person must hold to sign in to the client.
			Role string `yaml:"role"`
			// Name is the label of the link the web app shows to people who hold the role.
			// Empty means the id.
			Name string `yaml:"name"`
			// LaunchURL is where that link goes, on a host one of the redirect_uris uses. Empty
			// means no link.
			LaunchURL string `yaml:"launch_url"`
		} `yaml:"clients"`
	} `yaml:"idp"`

	// Gateway settles the gateway component, which lets a locally run nitpick send its model
	// requests through the server. It is on when "gateway" is in components.
	Gateway struct {
		// MasterKeyFile holds the 32-byte key, as base64, that provider API keys are sealed under.
		// Make one with: nitpick-server gateway-keygen
		MasterKeyFile string `yaml:"master_key_file"`
		// PreviousKeyFiles are earlier master keys, kept only to open what they sealed until
		// nitpick-server rotate-gateway-key has moved it.
		PreviousKeyFiles []string `yaml:"previous_key_files"`
		// Observability exports one OpenTelemetry generation span per proxied model call to an
		// OTLP/HTTP collector. It takes the keys of the review exporter's observability block, and
		// is off until enabled is true. With capture_content on, prompts and answers leave the
		// host after secret redaction.
		Observability config.Observability `yaml:"observability"`
	} `yaml:"gateway"`

	// SCIM turns the server's people and groups over to a provisioning feed.
	SCIM *struct {
		// Provider is the sign-in provider the feed governs.
		Provider string `yaml:"provider"`
		// Match is the SCIM attribute that equals the provider's name for a person:
		// userName (the default) or externalId.
		Match string `yaml:"match"`
		// RequireProvisioned refuses a sign-in from anyone the feed has not listed.
		// Unset is true.
		RequireProvisioned *bool `yaml:"require_provisioned"`
		// BaseURL is the public address of the server, for the location of resources.
		BaseURL string `yaml:"base_url"`
		// Groups says whose groups a governed person has: directory (the default), provider
		// or both.
		Groups string `yaml:"groups"`
		// AllowMutableKey accepts a directory key that a person may be able to change
		// for themselves, such as an email or a login. Unset refuses one.
		AllowMutableKey bool `yaml:"allow_mutable_key"`
	} `yaml:"scim"`

	// OIDC accepts workload identity tokens (such as GitHub Actions OIDC JWTs)
	// for notary, insights, and gateway routes without static secrets.
	OIDC *fileWorkloadOIDC `yaml:"oidc"`

	// PublicURL is the external origin of this server (for example https://np.example.com),
	// used to construct invite and password-reset links without trusting the Host header.
	PublicURL string `yaml:"public_url"`

	// Mail configures optional outbound SMTP email delivery for invites and password resets.
	Mail *fileMail `yaml:"mail"`
}

type filePassword struct {
	UsersFile string `yaml:"users_file"`
	Database  bool   `yaml:"database"`
}

type fileMail struct {
	Host         string `yaml:"host"`
	Port         int    `yaml:"port"`
	Username     string `yaml:"username"`
	PasswordFile string `yaml:"password_file"`
	From         string `yaml:"from"`
	TLS          string `yaml:"tls"`
}

// fileWorkloadOIDC configures keyless workload authentication (for example
// GitHub Actions OIDC) in server.yaml as an alternative to -oidc-* flags.
type fileWorkloadOIDC struct {
	Audience string   `yaml:"audience"`
	Issuer   string   `yaml:"issuer"`
	JWKSURL  string   `yaml:"jwks_url"`
	Allow    []string `yaml:"allow"`
}

// fileOIDC is the file's oidc section. Its keys are settings of the same names in
// the database: see fileSettings.
type fileOIDC struct {
	Issuer           string   `yaml:"issuer"`
	ClientID         string   `yaml:"client_id"`
	ClientSecretFile string   `yaml:"client_secret_file"`
	RedirectURL      string   `yaml:"redirect_url"`
	Scopes           []string `yaml:"scopes"`
	GroupsClaim      string   `yaml:"groups_claim"`
	DirectoryClaim   string   `yaml:"directory_claim"`
	Label            string   `yaml:"label"`
}

// loadConfig reads and checks a configuration file. An empty path is no file: no
// sign-in, so no UI, which is how the notary alone has always run.
func loadConfig(path string) (*fileConfig, error) {
	cfg := &fileConfig{}
	cfg.Gateway.Observability = config.DefaultObservability()
	if path == "" {
		return cfg, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the configuration: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := cfg.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// knownComponents are the components this binary can run.
var knownComponents = map[string]bool{"notary": true, "insights": true, "access": true, "scim": true, "device": true, "gateway": true, "idp": true}

func (c *fileConfig) check() error {
	seen := map[string]bool{}
	for _, name := range c.Components {
		if !knownComponents[name] {
			return fmt.Errorf("components: %q is not a component of this server", name)
		}
		if seen[name] {
			return fmt.Errorf("components: %q is listed twice", name)
		}
		seen[name] = true
	}
	if d := c.Device.TokenDays; d < 0 || d > access.MaxExpiryDays {
		return fmt.Errorf("device: token_days must be from 1 to %d", access.MaxExpiryDays)
	} else if d != 0 && !seen["device"] {
		// A setting for a component that is off is a setting the person thinks is in force.
		return errors.New("device: token_days is set but the device component is not in components")
	}
	if i := c.Device.Investigation; i.URL != "" || i.IssuerKeyFile != "" {
		if !seen["device"] {
			return errors.New("device: investigation is set but the device component is not in components")
		}
		// Only the address is checked here. The key file is read where the component is
		// built, so a command that loads the configuration without serving needs no file.
		if _, err := device.ValidateInvestigationURL(i.URL); err != nil {
			return err
		}
		if i.IssuerKeyFile == "" {
			return errors.New("device: investigation.issuer_key_file is required")
		}
	}
	if err := c.checkIDP(seen["idp"]); err != nil {
		return err
	}
	g := c.Gateway
	switch {
	case seen["gateway"] && g.MasterKeyFile == "":
		return errors.New("gateway: master_key_file is required: provider keys are sealed under it. Make one with: nitpick-server gateway-keygen")
	case seen["gateway"] && !seen["access"]:
		return errors.New("gateway: turn on the access component too, which serves the hub's admin role that manages providers")
	case !seen["gateway"] && (g.MasterKeyFile != "" || len(g.PreviousKeyFiles) > 0):
		// A setting for a component that is off is a setting the person thinks is in force.
		return errors.New("gateway: master_key_file is set but the gateway component is not in components")
	}
	if o := g.Observability; o.Enabled {
		if !seen["gateway"] {
			return errors.New("gateway: observability is enabled but the gateway component is not in components")
		}
		if o.Exporter != config.ExporterOTLP {
			return errors.New("gateway: observability.exporter must be otlp")
		}
		if err := o.Validate(); err != nil {
			return fmt.Errorf("gateway: %w", err)
		}
	}
	for _, f := range g.PreviousKeyFiles {
		if f == "" || f == g.MasterKeyFile {
			return errors.New("gateway: previous_key_files must name other files than master_key_file")
		}
	}
	if c.Session.Idle < 0 || c.Session.Absolute < 0 {
		return errors.New("session: timeouts must not be negative")
	}
	if d := c.Audit.Retention; d != nil && *d < 0 {
		return errors.New("audit: retention must not be negative")
	}
	if err := c.checkWorkloadOIDC(); err != nil {
		return err
	}
	if err := c.checkPublicURLAndMail(); err != nil {
		return err
	}
	return c.checkSCIM(seen)
}

func (c *fileConfig) checkPublicURLAndMail() error {
	if raw := strings.TrimSpace(c.PublicURL); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("public_url: must be an absolute http or https URL without query or fragment")
		}
	}
	if c.Mail == nil {
		return nil
	}
	if strings.TrimSpace(c.PublicURL) == "" {
		return errors.New("mail: public_url is required so emailed links do not trust the request Host header")
	}
	// Validate static fields early; PasswordFile is read when building the mailer.
	_, err := mail.NewSMTP(mail.SMTPConfig{
		Host:     c.Mail.Host,
		Port:     c.Mail.Port,
		Username: c.Mail.Username,
		From:     c.Mail.From,
		TLS:      c.Mail.TLS,
	})
	return err
}

func (c *fileConfig) buildMailer() (mail.Sender, error) {
	if c.Mail == nil {
		return nil, nil
	}
	password := ""
	if c.Mail.PasswordFile != "" {
		b, err := os.ReadFile(c.Mail.PasswordFile)
		if err != nil {
			return nil, fmt.Errorf("mail.password_file: %w", err)
		}
		password = trimLineEnd(string(b))
	}
	return mail.NewSMTP(mail.SMTPConfig{
		Host:     c.Mail.Host,
		Port:     c.Mail.Port,
		Username: c.Mail.Username,
		Password: password,
		From:     c.Mail.From,
		TLS:      c.Mail.TLS,
	})
}

func (c *fileConfig) publicURL() string {
	return strings.TrimRight(strings.TrimSpace(c.PublicURL), "/")
}

func (c *fileConfig) localUsersEnabled() bool {
	return c.Auth.Password != nil && c.Auth.Password.Database
}

func (c *fileConfig) checkWorkloadOIDC() error {
	if c.OIDC == nil {
		return nil
	}
	if (c.OIDC.Audience == "") != (len(c.OIDC.Allow) == 0) {
		return errors.New("oidc: audience and allow go together; a token no rule matches is refused")
	}
	if c.OIDC.Audience == "" {
		return errors.New("oidc: audience and at least one allow rule are required")
	}
	for i, raw := range c.OIDC.Allow {
		rule, err := server.ParseOIDCRule(raw)
		if err != nil {
			return fmt.Errorf("oidc: allow[%d]: %w", i, err)
		}
		if !c.enabled(rule.Component) {
			return fmt.Errorf("oidc: allow[%d]: component %q is not in components", i, rule.Component)
		}
	}
	return nil
}

func (c *fileConfig) workloadOIDC() (*server.OIDCAuthorizer, error) {
	if c.OIDC == nil {
		return nil, nil
	}
	issuer := c.OIDC.Issuer
	if issuer == "" {
		issuer = server.GitHubOIDCIssuer
	}
	rules := make([]server.OIDCRule, 0, len(c.OIDC.Allow))
	for i, raw := range c.OIDC.Allow {
		rule, err := server.ParseOIDCRule(raw)
		if err != nil {
			return nil, fmt.Errorf("oidc: allow[%d]: %w", i, err)
		}
		rules = append(rules, rule)
	}
	verifier := server.NewOIDCVerifier(issuer, c.OIDC.Audience, c.OIDC.JWKSURL, nil)
	return server.NewOIDCAuthorizer(verifier, rules), nil
}

// checkIDP refuses idp settings for a component that is off, and an idp that is on
// with nothing to sign people in with.
func (c *fileConfig) checkIDP(on bool) error {
	i := c.IDP
	set := i.Issuer != "" || len(i.KeyFiles) > 0 || i.EmailDomain != "" || len(i.Clients) > 0
	switch {
	case !on && set:
		// A setting for a component that is off is a setting the person thinks is in force.
		return errors.New("idp: settings are given but the idp component is not in components")
	case on && (i.Issuer == "" || len(i.KeyFiles) == 0 || len(i.Clients) == 0):
		return errors.New("idp: issuer, key_files and at least one client are required")
	}
	return nil
}

// configuredProviders are the sign-in providers something sets up: the file, or for
// OpenID Connect the database too. A provider that is set up and could not be built
// is still configured, so a role rule for it is not an error.
func (c *fileConfig) configuredProviders(r settings.Resolved) map[string]bool {
	return map[string]bool{
		"password": c.Auth.Password != nil,
		"oidc":     c.Auth.OIDC != nil || r.AnySet("auth.oidc."),
		"saml":     c.Auth.SAML != nil,
		"oauth2":   c.Auth.OAuth2 != nil,
	}
}

// checkRoleProviders refuses a role rule for a provider nothing sets up. It runs
// once the database's settings are known, since they may set one up.
func (c *fileConfig) checkRoleProviders(configured map[string]bool) error {
	for i, r := range c.Roles {
		if r.Provider != "" && !configured[r.Provider] {
			return fmt.Errorf("roles[%d]: provider %q is not configured under auth", i, r.Provider)
		}
	}
	return nil
}

// checkSCIM refuses a SCIM section that could not work, or a component with no
// section. A feed that governs no sign-in would provision people who then sign in
// without it.
func (c *fileConfig) checkSCIM(components map[string]bool) error {
	switch {
	case c.SCIM == nil && components["scim"]:
		return errors.New("scim: the component is enabled but there is no scim section naming the provider it governs")
	case c.SCIM != nil && !components["scim"]:
		return errors.New("scim: there is a scim section but scim is not listed under components")
	case c.SCIM == nil:
		return nil
	}
	if c.SCIM.Provider == "" || c.SCIM.Provider == "password" || !c.hasProvider(c.SCIM.Provider) {
		return fmt.Errorf("scim: provider %q must be a configured oidc, saml or oauth2 provider; a password account is not one a feed provisions, and the provider must be set up in the configuration file, not only in the database", c.SCIM.Provider)
	}
	if m := c.SCIM.Match; m != "" && m != "userName" && m != "externalId" {
		return fmt.Errorf("scim: match %q must be userName or externalId", m)
	}
	if g := c.SCIM.Groups; g != "" && g != "directory" && g != "provider" && g != "both" {
		return fmt.Errorf("scim: groups %q must be directory, provider or both", g)
	}
	return c.checkDirectoryKey()
}

// immutableKeys are the names known not to change for a person: an identifier the
// identity provider assigns when it creates the account. Matching a SCIM user to a
// sign-in by any other name, an email or a login or a username, lets a person who takes
// the name take the access, so those are refused unless the operator accepts that.
var (
	immutableClaims = map[string]bool{"sub": true, "oid": true, "id": true, "uid": true, "guid": true, "objectid": true, "object_id": true}
	immutableFields = map[string]bool{"id": true, "uid": true, "guid": true, "node_id": true}
	immutableSAML   = map[string]bool{"objectidentifier": true, "objectguid": true, "immutableid": true, "persistentid": true, "uid": true, "guid": true, "sub": true, "oid": true, "id": true}
)

// samlName is the name a SAML attribute goes by, lower case. A URL such as
// http://schemas.microsoft.com/identity/claims/objectidentifier is known by its last
// segment. Anything else is known by the whole name, so a made-up name that ends in an
// accepted one, such as email:uid, is not mistaken for it.
func samlName(attr string) string {
	lower := strings.ToLower(attr)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if i := strings.LastIndex(lower, "/"); i >= 0 {
			return lower[i+1:]
		}
	}
	return lower
}

// checkDirectoryKey refuses a SCIM-governed provider whose directory key is missing or
// not a name known to stay the same. Without a key the directory is asked by the
// provider's opaque subject, which no SCIM name equals, so SCIM would deny everyone or,
// with require_provisioned off, govern no one. With a name a person can change, one
// account could take over another's directory entry by taking its name.
func (c *fileConfig) checkDirectoryKey() error {
	allow := c.SCIM.AllowMutableKey
	hint := "name an identifier that never changes, such as the Entra ID object id (claim oid) with match: externalId, or set scim.allow_mutable_key: true to accept the risk that a person who takes the name takes the access"
	refuse := func(what, name string, known map[string]bool) error {
		if known[name] || allow {
			return nil
		}
		return fmt.Errorf("scim: %s %q is not known to stay the same for a person: %s", what, name, hint)
	}
	switch c.SCIM.Provider {
	case "oidc":
		claim := c.Auth.OIDC.DirectoryClaim
		if claim == "" {
			return errors.New("scim governs oidc but auth.oidc.directory_claim is empty, so the directory would be asked by the issuer and subject, which no SCIM name equals: " + hint)
		}
		return refuse("auth.oidc.directory_claim", claim, immutableClaims)
	case "oauth2":
		field := c.Auth.OAuth2.DirectoryField
		if field == "" {
			return errors.New("scim governs oauth2 but auth.oauth2.directory_field is empty, so the directory would be asked by the provider's id, which no SCIM name equals: " + hint)
		}
		return refuse("auth.oauth2.directory_field", field, immutableFields)
	case "saml":
		// Empty is the NameID, which the identity provider signs.
		if attr := c.Auth.SAML.DirectoryAttribute; attr != "" {
			return refuse("auth.saml.directory_attribute", samlName(attr), immutableSAML)
		}
	}
	return nil
}

// hasProvider reports whether the file sets a provider up. SCIM is checked against
// the file alone: its directory key must be one that is known to stay the same for
// a person, and the file's value of a key always wins over the database's, so the
// file is where that can be checked. A provider only the database sets up cannot be
// the one a feed governs.
func (c *fileConfig) hasProvider(id string) bool {
	switch id {
	case "password":
		return c.Auth.Password != nil
	case "oidc":
		return c.Auth.OIDC != nil
	case "saml":
		return c.Auth.SAML != nil
	case "oauth2":
		return c.Auth.OAuth2 != nil
	}
	return false
}

// components is the list to run, with the default.
func (c *fileConfig) components() []string {
	if len(c.Components) == 0 {
		return []string{"notary"}
	}
	return c.Components
}

// enabled reports whether a component is turned on.
func (c *fileConfig) enabled(name string) bool {
	for _, n := range c.components() {
		if n == name {
			return true
		}
	}
	return false
}

// grantsRole reports whether any role rule gives the role to someone. A deny rule takes
// the role away, so it does not count: a file that only denies admin leaves no one able
// to use the admin API.
func (c *fileConfig) grantsRole(role string) bool {
	for _, r := range c.Roles {
		if r.Role == role && !r.Deny {
			return true
		}
	}
	return false
}

// roleRules turns the file's role section into the server's rules.
func (c *fileConfig) roleRules() []server.RoleRule {
	var rules []server.RoleRule
	for _, r := range c.Roles {
		rules = append(rules, server.RoleRule{
			Roles: []server.Role{server.Role(r.Role)}, Provider: r.Provider, User: r.User, Group: r.Group, Deny: r.Deny,
		})
	}
	return rules
}

// roleMap builds the role rules and the hierarchy the file describes.
func (c *fileConfig) roleMap() (*server.RoleMap, error) {
	m, err := server.NewRoleMap(c.roleRules())
	if err != nil {
		return nil, err
	}
	if len(c.RoleHierarchy) == 0 {
		return m, nil
	}
	includes := make(map[server.Role][]server.Role, len(c.RoleHierarchy))
	for role, subs := range c.RoleHierarchy {
		for _, sub := range subs {
			includes[server.Role(role)] = append(includes[server.Role(role)], server.Role(sub))
		}
		if len(subs) == 0 {
			includes[server.Role(role)] = nil
		}
	}
	return m.WithHierarchy(includes)
}

// auditRetention is how long the audit trail is kept.
func (c *fileConfig) auditRetention() time.Duration {
	if c.Audit.Retention == nil {
		return 90 * 24 * time.Hour
	}
	return *c.Audit.Retention
}

type builtProviders struct {
	list        []server.Provider
	staticUsers *auth.Users
	password    *auth.Password
}

// providers builds every configured sign-in provider from the file and database settings.
func (c *fileConfig) providers(ctx context.Context, r settings.Resolved, log *slog.Logger) ([]server.Provider, error) {
	built, err := c.buildProviders(ctx, r, nil, log)
	if err != nil {
		return nil, err
	}
	return built.list, nil
}

// buildProviders builds every configured sign-in provider from the file and the
// settings. Each is built here, at start-up, so one that cannot work stops the
// process and is not found by the first person to try it.
//
// The exception is OpenID Connect set up only in the database. Whoever changed it
// is not at the keyboard now, and a server that refused to start over a mistyped
// issuer, or an issuer that is briefly down, could not be fixed from the UI that
// would fix it, and would take the notary down with it. That provider is skipped
// and the error logged. One the file names stays strict, as it always was.
func (c *fileConfig) buildProviders(ctx context.Context, r settings.Resolved, userStore *users.Store, log *slog.Logger) (builtProviders, error) {
	var out builtProviders
	trust := trustForwardedFor(r)

	if p := c.Auth.Password; p != nil {
		if p.UsersFile == "" && !p.Database {
			return out, errors.New("auth.password: users_file is required (or set database: true)")
		}
		var staticUsers *auth.Users
		if p.UsersFile != "" {
			f, err := os.Open(p.UsersFile)
			if err != nil {
				return out, fmt.Errorf("auth.password: %w", err)
			}
			defer func() { _ = f.Close() }()
			if info, err := f.Stat(); err == nil && info.Mode().Perm()&0o007 != 0 {
				log.Warn("the users file is readable by every account on this machine", "file", p.UsersFile, "mode", info.Mode().Perm().String())
			}
			parsed, err := auth.ParseUsers(f)
			if err != nil {
				return out, fmt.Errorf("auth.password: %w", err)
			}
			staticUsers = parsed
		}
		pw := auth.NewPassword(staticUsers, log)
		if p.Database {
			pw.Store = userStore
		}
		pw.TrustForwardedFor = trust
		out.staticUsers = staticUsers
		out.password = pw
		out.list = append(out.list, pw)
	}

	if c.configuredProviders(r)["oidc"] {
		p, err := buildOIDC(ctx, r, log)
		switch {
		case err == nil:
			out.list = append(out.list, p)
		case c.Auth.OIDC != nil:
			return out, fmt.Errorf("auth.oidc: %w", err)
		default:
			log.Error("auth.oidc is set up in the database and could not be built, so the server runs without it",
				"error", err.Error())
		}
	}

	if o := c.Auth.OAuth2; o != nil {
		secret := ""
		if o.ClientSecretFile != "" {
			b, err := os.ReadFile(o.ClientSecretFile)
			if err != nil {
				return out, fmt.Errorf("auth.oauth2: %w", err)
			}
			secret = strings.TrimSpace(string(b))
		}
		p, err := auth.NewOAuth2(auth.OAuth2Config{
			Preset: o.Preset, BaseURL: o.BaseURL, ClientID: o.ClientID, ClientSecret: secret, RedirectURL: o.RedirectURL,
			AuthURL: o.AuthURL, TokenURL: o.TokenURL, UserURL: o.UserURL, GroupsURL: o.GroupsURL, Scopes: o.Scopes,
			SubjectField: o.SubjectField, NameField: o.NameField, DirectoryField: o.DirectoryField, GroupField: o.GroupField,
			Label: o.Label, TrustForwardedFor: trust,
		}, log)
		if err != nil {
			return out, fmt.Errorf("auth.oauth2: %w", err)
		}
		out.list = append(out.list, p)
	}

	if s := c.Auth.SAML; s != nil {
		p, err := buildSAML(s.IDPMetadataFile, s.EntityID, s.ACSURL, s.KeyFile, s.CertFile, s.GroupsAttribute, s.DirectoryAttribute, s.Label, trust, log)
		if err != nil {
			return out, fmt.Errorf("auth.saml: %w", err)
		}
		out.list = append(out.list, p)
	}
	return out, nil
}

func buildSAML(metadataFile, entityID, acs, keyFile, certFile, groups, directory, label string, trustForwardedFor bool, log *slog.Logger) (*auth.SAML, error) {
	if metadataFile == "" || entityID == "" || acs == "" || keyFile == "" || certFile == "" {
		return nil, errors.New("idp_metadata_file, entity_id, acs_url, key_file and cert_file are all required")
	}
	raw, err := os.ReadFile(metadataFile)
	if err != nil {
		return nil, err
	}
	meta, err := parseIDPMetadata(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", metadataFile, err)
	}
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, errors.New("the key cannot sign")
	}
	acsURL, err := url.Parse(acs)
	if err != nil {
		return nil, fmt.Errorf("acs_url: %w", err)
	}
	return auth.NewSAML(auth.SAMLConfig{
		IDPMetadata: meta, EntityID: entityID, ACSURL: acsURL, Key: signer, Certificate: cert,
		GroupsAttribute: groups, DirectoryAttribute: directory, Label: label, TrustForwardedFor: trustForwardedFor,
	}, log)
}

// parseIDPMetadata reads a provider's metadata, whether it is one entity or a
// federation's list of them, and takes the first that describes an identity
// provider.
func parseIDPMetadata(raw []byte) (*saml.EntityDescriptor, error) {
	var one saml.EntityDescriptor
	if err := xml.Unmarshal(raw, &one); err == nil && len(one.IDPSSODescriptors) > 0 {
		return &one, nil
	}
	var many saml.EntitiesDescriptor
	if err := xml.Unmarshal(raw, &many); err == nil {
		for i := range many.EntityDescriptors {
			if len(many.EntityDescriptors[i].IDPSSODescriptors) > 0 {
				return &many.EntityDescriptors[i], nil
			}
		}
	}
	return nil, errors.New("no identity provider described")
}

// warnAboutGroupRules names the group rules whose meaning scim.groups changes. With the
// default, directory, a person the feed governs has the groups SCIM lists and no others,
// so a rule for the governed provider that was written for a group the provider reports
// matches nothing, and a deny rule written that way stops denying. A rule written for a
// SCIM group is right, and the server cannot tell the two apart.
func (c *fileConfig) warnAboutGroupRules(log *slog.Logger) {
	if c.SCIM == nil || c.SCIM.Groups == "provider" || c.SCIM.Groups == "both" {
		return
	}
	for _, r := range c.Roles {
		if r.Provider == c.SCIM.Provider && r.Group != "" {
			log.Warn("a role rule for a group on a provider SCIM governs matches the groups SCIM lists, and not the groups the provider reports",
				"role", r.Role, "provider", r.Provider, "group", r.Group, "deny", r.Deny,
				"fix", "set scim.groups to provider or both if this rule names a group the provider reports")
		}
	}
}
