// Package insights keeps the reviews that nitpick runs report to a server, and
// answers the questions a team asks of them: how many findings, in which repos,
// and which files keep producing them.
//
// It is a component of the nitpick server. Reviews are posted by `nitpick
// review -insights`, kept in a SQL database, and analysed in memory over the window a
// request asks about (see View).
package insights

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/redact"
)

// Limits on what one review may bring. They bound memory and the width of a page
// more than they judge the review.
const (
	MaxFindings = 500
	maxRepo     = 200
	maxPath     = 500
	maxText     = 4000
	maxSkew     = 5 * time.Minute
)

// severityScale is the one list of severities, least severe first, with what a
// finding of each adds to a file's hotspot score. The spacing is deliberate: one
// critical outranks several nits, but not a pile of errors.
var severityScale = []struct {
	name   string
	weight float64
}{{"nit", 0.25}, {"info", 0.5}, {"warning", 1}, {"error", 3}, {"critical", 8}}

// Severities lists the accepted values, least severe first.
var Severities = func() []string {
	names := make([]string, len(severityScale))
	for i, s := range severityScale {
		names[i] = s.name
	}
	return names
}()

var severityWeight = func() map[string]float64 {
	w := make(map[string]float64, len(severityScale))
	for _, s := range severityScale {
		w[s.name] = s.weight
	}
	return w
}()

// Finding is one published finding, in the shape `review -format json` prints.
type Finding struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	EndLine   int    `json:"end_line,omitempty"`
	Severity  string `json:"severity"`
	Class     string `json:"class"`
	Category  string `json:"category,omitempty"`
	Title     string `json:"title"`
	Rationale string `json:"rationale,omitempty"`
	// Unresolved is why no check settled the finding, and is empty for one that was. A
	// complete review can still hold a finding no expert decided about.
	Unresolved string `json:"unresolved,omitempty"`
}

// WithheldFinding is a finding the reviewer raised and a later check dropped before it
// was posted, with the check that dropped it and why. It is kept so a reader can see what
// was not posted and judge whether the check was right.
type WithheldFinding struct {
	Finding
	// By names the check that dropped it, as the review client names it.
	By string `json:"by"`
	// Reason is what that check said, which is what lets a reader judge it.
	Reason string `json:"reason"`
	// Revised is the severity the check moved it to. Set when the check agreed the defect
	// is real and rated it below the repository's minimum. A refuted or filtered finding
	// leaves it empty, and that is the only difference between the two.
	Revised string `json:"revised,omitempty"`
}

// Review is one run of nitpick against one change.
type Review struct {
	ID       string    `json:"id"`
	Repo     string    `json:"repo"`
	Ref      string    `json:"ref,omitempty"`
	Commit   string    `json:"commit,omitempty"`
	At       time.Time `json:"at"`
	Result   string    `json:"result"`
	Complete bool      `json:"complete"`
	// Incomplete is why Complete is false, kept with the review so the page and get_review can
	// say what did not run. It is empty for a complete review. A review stored before this was
	// kept has none, and that is not the same as a cause nobody recorded: see Complete.
	Incomplete []IncompleteReason `json:"incomplete,omitempty"`
	Findings   []Finding          `json:"findings"`
	// Tokens and DurationMS are nil when the poster did not report them. Nil is not zero: the
	// overview counts how many reviews reported each, so a total never covers a review that said
	// nothing.
	Tokens     *int   `json:"tokens,omitempty"`
	DurationMS *int64 `json:"duration_ms,omitempty"`
	// Scope is how many files and added lines the run read, and is nil on the same terms.
	Scope *Scope `json:"scope,omitempty"`
	// CommentsPosted is how many inline comments were published to a forge, nil when unreported.
	CommentsPosted *int `json:"comments_posted,omitempty"`
	// Learnings is nil when the run reported no overlay, which differs from an overlay of no entries.
	Learnings *Learnings `json:"learnings,omitempty"`
	// Truncated is how many findings past MaxFindings were dropped.
	Truncated int `json:"truncated,omitempty"`
	// Withheld is how many findings were dropped before posting, and WithheldListed is
	// how many of them have their details kept. Listed can be fewer: an entry that cannot
	// be read is counted and not kept, and a review stored before the details were has
	// none. The details are in their own table, read a page at a time with Withheld.
	Withheld       int    `json:"withheld,omitempty"`
	WithheldListed int    `json:"withheld_listed,omitempty"`
	Source         string `json:"source,omitempty"`

	// WithheldFindings carries the details into Add and is never part of the stored body.
	// Every page that lists reviews decodes the body of each one in its window, and these
	// are read only by the page of one review.
	WithheldFindings []WithheldFinding `json:"-"`
}

