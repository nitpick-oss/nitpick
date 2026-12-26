package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// OAuth2Config is one OAuth 2.0 provider that is not OpenID Connect, such as GitHub.
// After the authorization code flow the server asks the provider's user API who the
// person is, so what the person is called comes from the provider and not from
// anything the browser sent.
type OAuth2Config struct {
	// Preset fills the endpoints for a known provider: "github" or "gitlab". Empty is
	// a generic provider, which names every endpoint itself.
	Preset string
	// BaseURL points a preset at a self-hosted instance, such as GitHub Enterprise
	// Server or a GitLab of your own. Empty is the public service.
	BaseURL string

	ClientID     string
	ClientSecret string
	// RedirectURL is this server's /auth/oauth2/callback as the provider was told it.
	RedirectURL string

	AuthURL   string
	TokenURL  string
	UserURL   string
	GroupsURL string // optional: a URL that lists the person's groups
	Scopes    []string

	// SubjectField is the field of the user object that holds a stable id, never a name
	// the person can change. Default "id".
	SubjectField string
	// NameField is what to show. Default "name"; when the field is empty the login is used.
	NameField string
	// DirectoryField is the field of the user object that a SCIM directory knows the
	// person by. Empty means none: the directory is asked by the provider's id, which no
	// SCIM name equals. A login or an email is a name the person can change.
	DirectoryField string
	// GroupField names the field of each element of the groups list that holds the
	// group's name, for a generic provider whose list is of objects. Elements that are
	// strings are used whole.
	GroupField string

	Label      string
	HTTPClient *http.Client
	// TrustForwardedFor reads a client's address from X-Forwarded-For, for the limit
	// on how fast one address may start a sign-in. Only behind a proxy that
	// overwrites the header.
	TrustForwardedFor bool
}

const (
	oauth2Cookie = "__Host-nitpick_oauth2"
	// maxAPIBody bounds what the user and group APIs may send. They are the
	// provider's, but the provider is not the server's code.
	maxAPIBody  = 1 << 20
	maxGroups   = 1000
	maxPages    = 10
	maxNameLen  = 200
	maxKeyLen   = 255
	maxGroupLen = 255
)

// OAuth2 signs people in with an OAuth 2.0 provider using the authorization code flow
// with PKCE.
type OAuth2 struct {
	cfg   OAuth2Config
	oauth *oauth2.Config
	flows *flows
	log   *slog.Logger
	label string
	// callbackTimeout bounds one whole callback: the code exchange, the user request and
	// every page of groups. Each request has its own timeout, which alone would let a slow
	// provider hold a handler for minutes.
	callbackTimeout time.Duration
	// namespace prefixes a subject so ids from different providers cannot collide.
	namespace string
}

// NewOAuth2 checks the configuration and builds the flow. Every endpoint must be
// https: a code and a token sent in the clear are a credential for anyone on the
// path.
func NewOAuth2(cfg OAuth2Config, log *slog.Logger) (*OAuth2, error) {
	if log == nil {
		log = slog.Default()
	}
	if err := applyPreset(&cfg); err != nil {
		return nil, err
	}
	if cfg.ClientID == "" || cfg.RedirectURL == "" {
		return nil, errors.New("oauth2 needs a client id and a redirect url")
	}
	for name, u := range map[string]string{"auth_url": cfg.AuthURL, "token_url": cfg.TokenURL, "user_url": cfg.UserURL, "redirect_url": cfg.RedirectURL} {
		if err := requireHTTPS(name, u); err != nil {
			return nil, err
		}
	}
	if cfg.GroupsURL != "" {
		if err := requireHTTPS("groups_url", cfg.GroupsURL); err != nil {
			return nil, err
		}
	}
	if cfg.SubjectField == "" {
		cfg.SubjectField = "id"
	}
	if cfg.NameField == "" {
		cfg.NameField = "name"
	}
	label := cfg.Label
	if label == "" {
		label = "OAuth 2.0"
		if cfg.Preset != "" {
			label = strings.ToUpper(cfg.Preset[:1]) + cfg.Preset[1:]
		}
	}
	userURL, _ := url.Parse(cfg.UserURL)
	ns := cfg.Preset
	if ns == "" {
		ns = userURL.Host
	}
	return &OAuth2{
		cfg: cfg,
		oauth: &oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: cfg.RedirectURL, Scopes: cfg.Scopes,
			Endpoint: oauth2.Endpoint{AuthURL: cfg.AuthURL, TokenURL: cfg.TokenURL, AuthStyle: oauth2.AuthStyleInParams},
		},
		flows:           newFlows(10_000),
		log:             log,
		label:           label,
		namespace:       ns,
		callbackTimeout: 30 * time.Second,
	}, nil
}

