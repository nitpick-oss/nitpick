package insights

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// Role is what a machine token may do, and the one role a person needs to open
// the pages.
type Role string

// RoleWrite posts reviews and reads. RoleRead only reads. A signed-in person
// needs RoleView, which only reads.
const (
	RoleWrite Role = "write"
	RoleRead  Role = "read"
	RoleView  Role = "insights"
)

// maxBody bounds one posted review: MaxFindings findings at their field limits
// fit well inside it.
const maxBody = 8 << 20

// Token is one machine credential, held as a hash.
type Token struct {
	Name string
	Role Role
	hash [32]byte
}

// NewToken builds a token from its secret.
func NewToken(name string, role Role, secret string) Token {
	return Token{Name: name, Role: role, hash: sha256.Sum256([]byte(secret))}
}

// TokenFromHash builds a token from the hex SHA-256 of its secret.
func TokenFromHash(name string, role Role, hexHash string) (Token, error) {
	raw, err := hex.DecodeString(hexHash)
	if err != nil || len(raw) != sha256.Size {
		return Token{}, errors.New("a token hash must be 64 hex characters")
	}
	t := Token{Name: name, Role: role}
	copy(t.hash[:], raw)
	return t, nil
}

// Component is the insights component of the nitpick server.
type Component struct {
	store  *Store
	tokens []Token
	// source finds tokens an administrator provisioned, after the ones given at
	// start-up. It may be nil.
	source server.TokenSource
	// oidc authenticates workload identity tokens (for example GitHub Actions OIDC).
	oidc     *server.OIDCAuthorizer
	log      *slog.Logger
	now      func() time.Time
	onReview func(context.Context, Review)
}

// Name of this component in a TokenSource, and in the configuration.
const componentName = "insights"

// WithTokens lets a TokenSource add credentials to the ones the component was built
// with, and returns the component.
func (c *Component) WithTokens(src server.TokenSource) *Component {
	c.source = src
	return c
}

// WithOIDC enables workload OIDC authentication on the insights component and
// returns the component.
func (c *Component) WithOIDC(auth *server.OIDCAuthorizer) *Component {
	c.oidc = auth
	return c
}

// NewComponent builds the component. With no tokens, every machine request is
// refused; people reach the pages and the read routes through a session.
func NewComponent(store *Store, tokens []Token, log *slog.Logger) *Component {
	if log == nil {
		log = slog.Default()
	}
	return &Component{store: store, tokens: tokens, log: log, now: time.Now}
}

// WithOnReview registers a callback invoked after a review is stored.
func (c *Component) WithOnReview(fn func(context.Context, Review)) *Component {
	c.onReview = fn
	return c
}

// Name implements server.Component.
func (c *Component) Name() string { return componentName }

// Roles implements server.RoleDeclarer.
func (c *Component) Roles() []server.Role { return []server.Role{server.Role(RoleView)} }

// Prefixes implements server.Component.
func (c *Component) Prefixes() []string { return []string{"/v1/reviews/", "/v1/insights/", "/mcp/"} }

// Health implements server.Component.
func (c *Component) Health(ctx context.Context) error {
	db, err := c.store.db.SQL()
	if err != nil {
		return fmt.Errorf("insights database: %w", err)
	}
	return db.PingContext(ctx)
}

