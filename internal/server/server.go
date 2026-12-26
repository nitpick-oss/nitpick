package server

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server/settings"
	"github.com/nitpick-oss/nitpick/internal/server/state"
)

// Config is everything a server is built from.
type Config struct {
	// Components are the enabled components. A component that is not here mounts
	// nothing, so its routes are 404.
	Components []Component

	// Providers are the ways to sign in. With none, there is no UI: /ui/ and
	// /auth/ are 404, and only the components' own authentication works.
	Providers []Provider

	// Roles maps an identity to the roles it holds.
	Roles *RoleMap

	// Rules adds role rules kept outside the configuration. They are read on each request.
	Rules RuleSource

	// Directory is a provisioning feed. It can refuse a person, add groups and end
	// sessions. Nil means there is none.
	Directory Directory

	// Audit keeps the audit trail. Nil keeps none.
	Audit Auditor

	// Onboarding handles single-use invite links and password resets. Nil disables those routes.
	Onboarding Onboarding

	// TrustForwardedFor reads a client's address from X-Forwarded-For for the limits on
	// self-service requests. Set it only where a proxy writes the header. See ClientAddress.
	TrustForwardedFor bool

	Sessions SessionConfig
	Logger   *slog.Logger

	// ForgeURL is the address of the forge the pages link to, such as
	// https://github.example.com for a GitHub Enterprise server. Empty is github.com. See
	// ForgeURL for what is accepted.
	ForgeURL string

	// Assets is the built UI. Nil uses the assets embedded in the binary, which
	// are present only when the UI was built.
	Assets fs.FS

	// State is the memory the server's replicas share: sessions, the CSRF key, and what
	// sign-in providers keep between a redirect and its answer. A server with none has no
	// way to hold a login, and New refuses it. Nil builds one over DB.
	State *state.Store
	DB    *database.DB
}

// Models are the tables the server keeps, for the migration.
func Models() []any { return append(state.Models(), settings.Models()...) }

// Server is the composed handler.
type Server struct {
	components []Component
	providers  []Provider
	roles      *RoleMap
	access     *access
	audit      Auditor
	onboarding Onboarding
	sessions   *Sessions
	state      *state.Store
	csrf       *CSRF
	log        *slog.Logger
	mux        *http.ServeMux
	assets     *assets
	crossSite  map[string]bool
	tmpl       *template.Template

	throttleMu sync.Mutex
	throttle   map[string]*throttled
	forge      string // where pull request links point, checked by ForgeURL

	trustForwardedFor bool
	background        *background
}

// New validates the configuration and builds the handler. It refuses what would
// otherwise fail at the first request: a route outside its component's
// prefixes, two components on one path, a role rule that matches everyone.
func New(cfg Config) (*Server, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Roles == nil {
		cfg.Roles = &RoleMap{}
	}
	if cfg.State == nil {
		if cfg.DB == nil {
			return nil, errors.New("a server needs a database to keep its sessions in")
		}
		cfg.State = state.New(cfg.DB)
	}
	forge, err := ForgeURL(cfg.ForgeURL)
	if err != nil {
		return nil, fmt.Errorf("the forge address: %w", err)
	}
	csrf, err := NewCSRF(context.Background(), cfg.State)
	if err != nil {
		return nil, fmt.Errorf("the CSRF key: %w", err)
	}
	s := &Server{
		components: cfg.Components,
		providers:  cfg.Providers,
		roles:      cfg.Roles,
		access:     &access{roles: cfg.Roles, rules: cfg.Rules, directory: cfg.Directory},
		audit:      cfg.Audit,
		onboarding: cfg.Onboarding,
		sessions:   NewSessions(cfg.State, cfg.Sessions),
		state:      cfg.State,
		csrf:       csrf,
		forge:      forge,
		log:        cfg.Logger,
		mux:        http.NewServeMux(),
		crossSite:  map[string]bool{},

		trustForwardedFor: cfg.TrustForwardedFor,
		background:        newBackground(),
	}
	var declared []Role
	for _, c := range cfg.Components {
		if d, ok := c.(RoleDeclarer); ok {
			declared = append(declared, d.Roles()...)
		}
	}
	if err := cfg.Roles.Check(declared); err != nil {
		return nil, err
	}
	s.sessions.OnError = func(op string, err error) { s.log.Error("sessions: "+op, "error", err) }
	s.assets = loadAssets(cfg.Assets)
	if err := s.mount(); err != nil {
		return nil, err
	}
	return s, nil
}