func requireHTTPS(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("oauth2: %s is not a URL", name)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("oauth2: %s must be an https URL, since a code and a token cross it", name)
	}
	return nil
}

// applyPreset fills what a known provider fixes and leaves what the operator set.
func applyPreset(c *OAuth2Config) error {
	set := func(dst *string, v string) {
		if *dst == "" {
			*dst = v
		}
	}
	base := strings.TrimRight(c.BaseURL, "/")
	switch c.Preset {
	case "":
		return nil
	case "github":
		web, api := "https://github.com", "https://api.github.com"
		if base != "" {
			web, api = base, base+"/api/v3"
		}
		set(&c.AuthURL, web+"/login/oauth/authorize")
		set(&c.TokenURL, web+"/login/oauth/access_token")
		set(&c.UserURL, api+"/user")
		if len(c.Scopes) == 0 {
			c.Scopes = []string{"read:user", "read:org"}
		}
	case "gitlab":
		root := "https://gitlab.com"
		if base != "" {
			root = base
		}
		set(&c.AuthURL, root+"/oauth/authorize")
		set(&c.TokenURL, root+"/oauth/token")
		set(&c.UserURL, root+"/api/v4/user")
		set(&c.GroupsURL, root+"/api/v4/groups?min_access_level=10")
		set(&c.GroupField, "full_path")
		if len(c.Scopes) == 0 {
			c.Scopes = []string{"read_user", "read_api"}
		}
	default:
		return fmt.Errorf("oauth2: %q is not a preset: use github, gitlab or none", c.Preset)
	}
	return nil
}

// ID implements server.Provider.
func (o *OAuth2) ID() string { return "oauth2" }

// Label implements server.Provider.
func (o *OAuth2) Label() string { return o.label }

// Form implements server.Provider.
func (o *OAuth2) Form() server.LoginForm { return server.FormRedirect }

// CrossSitePosts implements server.Provider. The callback is a GET.
func (o *OAuth2) CrossSitePosts() []string { return nil }

// Mount implements server.Provider.
func (o *OAuth2) Mount(mux *http.ServeMux, host server.Host) {
	o.flows.use(host.State(), func(op string, err error) { o.log.Error("oauth2: "+op, "error", err) })
	mux.HandleFunc("GET /auth/oauth2/login", func(w http.ResponseWriter, r *http.Request) { o.login(w, r) })
	mux.HandleFunc("GET /auth/oauth2/callback", func(w http.ResponseWriter, r *http.Request) { o.callback(w, r, host) })
}