// Routes implements server.Component. Each route takes its own machine
// authentication, and a session as the other way in.
func (c *Component) Routes() []server.Route {
	h := func(f http.HandlerFunc) http.Handler { return f }
	return []server.Route{
		{Pattern: "POST /v1/reviews", Handler: h(c.post)},
		{Pattern: "GET /v1/reviews", Handler: h(c.list)},
		{Pattern: "GET /v1/reviews/{id}", Handler: h(c.one)},
		{Pattern: "GET /v1/reviews/{id}/findings", Handler: h(c.reviewFindings)},
		{Pattern: "GET /v1/reviews/{id}/withheld", Handler: h(c.withheld)},
		{Pattern: "GET /v1/insights/overview", Handler: h(c.overview)},
		{Pattern: "GET /v1/insights/hotspots", Handler: h(c.hotspots)},
		{Pattern: "GET /v1/insights/repos", Handler: h(c.repos)},
		{Pattern: "GET /v1/insights/learnings", Handler: h(c.learnings)},
		{Pattern: "GET /v1/insights/auto-learnings", Handler: h(c.listAutoLearnings)},
		{Pattern: "POST /v1/insights/auto-learnings", Handler: h(c.syncAutoLearnings)},
		{Pattern: "POST /v1/insights/auto-learnings/{id}/revoke", Handler: h(c.revokeAutoLearning)},
		{Pattern: "GET /v1/insights/packages", Handler: h(c.listPackages)},
		{Pattern: "GET /v1/insights/vulnerabilities", Handler: h(c.listVulnerabilities)},
		{Pattern: "POST /v1/insights/inventory", Handler: h(c.syncInventory)},
		{Pattern: "GET /v1/insights/rules", Handler: h(c.listRules)},
		{Pattern: "POST /v1/insights/policies", Handler: h(c.syncPolicy)},
		{Pattern: "GET /v1/insights/relationships", Handler: h(c.listRelationships)},
		{Pattern: "POST /v1/insights/relationships", Handler: h(c.syncRelationships)},
		{Pattern: "GET /v1/insights/facets", Handler: h(c.facets)},
		{Pattern: "GET /v1/insights/findings", Handler: h(c.findings)},
		{Pattern: "GET /v1/insights/mcp", Handler: h(c.mcpInfo)},
		{Pattern: "/mcp/", Handler: c.mcpHandler()},
		{Pattern: "/mcp", Handler: c.mcpHandler()},
	}
}

// caller is who a request is: a token's name and role, or a signed-in person.
type caller struct {
	Name      string
	Write     bool
	RepoScope string
}

func oidcRepoScope(subject string) string {
	rest, ok := strings.CutPrefix(subject, "repo:")
	repo, _, hasContext := strings.Cut(rest, ":")
	owner, name, hasOwner := strings.Cut(repo, "/")
	if !ok || !hasContext || !hasOwner || owner == "" || name == "" || strings.Contains(name, "/") || hasControl(repo) || strings.TrimSpace(repo) != repo {
		return ""
	}
	return repo
}

func (who caller) canWriteRepo(repo string) bool {
	return who.Write && (who.RepoScope == "" || who.RepoScope == strings.TrimSpace(repo))
}

func (who caller) requireRepo(w http.ResponseWriter, repo string) bool {
	if !who.canWriteRepo(repo) {
		http.Error(w, "token cannot write insights for this repository", http.StatusForbidden)
		return false
	}
	return true
}

func (c *Component) authenticate(r *http.Request) (caller, bool) {
	if secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && secret != "" {
		sum := sha256.Sum256([]byte(secret))
		var who caller
		found := false
		for _, t := range c.tokens { // no early exit: time does not say which token matched
			if subtle.ConstantTimeCompare(t.hash[:], sum[:]) == 1 {
				who, found = caller{Name: t.Name, Write: t.Role == RoleWrite}, true
			}
		}
		if !found && c.source != nil {
			// A source that cannot answer refuses the request: a token that might be
			// good is not let in.
			tok, ok, err := c.source.LookupToken(r.Context(), componentName, sum)
			if err != nil {
				c.log.Error("insights: look up a provisioned token", "error", err)
			} else if ok && (Role(tok.Role) == RoleWrite || Role(tok.Role) == RoleRead) {
				who, found = caller{Name: tok.Name, Write: Role(tok.Role) == RoleWrite}, true
			}
		}
		if !found && c.oidc != nil {
			if sub, role, ok := c.oidc.Authenticate(r.Context(), componentName, secret); ok && (Role(role) == RoleWrite || Role(role) == RoleRead) {
				scope := oidcRepoScope(sub)
				who, found = caller{Name: "oidc:" + sub, Write: Role(role) == RoleWrite && scope != "", RepoScope: scope}, true
			}
		}
		return who, found
	}
	if id, ok := server.IdentityFrom(r.Context()); ok && id.Has(server.Role(RoleView)) {
		return caller{Name: id.Display()}, true
	}
	return caller{}, false
}