// Learnings is the repository's accepted learnings as one run held them, without their bodies.
// Entries is cut at MaxLearningEntries and Total keeps the real count.
type Learnings struct {
	State      string          `json:"state"`
	Revision   string          `json:"revision,omitempty"`
	Digest     string          `json:"digest,omitempty"`
	Applicable int             `json:"applicable"`
	Retrieved  int             `json:"retrieved"`
	Total      int             `json:"total"`
	Entries    []LearningEntry `json:"entries"`
}

// LearningEntry is one entry as a page shows it.
type LearningEntry struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Classes        []string `json:"classes,omitempty"`
	Languages      []string `json:"languages,omitempty"`
	Paths          []string `json:"paths,omitempty"`
	Classification string   `json:"classification,omitempty"`
	SourceURL      string   `json:"source_url,omitempty"`
	ApprovedBy     string   `json:"approved_by,omitempty"`
	ContentHash    string   `json:"content_hash,omitempty"`
}

// MaxLearningEntries bounds the entries kept with a review, and matches what the reviewer names.
const MaxLearningEntries = 100

// Scope is how much of a change a run read: the files that carry text and the lines added to them.
type Scope struct {
	Files int `json:"files"`
	Lines int `json:"lines"`
}

// IncompleteReason is one cause of an incomplete review: a file not read, a stage that failed,
// or practices evidence that was incomplete. Kind is one of the kinds in kinds below.
type IncompleteReason struct {
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// maxIncomplete bounds the list. A batch that fails can leave every file of a large change
// unread, and the review would otherwise carry one entry per file.
const maxIncomplete = 50

var incompleteKinds = map[string]bool{"unread": true, "stage": true, "practices": true, "skipped": true, "result": true}

// cleanIncomplete keeps what can be read and shown. An unknown kind is replaced by "other", not
// dropped, so a newer client's cause is still counted as one. The text is clipped and stripped of
// control characters because the stage reason and practices problems come from a runner, and the
// page prints them.
func cleanIncomplete(in []IncompleteReason, complete bool) []IncompleteReason {
	if complete {
		return nil
	}
	out := make([]IncompleteReason, 0, min(len(in), maxIncomplete))
	for _, r := range in {
		if len(out) == maxIncomplete {
			// The cut is said in the last entry, so a list of 50 is not read as all of them.
			out[len(out)-1] = IncompleteReason{Kind: "other", Detail: fmt.Sprintf("%d more causes were not kept", len(in)-maxIncomplete+1)}
			break
		}
		if !incompleteKinds[r.Kind] {
			r.Kind = "other"
		}
		r.Name = limit(redact.Secrets(printable(r.Name)), 200)
		r.Detail = limit(redact.Secrets(printable(r.Detail)), 300)
		out = append(out, r)
	}
	// A review that is not complete always says why. A poster that predates the list, or one that
	// sent none, gets an explicit entry here so the page never shows "did not finish" with no cause.
	if len(out) == 0 {
		out = append(out, IncompleteReason{Kind: "unknown", Detail: "the poster did not say why"})
	}
	return out
}

// printable drops control characters, so a reason cannot start a new line in a table cell.
func printable(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || c == 0x2028 || c == 0x2029 {
			return ' '
		}
		return c
	}, s)
}

// Filter narrows a listing of reviews.
type Filter struct {
	Repo  string
	Since time.Time
	// Until, when set, leaves out what is dated after it. The analytics ignore a
	// review dated after now, so a list built for the same period must too.
	Until time.Time
}