func (o *OAuth2) login(w http.ResponseWriter, r *http.Request) {
	if !o.flows.admit(r.Context(), server.ClientAddress(r, o.cfg.TrustForwardedFor)) {
		tooManyStarts(w)
		return
	}
	verifier := oauth2.GenerateVerifier()
	binding, err := bindCookie(w, oauth2Cookie, "/", http.SameSiteLaxMode)
	if err != nil {
		http.Error(w, "could not start the sign-in", http.StatusInternalServerError)
		return
	}
	state, err := o.flows.put(r.Context(), &flow{binding: binding, verifier: verifier, next: r.URL.Query().Get("next")})
	if err != nil {
		http.Error(w, "could not start the sign-in", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, o.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

func (o *OAuth2) callback(w http.ResponseWriter, r *http.Request, host server.Host) {
	q := r.URL.Query()
	// The flow is taken first, so whatever happens next this state is spent.
	fl, ok := o.flows.take(r.Context(), q.Get("state"))
	if !ok {
		o.fail(w, r, host, "unknown or expired state")
		return
	}
	if !bound(r, oauth2Cookie, fl.binding) {
		o.fail(w, r, host, "the sign-in was not started by this browser")
		return
	}
	if e := q.Get("error"); e != "" {
		o.fail(w, r, host, "the provider refused the sign-in: "+e)
		return
	}
	code := q.Get("code")
	if code == "" {
		o.fail(w, r, host, "no authorization code")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), o.callbackTimeout)
	defer cancel()
	if o.cfg.HTTPClient != nil {
		ctx = context.WithValue(ctx, oauth2.HTTPClient, o.cfg.HTTPClient)
	}
	token, err := o.oauth.Exchange(ctx, code, oauth2.VerifierOption(fl.verifier))
	if err != nil {
		o.fail(w, r, host, "the code exchange failed: "+err.Error())
		return
	}
	// The token is added to every request this client makes, redirects included, so a
	// redirect is refused: it could name another host, and the token would go with it.
	client := &http.Client{
		Transport:     o.oauth.Client(ctx, token).Transport,
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	var user map[string]any
	if err := getJSON(ctx, client, o.cfg.UserURL, &user); err != nil {
		o.fail(w, r, host, "the user API failed: "+err.Error())
		return
	}
	subject := fieldString(user, o.cfg.SubjectField)
	if subject == "" || len(subject) > maxKeyLen {
		o.fail(w, r, host, "the user API gave no usable id in "+o.cfg.SubjectField)
		return
	}
	groups, err := o.groups(ctx, client)
	if err != nil {
		// A person whose groups could not be read must not be signed in with fewer
		// than they have and a role rule that denies by group not applying.
		o.fail(w, r, host, "the groups could not be read: "+err.Error())
		return
	}
	directory := ""
	if field := o.directoryField(); field != "" {
		directory = fieldString(user, field)
		if len(directory) > maxKeyLen {
			directory = ""
		}
		if directory == "" {
			// The person is signed in as before and the directory is asked by their
			// subject, which no SCIM name equals. Say so, by field and never by value.
			o.log.Warn("oauth2 sign-in has no directory key, so SCIM cannot match this person",
				"field", field, "subject", o.namespace+"#"+subject)
		}
	}
	name := fieldString(user, o.cfg.NameField)
	if name == "" {
		name = fieldString(user, "login")
	}
	if len(name) > maxNameLen {
		name = name[:maxNameLen]
	}
	host.SignIn(w, r, server.Identity{
		Provider: o.ID(), Subject: o.namespace + "#" + subject, Name: name, Groups: groups, DirectoryKey: directory,
	}, fl.next)
}

func (o *OAuth2) directoryField() string { return o.cfg.DirectoryField }

// fail answers a refused sign-in. The reason goes to the log, not to the person.
func (o *OAuth2) fail(w http.ResponseWriter, r *http.Request, host server.Host, reason string) {
	o.log.Warn("oauth2 sign-in refused", "reason", reason)
	host.LoginFailed(w, r, http.StatusUnauthorized, "Sign-in with "+o.label+" did not complete. Try again.")
}

// getJSON reads a JSON document from an API, within a size limit.
func getJSON(ctx context.Context, c *http.Client, rawURL string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", req.URL.Host, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBody+1))
	if err != nil {
		return err
	}
	if len(body) > maxAPIBody {
		return fmt.Errorf("%s sent more than %d bytes", req.URL.Host, maxAPIBody)
	}
	// A number read as a float64 is rounded past 2^53, which would make two people's ids one.
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s sent something that is not the expected JSON", req.URL.Host)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s sent more than one JSON value", req.URL.Host)
	}
	return nil
}

// fieldString reads a field as text. A number must be a 64-bit integer written as one; a
// fraction, an exponent or a larger number gives "", since no two spellings of an id may
// be read as different people, nor two ids as one.
func fieldString(m map[string]any, field string) string {
	switch v := m[field].(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		if n, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return strconv.FormatInt(n, 10)
		}
		if n, err := strconv.ParseUint(v.String(), 10, 64); err == nil {
			return strconv.FormatUint(n, 10)
		}
	}
	return ""
}

// groups lists the person's groups. GitHub has two calls, organisations and teams;
// every other provider has the one list its groups URL gives.
func (o *OAuth2) groups(ctx context.Context, c *http.Client) ([]string, error) {
	var out []string
	var cut bool
	var err error
	if o.cfg.Preset == "github" {
		out, cut, err = o.githubGroups(ctx, c)
	} else {
		out, cut, err = o.listedGroups(ctx, c)
	}
	if err != nil {
		return nil, err
	}
	// A list that was cut off, or that holds a name too long to keep, means the person has
	// groups that were not read. A role rule that denies by one of them would not apply.
	if cut || len(out) >= maxGroups {
		return nil, fmt.Errorf("the person has groups this server cannot read in full: more than %d, or a name over %d characters", maxGroups, maxGroupLen)
	}
	return dedupe(out), nil
}