// need answers 401 or 403 and reports false when the request may not proceed.
func (c *Component) need(w http.ResponseWriter, r *http.Request, write bool) (caller, bool) {
	who, ok := c.authenticate(r)
	switch {
	case !ok:
		w.Header().Set("WWW-Authenticate", `Bearer realm="nitpick insights"`)
		http.Error(w, "missing or unknown token", http.StatusUnauthorized)
		return caller{}, false
	case write && !who.Write:
		http.Error(w, "this token may read but not post reviews", http.StatusForbidden)
		return caller{}, false
	}
	return who, true
}

// Submission is what `nitpick review -insights` posts: where the review ran, and
// the report `-format json` prints.
type Submission struct {
	Repo   string    `json:"repo"`
	Ref    string    `json:"ref,omitempty"`
	Commit string    `json:"commit,omitempty"`
	At     time.Time `json:"at,omitempty"`
	Report Report    `json:"report"`
}

// Report is the part of the JSON report this component reads. Fields it does not
// read are ignored, so the report can grow without breaking a poster.
type Report struct {
	Result   string          `json:"result"`
	Complete bool            `json:"complete"`
	Findings []Finding       `json:"findings"`
	Withheld json.RawMessage `json:"withheld,omitempty"`
	// IncompleteReasons is why Complete is false, as `-format json` prints it.
	IncompleteReasons []IncompleteReason `json:"incomplete_reasons,omitempty"`
	// Usage and ElapsedMS are what the review cost, as `-format json` prints them. Both are
	// optional: a poster that predates them sends neither, and the review keeps them unset.
	Usage     *postedUsage `json:"usage,omitempty"`
	ElapsedMS *int64       `json:"elapsed_ms,omitempty"`
	// Scope is how many files and added lines the run read, as `-format json` prints it.
	Scope *Scope `json:"scope,omitempty"`
	// CommentsPosted is how many inline comments were published to a forge.
	CommentsPosted *int `json:"comments_posted,omitempty"`
	// Learnings is the overlay the run held, as `-format json` prints it. A report with none leaves
	// the review's unset.
	Learnings *Learnings `json:"learnings,omitempty"`
	// Packages and Vulnerabilities are optional dependency/advisory snapshots reported alongside a review.
	Packages        []Package       `json:"packages,omitempty"`
	Vulnerabilities []Vulnerability `json:"vulnerabilities,omitempty"`
	// Policy is an optional redacted effective policy summary reported alongside a review.
	Policy *RepoPolicy `json:"policy,omitempty"`
}

// postedLearnings is the overlay the run reported, or nil when it reported none. A run with the
// overlay switched off prints a block with no state, and that is not an overlay of no entries.
func (r Report) postedLearnings() *Learnings {
	if r.Learnings == nil || r.Learnings.State == "" || r.Learnings.State == "disabled" {
		return nil
	}
	return r.Learnings
}

// postedUsage is the part of the report's usage block this component reads: whether every model
// call was metered, and the tokens each call used.
type postedUsage struct {
	Metered        bool `json:"metered"`
	TokensComplete bool `json:"tokens_complete"`
	Attempts       []struct {
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	} `json:"attempts"`
}

// tokens is the prompt and completion tokens over every call, or nil when they cannot be said:
// no meter, or a call whose usage was not reported. A partial sum is a lower bound and not the
// review's tokens, so it is not kept.
func (u *postedUsage) tokens() *int {
	if u == nil || !u.Metered || !u.TokensComplete {
		return nil
	}
	n := 0
	for _, a := range u.Attempts {
		if a.Usage == nil {
			return nil
		}
		n += a.Usage.PromptTokens + a.Usage.CompletionTokens
	}
	return &n
}

// withheldPosted is one entry of the report's withheld list, as `-format json` prints it:
// the finding's own fields, the check that dropped it and why.
type withheldPosted struct {
	Finding
	By      string `json:"withheld_by"`
	Reason  string `json:"reason"`
	Revised string `json:"revised"`
}