// storedReview is one stored review. The body is the review as JSON and is the source
// of truth; the other columns are copies a query narrows by.
type storedReview struct {
	ID       string    `gorm:"primaryKey;size:64"`
	Repo     string    `gorm:"size:200;not null;index:idx_insights_repo_at,priority:1"`
	At       time.Time `gorm:"precision:6;not null;index:idx_insights_repo_at,priority:2;index:idx_insights_at"`
	Complete bool      `gorm:"not null"`
	Body     []byte
}

func (storedReview) TableName() string { return "insights_reviews" }

// storedWithheld is one finding a review raised and a later check dropped. The columns
// beside the body are what a page is cut, ordered and searched by, so the database
// does that and no request reads every row of a review to show twenty.
//
// The names avoid words the engines reserve: by, rank.
type storedWithheld struct {
	ReviewID     string `gorm:"primaryKey;size:64;not null;index:idx_insights_withheld_order,priority:1"`
	Seq          int    `gorm:"primaryKey;autoIncrement:false;not null"`
	SeverityRank int    `gorm:"not null;index:idx_insights_withheld_order,priority:2"`
	Path         string `gorm:"size:500;not null"`
	Title        string `gorm:"size:300;not null"`
	DroppedBy    string `gorm:"size:100;not null"`
	Body         []byte
}

func (storedWithheld) TableName() string { return "insights_withheld" }

// Models are the tables the insights component keeps, for the migration.
func Models() []any {
	return []any{&storedReview{}, &storedWithheld{}, &storedFinding{}, &storedAutoLearning{}, &storedRepoPackage{}, &storedRepoVulnerability{}, &storedRepoPolicy{}, &storedRepoRelationship{}}
}

// Store holds reviews in a SQL database that any number of servers may write.
type Store struct{ db *database.DB }

// NewStore returns a store over db. The tables must have been migrated with Models.
func NewStore(db *database.DB) *Store { return &Store{db: db} }

// Add validates and keeps a review, and returns it as kept. The same review sent
// twice is kept once, by any server: a CI job that retries must not double a
// repo's findings, and which replica it reached must not matter.
func (s *Store) Add(ctx context.Context, r Review) (Review, error) {
	kept, _, err := s.add(ctx, r)
	return kept, err
}

func (s *Store) add(ctx context.Context, r Review) (Review, bool, error) {
	if err := ctx.Err(); err != nil {
		return Review{}, false, err
	}
	r, err := clean(r)
	if err != nil {
		return Review{}, false, err
	}
	withheld := r.WithheldFindings
	r.WithheldFindings = nil
	body, err := json.Marshal(r)
	if err != nil {
		return Review{}, false, fmt.Errorf("encode the review: %w", err)
	}
	rows, err := withheldRows(r.ID, withheld)
	if err != nil {
		return Review{}, false, err
	}
	row := storedReview{ID: r.ID, Repo: r.Repo, At: r.At, Complete: r.Complete, Body: body}
	findings := findingRows(r.ID, r.Findings)

	// The review and what it dropped go in together. A review with a count and no
	// details, from a write that stopped between the two, would read as one stored before
	// the details were kept, and nothing would say it was not.
	created := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		created = true
		if len(findings) > 0 {
			if err := tx.CreateInBatches(findings, findingBatch).Error; err != nil {
				return err
			}
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.CreateInBatches(rows, withheldBatch).Error
	})
	if err != nil {
		return Review{}, false, fmt.Errorf("store the review: %w", err)
	}
	if !created {
		kept, ok, err := s.Review(ctx, r.ID)
		if err != nil {
			return Review{}, false, err
		}
		if !ok {
			return Review{}, false, errors.New("store the review: a duplicate was reported and none was found")
		}
		return kept, false, nil
	}
	return r, true, nil
}

// withheldBatch is how many rows one insert carries. Both engines cap a statement's
// placeholders at 65535, and a row uses seven.
const withheldBatch = 500