// listedGroups reads the one groups list a provider other than GitHub gives.
func (o *OAuth2) listedGroups(ctx context.Context, c *http.Client) ([]string, bool, error) {
	if o.cfg.GroupsURL == "" {
		return nil, false, nil
	}
	var out []string
	cut := false
	// objects and named count the elements that are objects and the ones that gave a
	// name. A list of objects where none did means group_field is unset or wrong, and
	// every person would be read as having no groups.
	objects, named := 0, 0
	for page := 1; page <= maxPages; page++ {
		var list []any
		if err := getJSON(ctx, c, withPage(o.cfg.GroupsURL, page), &list); err != nil {
			return nil, false, err
		}
		// The list ends at an empty page. A short page is not the end: a provider may cap
		// the page size below the one asked for, or ignore it, and stopping at the first
		// short page would drop groups without a word.
		if len(list) == 0 {
			if objects > 0 && named == 0 {
				return nil, false, fmt.Errorf("the groups list holds objects and none has a %q field: check group_field", o.cfg.GroupField)
			}
			return out, cut, nil
		}
		for _, e := range list {
			var long bool
			switch g := e.(type) {
			case string:
				out, long = appendGroup(out, g)
			case map[string]any:
				objects++
				name := fieldString(g, o.cfg.GroupField)
				if name != "" {
					named++
				}
				out, long = appendGroup(out, name)
			}
			cut = cut || long
		}
		if len(out) >= maxGroups {
			break
		}
	}
	// No empty page was reached within the limit, so there may be more.
	return out, true, nil
}

const pageSize = 100

// appendGroup adds a group name. An empty name is not a group and is skipped. A name too
// long to keep is a group the person has, so it is reported and the caller refuses the
// sign-in: leaving it out would sign them in with fewer groups than they hold.
func appendGroup(out []string, g string) (list []string, tooLong bool) {
	if len(g) > maxGroupLen {
		return out, true
	}
	if g == "" || len(out) >= maxGroups {
		return out, false
	}
	return append(out, g), false
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := in[:0]
	for _, g := range in {
		if !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	return out
}

// withPage is the URL for one page of a list, asked for at the size this code reads.
func withPage(base string, page int) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	q := u.Query()
	q.Set("per_page", strconv.Itoa(pageSize))
	q.Set("page", strconv.Itoa(page))
	u.RawQuery = q.Encode()
	return u.String()
}

// githubGroups returns the organisations the person belongs to, as "org", and their
// teams, as "org/team". Both are matched by a role rule's group.
func (o *OAuth2) githubGroups(ctx context.Context, c *http.Client) ([]string, bool, error) {
	u, err := url.Parse(o.cfg.UserURL)
	if err != nil {
		return nil, false, err
	}
	var out []string
	cut := false
	for page := 1; page <= maxPages; page++ {
		var orgs []struct {
			Login string `json:"login"`
		}
		if err := getJSON(ctx, c, withPage(u.String()+"/orgs", page), &orgs); err != nil {
			return nil, false, err
		}
		for _, org := range orgs {
			var long bool
			out, long = appendGroup(out, org.Login)
			cut = cut || long
		}
		if len(orgs) == 0 {
			break
		}
		cut = cut || page == maxPages
	}
	for page := 1; page <= maxPages; page++ {
		var teams []struct {
			Slug string `json:"slug"`
			Org  struct {
				Login string `json:"login"`
			} `json:"organization"`
		}
		if err := getJSON(ctx, c, withPage(u.String()+"/teams", page), &teams); err != nil {
			return nil, false, err
		}
		for _, t := range teams {
			if t.Org.Login != "" && t.Slug != "" {
				var long bool
				out, long = appendGroup(out, t.Org.Login+"/"+t.Slug)
				cut = cut || long
			}
		}
		if len(teams) == 0 {
			break
		}
		cut = cut || page == maxPages
	}
	return out, cut, nil
}