// Review turns a submission into a review for the store.
func (s Submission) Review(source string) Review {
	var entries []json.RawMessage
	if json.Unmarshal(s.Report.Withheld, &entries) != nil {
		entries = nil
	}
	// Each entry is read on its own, so one with a field of the wrong type is not
	// counted as readable and does not take the others with it. The count is of every
	// entry, read or not: it is how many findings were dropped.
	var listed []WithheldFinding
	for _, raw := range entries {
		var p withheldPosted
		if json.Unmarshal(raw, &p) == nil {
			listed = append(listed, WithheldFinding(p))
		}
	}
	return Review{
		Repo: s.Repo, Ref: s.Ref, Commit: s.Commit, At: s.At,
		Result: s.Report.Result, Complete: s.Report.Complete, Incomplete: s.Report.IncompleteReasons, Findings: s.Report.Findings,
		Withheld: len(entries), WithheldFindings: listed, Source: source,
		Tokens: s.Report.Usage.tokens(), DurationMS: s.Report.ElapsedMS, Scope: s.Report.Scope, CommentsPosted: s.Report.CommentsPosted, Learnings: s.Report.postedLearnings(),
	}
}

func (c *Component) post(w http.ResponseWriter, r *http.Request) {
	who, ok := c.need(w, r, true)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "the review is larger than "+strconv.Itoa(maxBody>>20)+" MiB", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "could not read the request", http.StatusBadRequest)
		return
	}
	var sub Submission
	if err := json.Unmarshal(body, &sub); err != nil {
		http.Error(w, "the body is not a review: "+err.Error(), http.StatusBadRequest)
		return
	}
	if !who.requireRepo(w, sub.Repo) {
		return
	}
	if who.RepoScope != "" {
		sub.Repo = who.RepoScope
	}
	kept, created, err := c.store.add(r.Context(), sub.Review(who.Name))
	switch {
	case errors.Is(err, ErrInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		c.log.Error("insights: keep a review", "error", err)
		http.Error(w, "the review could not be kept", http.StatusInternalServerError)
		return
	}
	if created && c.onReview != nil {
		c.onReview(r.Context(), kept)
	}
	c.recordReviewTelemetry(r.Context(), "review", kept, sub.Report)
	writeJSON(w, http.StatusCreated, map[string]any{"id": kept.ID, "findings": len(kept.Findings), "truncated": kept.Truncated})
}

func (c *Component) recordReviewTelemetry(ctx context.Context, source string, kept Review, rep Report) {
	if rep.Packages != nil || rep.Vulnerabilities != nil {
		if _, _, err := c.store.ReplaceRepoInventory(
			ctx, kept.Repo, kept.ID,
			rep.Packages, rep.Packages != nil,
			rep.Vulnerabilities, rep.Vulnerabilities != nil,
			kept.At,
		); err != nil {
			c.log.Warn("insights: update inventory from "+source, "repo", kept.Repo, "error", err)
		} else if rep.Packages != nil {
			if _, relErr := c.store.DeriveAndStoreRelationships(ctx, kept.Repo, rep.Packages, kept.At); relErr != nil {
				c.log.Warn("insights: derive relationships from "+source, "repo", kept.Repo, "error", relErr)
			}
		}
	}
	if rep.Policy != nil {
		pol := *rep.Policy
		pol.Repo = kept.Repo
		pol.ReviewID = kept.ID
		if _, err := c.store.UpsertRepoPolicy(ctx, pol, kept.At); err != nil {
			c.log.Warn("insights: update policy from "+source, "repo", kept.Repo, "error", err)
		}
	}
}

// parseQuery reads the window and repo every read route takes.
func (c *Component) parseQuery(r *http.Request) (Query, error) {
	q := Query{Now: c.now().UTC(), Days: 30, Repo: r.URL.Query().Get("repo")}
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > MaxDays {
			return q, fmt.Errorf("days must be a whole number from 1 to %d", MaxDays)
		}
		q.Days = n
	}
	return q, nil
}

// MaxDays is the longest window a query may ask for.
const MaxDays = 365