func withheldRows(id string, list []WithheldFinding) ([]storedWithheld, error) {
	rows := make([]storedWithheld, 0, len(list))
	for i, w := range list {
		body, err := json.Marshal(w)
		if err != nil {
			return nil, fmt.Errorf("encode a withheld finding: %w", err)
		}
		rows = append(rows, storedWithheld{
			ReviewID: id, Seq: i, SeverityRank: severityRank(w.Severity),
			Path: w.Path, Title: w.Title, DroppedBy: w.By, Body: body,
		})
	}
	return rows, nil
}

// severityRank is a severity's place on the scale, least severe first.
func severityRank(name string) int {
	for i, s := range severityScale {
		if s.name == name {
			return i
		}
	}
	return -1
}

// withheldSorts is what the withheld findings of a review may be ordered by. Severity
// comes first by default, and what the client sent breaks a tie, so a page does not
// shuffle between two requests.
var withheldSorts = sortSpec{allowed: []string{"severity", "path", "title"}, def: "severity", defDesc: true}

var withheldColumn = map[string]string{"severity": "severity_rank", "path": "path", "title": "title"}

// Withheld reads one page of what a review dropped, and whether the review exists. A
// review that dropped nothing is a found review with an empty page, which is not the
// same answer as one that is not there.
func (s *Store) Withheld(ctx context.Context, id string, p ListParams) (Paged[WithheldFinding], bool, error) {
	out := Paged[WithheldFinding]{Items: []WithheldFinding{}, Page: p.Page, PageSize: p.PageSize}
	var exists int64
	if err := s.db.WithContext(ctx).Model(&storedReview{}).Where("id = ?", id).Count(&exists).Error; err != nil {
		return out, false, fmt.Errorf("read the review: %w", err)
	}
	if exists == 0 {
		return out, false, nil
	}

	tx := s.db.WithContext(ctx).Model(&storedWithheld{}).Where("review_id = ?", id)
	if q := strings.TrimSpace(p.Q); q != "" {
		like := "%" + likeEscaper.Replace(strings.ToLower(q)) + "%"
		tx = tx.Where("LOWER(path) LIKE ? ESCAPE '!' OR LOWER(title) LIKE ? ESCAPE '!' OR LOWER(dropped_by) LIKE ? ESCAPE '!'", like, like, like)
	}
	var total int64
	if err := tx.Count(&total).Error; err != nil {
		return out, true, fmt.Errorf("count what the review dropped: %w", err)
	}
	out.Total = int(total)
	out.Pages = (out.Total + p.PageSize - 1) / p.PageSize

	dir := "ASC"
	if p.Desc {
		dir = "DESC"
	}
	column, ok := withheldColumn[p.Sort]
	if !ok {
		column, dir = withheldColumn[withheldSorts.def], "DESC"
	}
	var rows []storedWithheld
	if err := tx.Order(column + " " + dir + ", seq ASC").Offset((p.Page - 1) * p.PageSize).Limit(p.PageSize).Find(&rows).Error; err != nil {
		return out, true, fmt.Errorf("read what the review dropped: %w", err)
	}
	for _, row := range rows {
		var w WithheldFinding
		if err := json.Unmarshal(row.Body, &w); err != nil {
			return out, true, fmt.Errorf("a finding %s dropped cannot be decoded", id)
		}
		out.Items = append(out.Items, w)
	}
	return out, true, nil
}

// likeEscaper escapes what LIKE reads as a pattern, with ! as the escape character,
// since that is the one both engines take without a quoting rule of their own.
var likeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