// Sessions is the session store, for a test or an operator tool to inspect.
func (s *Server) Sessions() *Sessions { return s.sessions }

// State is the shared memory sign-in providers keep their in-progress sign-ins in.
func (s *Server) State() *state.Store { return s.state }

// Close stops taking background work, such as a password reset email, and waits for what
// has started. When ctx ends first, that work is cancelled and ctx's error returned. Call
// it after the HTTP server has stopped and before the database is closed.
func (s *Server) Close(ctx context.Context) error { return s.background.close(ctx) }

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.protect(s.mux).ServeHTTP(w, r)
}

func (s *Server) mount() (err error) {
	// ServeMux panics on a pattern it cannot register. A bad component must be
	// an error from New, not a crash of the process.
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("mount: %v", rec)
		}
	}()

	names := map[string]bool{}
	var owned []string
	for _, c := range s.components {
		name := c.Name()
		if name == "" || names[name] {
			return fmt.Errorf("component name %q is empty or repeated", name)
		}
		names[name] = true
		for _, p := range c.Prefixes() {
			if !strings.HasPrefix(p, "/") || !strings.HasSuffix(p, "/") || p == "/" {
				return fmt.Errorf("component %s: prefix %q must begin and end with /, and not be /", name, p)
			}
			for _, o := range owned {
				if strings.HasPrefix(p, o) || strings.HasPrefix(o, p) {
					return fmt.Errorf("component %s: prefix %s overlaps %s", name, p, o)
				}
			}
			owned = append(owned, p)
		}
		for _, r := range c.Routes() {
			if err := s.mountRoute(c, r); err != nil {
				return err
			}
		}
	}

	s.mux.HandleFunc("GET /healthz", s.health)
	s.mux.HandleFunc("HEAD /healthz", s.health)

	if len(s.providers) > 0 {
		if err := s.mountUI(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) mountRoute(c Component, r Route) error {
	if r.Handler == nil {
		return fmt.Errorf("component %s: route %q has no handler", c.Name(), r.Pattern)
	}
	path := r.Pattern
	if _, rest, ok := strings.Cut(r.Pattern, " "); ok {
		path = rest
	}
	// Under a prefix, or the prefix itself without its closing slash: a prefix of
	// "/v1/records/" owns "/v1/records" as well as what is beneath it, as the
	// collection of the things it holds.
	under := false
	for _, p := range c.Prefixes() {
		if strings.HasPrefix(path, p) || path == strings.TrimSuffix(p, "/") {
			under = true
		}
	}
	if !under {
		return fmt.Errorf("component %s: route %q is outside its prefixes %v", c.Name(), r.Pattern, c.Prefixes())
	}
	handler := r.Handler
	if r.Need != "" {
		handler = s.requireRole(r.Need, handler)
	}
	s.mux.Handle(r.Pattern, handler)
	return nil
}

// requireRole is the check a route that names a role gets. The handler does not
// run for a request without a session or without the role.
func (s *Server) requireRole(need Role, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := IdentityFrom(r.Context())
		if !ok {
			http.Error(w, "sign in required", http.StatusUnauthorized)
			return
		}
		if !id.Has(need) {
			http.Error(w, "this account lacks the "+string(need)+" role", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// protect is the layer every request passes through: security headers, the
// session, and CSRF for what changes state.
func (s *Server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)

		// ServeMux answers a path it would clean with a redirect that keeps the
		// method and the body, so a client that follows it performs the request on
		// a path the server never received. Refusing it here keeps every route's
		// path exactly what the route says, and what a front proxy matched on.
		if unclean(r.URL.Path) {
			http.NotFound(w, r)
			return
		}

		if !s.boundForm(w, r) {
			return
		}

		// A request that carries an Authorization header is not checked for CSRF below, so
		// it does not get the cookie's session either: whoever sent it is who the header
		// says, or no one.
		var sess Session
		signedIn := false
		if r.Header.Get("Authorization") == "" {
			sess, signedIn = s.sessions.lookup(r)
		}
		secret := sess.CSRF
		if signedIn {
			// Roles are worked out again on each request. If that cannot be done, or the
			// person was switched off, the session counts as not there.
			res, err := s.access.resolve(r.Context(), sess.Identity, false)
			switch {
			case err != nil:
				s.log.Error("resolve access", "error", err)
				s.auditFault(r.Context(), "access", "the access check could not be read")
				signedIn = false
			case res.Denial != denyNone:
				s.sessions.drop(r.Context(), r)
				s.record(r.Context(), AuditEvent{Actor: actorOf(sess.Identity), Action: "session", Outcome: "denied", Detail: string(res.Denial)})
				signedIn = false
			default:
				r = r.WithContext(withIdentity(r.Context(), res.Identity))
			}
		}

		// A cookie authorises this request, so another site can ask for it with a form.
		if signedIn && !safeMethod(r.Method) && !s.crossSite[r.URL.Path] {
			if !sameOrigin(r) || !s.csrf.Valid(r, secret) {
				http.Error(w, "the request did not come from this site", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// maxCrossSiteBody bounds a form another site's page posts here, which is a SAML response:
// a signed assertion with the person's groups, encoded, is far larger than our own forms.
const maxCrossSiteBody = 1 << 20

// boundForm caps the body of a request to the sign-in and UI pages before anything parses
// it, and reports false when it has refused one that already says it is too large. The
// cap is below what the multipart parser keeps in memory, so no form reaches the disk.
func (s *Server) boundForm(w http.ResponseWriter, r *http.Request) bool {
	if safeMethod(r.Method) || r.Body == nil ||
		(!strings.HasPrefix(r.URL.Path, "/auth/") && !strings.HasPrefix(r.URL.Path, "/ui/")) {
		return true
	}
	limit := int64(maxFormBody)
	if s.crossSite[r.URL.Path] {
		limit = maxCrossSiteBody
	}
	if r.ContentLength > limit {
		w.Header().Set("Connection", "close")
		http.Error(w, "the form is too large", http.StatusRequestEntityTooLarge)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	return true
}

// unclean reports a path with an empty, "." or ".." segment. One trailing slash
// is not unclean: a subtree route ends in it.
func unclean(p string) bool {
	segments := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, seg := range segments {
		switch {
		case seg == "." || seg == "..":
			return true
		case seg == "" && i != len(segments)-1:
			return true
		}
	}
	return false
}

// setSecurityHeaders applies to every response, not only pages: a record's JSON
// is as capable of being sniffed as HTML as a page is.
func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	// same-origin strips Referer on cross-origin navigations and downgrades so
	// invite and reset tokens never leave this site, while letting browsers send
	// the real Origin on same-origin form posts (no-referrer forces Origin: null).
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Content-Security-Policy", ContentSecurityPolicy)
}

// ContentSecurityPolicy allows nothing but this site's own scripts and styles,
// and no frame, base tag or form target elsewhere. There is no inline script and
// no external request, so text that gets into a page unescaped still cannot run.
const ContentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; " +
	"connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// health reports every enabled component. The detail of a failure goes to the
// log: it can name a directory or a host, and the probe has no token.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	ok := true
	lines := make([]string, 0, len(s.components))
	for _, c := range s.components {
		if err := c.Health(ctx); err != nil {
			ok = false
			s.log.Error("component unhealthy", "component", c.Name(), "error", err)
			lines = append(lines, c.Name()+": fail")
			continue
		}
		lines = append(lines, c.Name()+": ok")
	}
	sort.Strings(lines)
	status, head := http.StatusOK, "ok"
	if !ok {
		status, head = http.StatusServiceUnavailable, "unhealthy"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = fmt.Fprintf(w, "%s\n%s", head, strings.Join(lines, "\n"))
	if len(lines) > 0 {
		_, _ = fmt.Fprintln(w)
	}
}

// safeNext keeps a post-login redirect on this site. Anything that is not a
// path under the UI becomes the UI home: a sign-in that could be sent anywhere is
// an open redirect with a trusted-looking origin. Requiring the "/ui/" prefix
// refuses a scheme, a host, "//" and "/\\"; what is left to refuse is a
// character a header or a parser could read differently.
func safeNext(next string) string {
	const home = "/ui/"
	if !strings.HasPrefix(next, "/ui/") && next != "/ui" {
		return home
	}
	if strings.ContainsFunc(next, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return home
	}
	return next
}