// ReviewRow is a review in a list: what a table shows without the findings.
type ReviewRow struct {
	ID       string    `json:"id"`
	Repo     string    `json:"repo"`
	Ref      string    `json:"ref,omitempty"`
	Commit   string    `json:"commit,omitempty"`
	Result   string    `json:"result"`
	At       time.Time `json:"at"`
	Complete bool      `json:"complete"`
	Findings int       `json:"findings"`
	Errors   int       `json:"errors"`
	Worst    string    `json:"worst,omitempty"`
	Withheld int       `json:"withheld,omitempty"`
}

func reviewRow(rv Review) ReviewRow {
	row := ReviewRow{ID: rv.ID, Repo: rv.Repo, Ref: rv.Ref, Commit: rv.Commit, Result: rv.Result, At: rv.At, Complete: rv.Complete, Findings: len(rv.Findings), Withheld: rv.Withheld}
	for _, f := range rv.Findings {
		if rank(f.Severity) >= rank("error") {
			row.Errors++
		}
		if rank(f.Severity) > rank(row.Worst) {
			row.Worst = f.Severity
		}
	}
	return row
}

var reviewSorts = sortSpec{allowed: []string{"at", "repo", "findings", "errors", "result"}, def: "at", defDesc: true}

// Reviews lists the reviews of a window, filtered, searched, sorted and paged.
// complete is "", "true" or "false".
func (c *Component) reviewList(v *View, q Query, p ListParams, complete string) Paged[ReviewRow] {
	from, _ := q.window()
	var rows []ReviewRow
	for _, rv := range v.Reviews(Filter{Repo: q.Repo, Since: from, Until: q.Now}) {
		row := reviewRow(rv)
		if complete != "" && strconv.FormatBool(row.Complete) != complete {
			continue
		}
		if !contains(p.Q, row.Repo, row.Ref, row.Commit, row.Result) {
			continue
		}
		rows = append(rows, row)
	}
	sortRows(rows, p, map[string]func(a, b ReviewRow) int{
		"at":       func(a, b ReviewRow) int { return a.At.Compare(b.At) },
		"repo":     func(a, b ReviewRow) int { return strings.Compare(a.Repo, b.Repo) },
		"findings": func(a, b ReviewRow) int { return a.Findings - b.Findings },
		"errors":   func(a, b ReviewRow) int { return a.Errors - b.Errors },
		"result":   func(a, b ReviewRow) int { return strings.Compare(a.Result, b.Result) },
	})
	return paginate(rows, p)
}

// view loads the window a query asks about, or answers 500 and says why in the
// log. ok is false when it has answered. A read that fails is an error and not an
// empty page: a dashboard that quietly shows nothing looks like a team with no
// findings.
func (c *Component) view(w http.ResponseWriter, r *http.Request, q Query) (*View, bool) {
	v, err := c.store.View(r.Context(), q)
	if errors.Is(err, ErrInvalid) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil, false
	}
	if err != nil {
		c.log.Error("insights: read reviews", "error", err)
		http.Error(w, "the reviews could not be read", http.StatusInternalServerError)
		return nil, false
	}
	return v, true
}

// listRequest authenticates a read route and reads the window and the list
// parameters, answering 401, 403 or 400 itself when it cannot. ok is false when it
// has answered.
func (c *Component) listRequest(w http.ResponseWriter, r *http.Request, spec sortSpec) (q Query, p ListParams, ok bool) {
	if _, ok := c.need(w, r, false); !ok {
		return q, p, false
	}
	q, err := c.parseQuery(r)
	if err == nil {
		p, err = parseList(r, spec)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return q, p, false
	}
	return q, p, true
}

func (c *Component) list(w http.ResponseWriter, r *http.Request) {
	q, p, ok := c.listRequest(w, r, reviewSorts)
	if !ok {
		return
	}
	complete := r.URL.Query().Get("complete")
	if complete != "" && complete != "true" && complete != "false" {
		http.Error(w, "complete must be true or false", http.StatusBadRequest)
		return
	}
	v, ok := c.view(w, r, q)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, c.reviewList(v, q, p, complete))
}