// Review returns one review by its id.
func (s *Store) Review(ctx context.Context, id string) (Review, bool, error) {
	var row storedReview
	res := s.db.WithContext(ctx).Where("id = ?", id).Limit(1).Find(&row)
	if res.Error != nil {
		return Review{}, false, fmt.Errorf("read the review: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return Review{}, false, nil
	}
	r, err := decodeReview(row)
	return r, err == nil, err
}

func decodeReview(row storedReview) (Review, error) {
	var r Review
	if err := json.Unmarshal(row.Body, &r); err != nil || r.ID != row.ID {
		return Review{}, fmt.Errorf("the stored review %s cannot be decoded", row.ID)
	}
	return r, nil
}

// load reads the reviews dated within a filter's Since and Until, newest first. A review that cannot be
// decoded fails the read: dropping it would show a smaller dashboard with no word
// that something is missing.
func (s *Store) load(ctx context.Context, f Filter) ([]Review, error) {
	const maxWindowReviews = 10_000
	tx := s.db.WithContext(ctx).Model(&storedReview{})
	if f.Repo != "" {
		tx = tx.Where("repo = ?", f.Repo)
	}
	if !f.Since.IsZero() {
		tx = tx.Where("at >= ?", f.Since.UTC())
	}
	if !f.Until.IsZero() {
		tx = tx.Where("at <= ?", f.Until.UTC())
	}
	var rows []storedReview
	if err := tx.Order("at DESC, id DESC").Limit(maxWindowReviews + 1).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the reviews: %w", err)
	}
	if len(rows) > maxWindowReviews {
		return nil, invalid("review window exceeds %d reviews; narrow the repository or date range", maxWindowReviews)
	}
	out := make([]Review, 0, len(rows))
	for _, row := range rows {
		r, err := decodeReview(row)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// ErrInvalid wraps every refusal of a review's content, so a handler can answer
// 400 for those and 500 for a store that failed.
var ErrInvalid = errors.New("invalid review")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

func clean(r Review) (Review, error) {
	if r.Repo == "" || len(r.Repo) > maxRepo || hasControl(r.Repo) {
		return Review{}, invalid("repo must be 1 to %d printable characters", maxRepo)
	}
	// A little skew between a runner's clock and this one is normal. More is
	// refused because every query drops what is dated after now, so the review
	// would be accepted and then invisible.
	if r.At.After(time.Now().Add(maxSkew)) {
		return Review{}, invalid("at is more than %s in the future", maxSkew)
	}
	r.At = r.At.UTC()
	if hasControl(r.Ref) || hasControl(r.Commit) || hasControl(r.Result) {
		return Review{}, invalid("ref, commit and result must be printable")
	}
	r.Ref, r.Commit, r.Result = text(r.Ref, 100), limit(r.Commit, 64), text(r.Result, 40)
	r.Source = text(r.Source, 100)
	if len(r.Findings) > MaxFindings {
		r.Truncated += len(r.Findings) - MaxFindings
		r.Findings = r.Findings[:MaxFindings]
	}
	out := make([]Finding, 0, len(r.Findings))
	for i, f := range r.Findings {
		f, err := cleanFinding(f)
		if err != nil {
			return Review{}, invalid("finding %d: %v", i, err)
		}
		out = append(out, f)
	}
	r.Findings = out
	r.Withheld = max(r.Withheld, len(r.WithheldFindings))
	r.WithheldFindings = cleanWithheld(r.WithheldFindings)
	r.Incomplete = cleanIncomplete(r.Incomplete, r.Complete)
	if (r.Tokens != nil && *r.Tokens < 0) || (r.DurationMS != nil && *r.DurationMS < 0) || (r.Scope != nil && (r.Scope.Files < 0 || r.Scope.Lines < 0)) || (r.CommentsPosted != nil && *r.CommentsPosted < 0) {
		return Review{}, invalid("tokens, duration_ms, scope and comments_posted must not be negative")
	}
	learnings, err := cleanLearnings(r.Learnings)
	if err != nil {
		return Review{}, err
	}
	r.Learnings = learnings
	r.WithheldListed = len(r.WithheldFindings)
	// The id is taken before a missing time is filled in, so a retry that carries
	// no time is the same review and is kept once.
	r.ID = digest(r)
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	return r, nil
}

// cleanLearnings refuses a negative count and cuts the entries to the cap. Total is never less than
// the entries kept.
func cleanLearnings(in *Learnings) (*Learnings, error) {
	if in == nil {
		return nil, nil
	}
	if in.Applicable < 0 || in.Retrieved < 0 || in.Total < 0 {
		return nil, invalid("learnings counts must not be negative")
	}
	out := *in
	out.State, out.Revision, out.Digest = text(in.State, 80), text(in.Revision, 100), text(in.Digest, 100)
	// No list stays nil: it is not an empty overlay.
	if in.Entries != nil {
		out.Entries = make([]LearningEntry, 0, min(len(in.Entries), MaxLearningEntries))
	}
	for _, e := range in.Entries[:min(len(in.Entries), MaxLearningEntries)] {
		e.ID, e.Title = text(e.ID, 100), text(e.Title, 300)
		e.Classification, e.ApprovedBy, e.ContentHash = text(e.Classification, 60), text(e.ApprovedBy, 100), text(e.ContentHash, 100)
		e.SourceURL = webURL(e.SourceURL)
		e.Classes, e.Languages, e.Paths = textList(e.Classes, 60, 20), textList(e.Languages, 40, 20), textList(e.Paths, maxPath, 20)
		out.Entries = append(out.Entries, e)
	}
	out.Total = max(out.Total, len(out.Entries))
	return &out, nil
}

// text is a string a poster supplied, made safe to show: no control or direction characters, no
// secret, and no longer than n.
func text(s string, n int) string { return limit(redact.Secrets(printable(s)), n) }

// textList keeps the first n strings, each made safe by text.
func textList(in []string, size, n int) []string {
	out := make([]string, 0, min(len(in), n))
	for _, s := range in[:min(len(in), n)] {
		out = append(out, text(s, size))
	}
	return out
}

// webURL is the address when it is an absolute http or https one, and "" otherwise. A page links
// it, so a javascript: or data: address a poster supplied must not survive, and a query string that
// carries a token is redacted.
func webURL(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return text(u.String(), 500)
}

// cleanFinding checks one finding and returns it in the form that is stored.
func cleanFinding(f Finding) (Finding, error) {
	if _, ok := severityWeight[f.Severity]; !ok {
		return Finding{}, fmt.Errorf("severity must be one of %s", strings.Join(Severities, ", "))
	}
	p := path.Clean(strings.ReplaceAll(f.Path, "\\", "/"))
	if f.Path == "" || len(p) > maxPath || p == "." || strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") || hasControl(p) {
		return Finding{}, errors.New("path must be inside the repository")
	}
	f.Path = text(p, maxPath)
	f.Line = max(f.Line, 0)
	f.EndLine = max(f.EndLine, 0)
	f.Class, f.Category = text(f.Class, 60), text(f.Category, 60)
	f.Title = text(f.Title, 300)
	f.Rationale = text(f.Rationale, maxText)
	f.Unresolved = text(strings.TrimSpace(f.Unresolved), 300)
	return f, nil
}

// cleanWithheld keeps the withheld findings that can be read.
//
// A finding that cannot be read is dropped and the review is kept. This is a record of
// what was not posted. Losing the whole review over one bad entry would be the worse loss.
func cleanWithheld(in []WithheldFinding) []WithheldFinding {
	var out []WithheldFinding
	for _, w := range in {
		f, err := cleanFinding(w.Finding)
		if err != nil {
			continue
		}
		w.Finding = f
		if hasControl(w.By) {
			w.By = ""
		} else {
			w.By = text(w.By, 100)
		}
		w.Reason = text(w.Reason, maxText)
		if _, ok := severityWeight[w.Revised]; !ok {
			w.Revised = ""
		}
		out = append(out, w)
		if len(out) == MaxFindings {
			break
		}
	}
	return out
}

// digest identifies a review by what it says, not by when it arrived.
func digest(r Review) string {
	c := r
	// Incomplete is left out like Source: a retry of the same review that words a reason
	// differently, or comes from a client that now sends reasons, is the same review.
	// Usage differs between two runs of one review, and a retry that took a second longer must not
	// be stored twice.
	c.ID, c.Source, c.Incomplete, c.Tokens, c.DurationMS, c.Scope, c.CommentsPosted, c.Learnings = "", "", nil, nil, nil, nil, nil, nil
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hasControl(s string) bool {
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return !utf8.ValidString(s)
}

func limit(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