func (c *Component) one(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	rv, ok, err := c.store.Review(r.Context(), r.PathValue("id"))
	if err != nil {
		c.log.Error("insights: read a review", "error", err)
		http.Error(w, "the review could not be read", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such review", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, detailOf(rv))
}

// reviewDetail is a review as the page of one review reads it: the counts and no findings.
// A review can hold hundreds, and they are read a page at a time with reviewFindings, so
// the payload does not grow with the review.
type reviewDetail struct {
	Review
	// Findings shadows the review's, which is always sent; this one is left out.
	Findings      []Finding `json:"findings,omitempty"`
	FindingsTotal int       `json:"findings_total"`
}

func detailOf(rv Review) reviewDetail {
	return reviewDetail{Review: rv, FindingsTotal: len(rv.Findings)}
}

// reviewFindings answers one page of the findings a review published, narrowed and ordered
// by the query.
func (c *Component) reviewFindings(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	p, err := parseFindings(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	page, ok, err := c.store.Findings(r.Context(), r.PathValue("id"), p)
	if err != nil {
		c.log.Error("insights: read the findings of a review", "error", err)
		http.Error(w, "the findings could not be read", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such review", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// withheld answers one page of the findings a review raised and a later check dropped.
func (c *Component) withheld(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	p, err := parseList(r, withheldSorts)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	page, ok, err := c.store.Withheld(r.Context(), r.PathValue("id"), p)
	if err != nil {
		c.log.Error("insights: read what a review dropped", "error", err)
		http.Error(w, "the findings could not be read", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no such review", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (c *Component) overview(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	q, err := c.parseQuery(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	v, ok := c.view(w, r, q)
	if !ok {
		return
	}
	bucket, ok := ParseBucket(r.URL.Query().Get("bucket"))
	if !ok {
		http.Error(w, "bucket must be day, week or month", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"overview": v.Overview(q),
		"prior":    v.PriorOverview(q),
		"series":   v.Bucketed(q, bucket),
		"bucket":   bucket,
		// The severities, least severe first, so a chart does not keep its own list.
		"severities": Severities,
	})
}

func (c *Component) facets(w http.ResponseWriter, r *http.Request) {
	if _, ok := c.need(w, r, false); !ok {
		return
	}
	q, err := c.parseQuery(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	v, ok := c.view(w, r, q)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, v.Facets(q))
}

var repoSorts = sortSpec{allowed: []string{"repo", "reviews", "findings", "errors", "last"}, def: "findings", defDesc: true}

func (c *Component) repos(w http.ResponseWriter, r *http.Request) {
	q, p, ok := c.listRequest(w, r, repoSorts)
	if !ok {
		return
	}
	v, ok := c.view(w, r, q)
	if !ok {
		return
	}
	var rows []RepoRow
	for _, row := range v.Repos(q) {
		if contains(p.Q, row.Repo) {
			rows = append(rows, row)
		}
	}
	sortRows(rows, p, map[string]func(a, b RepoRow) int{
		"repo":     func(a, b RepoRow) int { return strings.Compare(a.Repo, b.Repo) },
		"reviews":  func(a, b RepoRow) int { return a.Reviews - b.Reviews },
		"findings": func(a, b RepoRow) int { return a.Findings - b.Findings },
		"errors":   func(a, b RepoRow) int { return a.Errors - b.Errors },
		"last":     func(a, b RepoRow) int { return a.Last.Compare(b.Last) },
	})
	writeJSON(w, http.StatusOK, paginate(rows, p))
}

var learningSorts = sortSpec{allowed: []string{"repo", "at", "entries"}, def: "repo"}

// learnings answers the overlay each repository's newest review held, paged and searched like the
// other lists.
func (c *Component) learnings(w http.ResponseWriter, r *http.Request) {
	q, p, ok := c.listRequest(w, r, learningSorts)
	if !ok {
		return
	}
	v, ok := c.view(w, r, q)
	if !ok {
		return
	}
	var rows []LearningsRow
	for _, row := range v.LearningsByRepo(q) {
		if contains(p.Q, row.Repo) {
			rows = append(rows, row)
		}
	}
	sortRows(rows, p, map[string]func(a, b LearningsRow) int{
		"repo":    func(a, b LearningsRow) int { return strings.Compare(a.Repo, b.Repo) },
		"at":      func(a, b LearningsRow) int { return a.At.Compare(b.At) },
		"entries": func(a, b LearningsRow) int { return a.Total - b.Total },
	})
	writeJSON(w, http.StatusOK, paginate(rows, p))
}

var hotspotSorts = sortSpec{allowed: []string{"score", "findings", "path", "repo", "delta", "worst", "last"}, def: "score", defDesc: true}

func (c *Component) hotspots(w http.ResponseWriter, r *http.Request) {
	q, p, ok := c.listRequest(w, r, hotspotSorts)
	if !ok {
		return
	}
	trend := Trend(r.URL.Query().Get("trend"))
	if trend != "" && trend != TrendUp && trend != TrendDown && trend != TrendFlat {
		http.Error(w, "trend must be up, down or flat", http.StatusBadRequest)
		return
	}
	floor := r.URL.Query().Get("min_severity")
	if floor != "" && rank(floor) < 0 {
		http.Error(w, "min_severity must be one of "+strings.Join(Severities, ", "), http.StatusBadRequest)
		return
	}
	v, ok := c.view(w, r, q)
	if !ok {
		return
	}
	var rows []Hotspot
	for _, h := range v.Hotspots(q) {
		if trend != "" && h.Trend != trend || rank(h.Worst) < rank(floor) || !contains(p.Q, h.Path, h.Repo) {
			continue
		}
		rows = append(rows, h)
	}
	sortRows(rows, p, map[string]func(a, b Hotspot) int{
		"score":    func(a, b Hotspot) int { return cmpFloat(a.Score, b.Score) },
		"findings": func(a, b Hotspot) int { return a.Findings - b.Findings },
		"path":     func(a, b Hotspot) int { return strings.Compare(a.Path, b.Path) },
		"repo":     func(a, b Hotspot) int { return strings.Compare(a.Repo, b.Repo) },
		"delta":    func(a, b Hotspot) int { return a.Delta - b.Delta },
		"worst":    func(a, b Hotspot) int { return rank(a.Worst) - rank(b.Worst) },
		"last":     func(a, b Hotspot) int { return a.Last.Compare(b.Last) },
	})
	writeJSON(w, http.StatusOK, paginate(rows, p))
}

var findingSorts = sortSpec{allowed: []string{"at", "severity", "path", "repo", "class", "title"}, def: "at", defDesc: true}

func (c *Component) findings(w http.ResponseWriter, r *http.Request) {
	q, p, ok := c.listRequest(w, r, findingSorts)
	if !ok {
		return
	}
	v := r.URL.Query()
	fq := FindingQuery{Query: q, Path: v.Get("path"), Class: v.Get("class"), MinSeverity: v.Get("min_severity"), Q: p.Q}
	if fq.MinSeverity != "" && rank(fq.MinSeverity) < 0 {
		http.Error(w, "min_severity must be one of "+strings.Join(Severities, ", "), http.StatusBadRequest)
		return
	}
	view, ok := c.view(w, r, q)
	if !ok {
		return
	}
	rows := view.AllFindings(fq)
	sortRows(rows, p, map[string]func(a, b FindingRow) int{
		"at":       func(a, b FindingRow) int { return a.At.Compare(b.At) },
		"severity": func(a, b FindingRow) int { return rank(a.Severity) - rank(b.Severity) },
		"path":     func(a, b FindingRow) int { return strings.Compare(a.Path, b.Path) },
		"repo":     func(a, b FindingRow) int { return strings.Compare(a.Repo, b.Repo) },
		"class":    func(a, b FindingRow) int { return strings.Compare(a.Class, b.Class) },
		"title":    func(a, b FindingRow) int { return strings.Compare(a.Title, b.Title) },
	})
	writeJSON(w, http.StatusOK, paginate(rows, p))
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
