package insights

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// storedFinding is one finding a review published, one row each. The review's body still
// carries the same findings because the analytics read them from there; these rows exist so
// one review's page is cut, filtered, searched and ordered by the database, and no request
// reads every finding of a review to show twenty.
//
// The names avoid words the engines reserve: rank.
type storedFinding struct {
	ReviewID     string `gorm:"primaryKey;size:64;not null;index:idx_insights_findings_order,priority:1"`
	Seq          int    `gorm:"primaryKey;autoIncrement:false;not null"`
	SeverityRank int    `gorm:"not null;index:idx_insights_findings_order,priority:2"`
	Class        string `gorm:"size:60;not null"`
	Category     string `gorm:"size:60;not null"`
	Path         string `gorm:"size:500;not null"`
	Line         int    `gorm:"not null"`
	EndLine      int    `gorm:"not null"`
	Title        string `gorm:"size:300;not null"`
	Rationale    string `gorm:"type:text;not null"`
	// Unresolved is empty for a settled finding. A column and not a flag, so the page can say
	// why a check did not decide, and so "settled" is one comparison on both engines.
	Unresolved string `gorm:"size:300;not null"`
}

func (storedFinding) TableName() string { return "insights_findings" }

// findingBatch is how many rows one insert carries. Both engines cap a statement's
// placeholders at 65535, and a row uses eleven.
const findingBatch = 500

func findingRows(id string, list []Finding) []storedFinding {
	rows := make([]storedFinding, 0, len(list))
	for i, f := range list {
		rows = append(rows, storedFinding{
			ReviewID: id, Seq: i, SeverityRank: severityRank(f.Severity),
			Class: f.Class, Category: f.Category, Path: f.Path, Line: f.Line, EndLine: f.EndLine,
			Title: f.Title, Rationale: f.Rationale, Unresolved: f.Unresolved,
		})
	}
	return rows
}

func (r storedFinding) finding() Finding {
	return Finding{
		Path: r.Path, Line: r.Line, EndLine: r.EndLine, Severity: Severities[max(r.SeverityRank, 0)],
		Class: r.Class, Category: r.Category, Title: r.Title, Rationale: r.Rationale, Unresolved: r.Unresolved,
	}
}

// FindingParams narrow the findings of one review, beside the paging and ordering every
// list takes.
type FindingParams struct {
	ListParams
	// Severities, when set, keeps the findings of exactly these severities.
	Severities []string
	Class      string
	// Path keeps a finding whose path holds this text, ignoring case.
	Path string
	// Settled is "" for both, "true" for settled findings and "false" for the rest.
	Settled string
}

// FindingsPage is one page of a review's findings. Total counts what matched, All counts
// what the review has, and a client that shows both can tell a filter that matched nothing
// from a review that has nothing.
type FindingsPage struct {
	Paged[Finding]
	All int `json:"all"`
	// Classes are the classes the review's findings have, for the filter to offer. It is
	// the whole review's and not the page's, so choosing one does not empty the choices.
	Classes []string `json:"classes"`
}

// reviewFindingSorts is what a review's findings may be ordered by. Severity is the default and
// goes most severe first, as the page always has.
var reviewFindingSorts = sortSpec{allowed: []string{"severity", "path", "class"}, def: "severity", defDesc: true}

// parseFindings reads the list parameters and the filters, and refuses a value it does not
// know rather than ignoring it: a filter that is silently dropped shows every finding and
// reads as a review that matched them all.
func parseFindings(r *http.Request) (FindingParams, error) {
	lp, err := parseList(r, reviewFindingSorts)
	if err != nil {
		return FindingParams{}, err
	}
	v := r.URL.Query()
	p := FindingParams{ListParams: lp, Class: v.Get("class"), Path: strings.TrimSpace(v.Get("path")), Settled: v.Get("settled")}
	if s := v.Get("severity"); s != "" {
		for _, name := range strings.Split(s, ",") {
			if severityRank(name) < 0 {
				return p, fmt.Errorf("severity must be a comma-separated list of %s", strings.Join(Severities, ", "))
			}
			if !slices.Contains(p.Severities, name) {
				p.Severities = append(p.Severities, name)
			}
		}
	}
	if len(p.Class) > maxQuery || len(p.Path) > maxQuery {
		return p, fmt.Errorf("class and path must be at most %d characters", maxQuery)
	}
	if p.Settled != "" && p.Settled != "true" && p.Settled != "false" {
		return p, fmt.Errorf("settled must be true or false")
	}
	return p, nil
}

func like(s string) string { return "%" + likeEscaper.Replace(strings.ToLower(s)) + "%" }

// Findings reads one page of a review's findings, and whether the review exists. A review
// with no findings is a found review and an empty page, which is not the answer for one
// that is not there.
func (s *Store) Findings(ctx context.Context, id string, p FindingParams) (FindingsPage, bool, error) {
	out := FindingsPage{Paged: Paged[Finding]{Items: []Finding{}, Page: p.Page, PageSize: p.PageSize}, Classes: []string{}}
	// The review's body holds every finding, so it is read only when the rows are missing.
	var exists int64
	if err := s.db.WithContext(ctx).Model(&storedReview{}).Where("id = ?", id).Count(&exists).Error; err != nil {
		return out, false, fmt.Errorf("read the review: %w", err)
	}
	if exists == 0 {
		return out, false, nil
	}
	if err := s.backfillFindings(ctx, id); err != nil {
		return out, true, err
	}

	base := s.db.WithContext(ctx).Model(&storedFinding{}).Where("review_id = ?", id)
	var all int64
	if err := base.Session(&gorm.Session{}).Count(&all).Error; err != nil {
		return out, true, fmt.Errorf("count the findings of the review: %w", err)
	}
	out.All = int(all)
	if err := base.Session(&gorm.Session{}).Distinct().Where("class <> ''").Order("class ASC").Pluck("class", &out.Classes).Error; err != nil {
		return out, true, fmt.Errorf("read the classes of the review: %w", err)
	}

	tx := base.Session(&gorm.Session{})
	if len(p.Severities) > 0 {
		ranks := make([]int, 0, len(p.Severities))
		for _, name := range p.Severities {
			ranks = append(ranks, severityRank(name))
		}
		tx = tx.Where("severity_rank IN ?", ranks)
	}
	if p.Class != "" {
		tx = tx.Where("class = ?", p.Class)
	}
	if p.Path != "" {
		tx = tx.Where("LOWER(path) LIKE ? ESCAPE '!'", like(p.Path))
	}
	switch p.Settled {
	case "true":
		tx = tx.Where("unresolved = ''")
	case "false":
		tx = tx.Where("unresolved <> ''")
	}
	if p.Q != "" {
		l := like(p.Q)
		tx = tx.Where("LOWER(path) LIKE ? ESCAPE '!' OR LOWER(title) LIKE ? ESCAPE '!' OR LOWER(rationale) LIKE ? ESCAPE '!'", l, l, l)
	}
	var total int64
	if err := tx.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return out, true, fmt.Errorf("count the findings that match: %w", err)
	}
	out.Total = int(total)
	out.Pages = (out.Total + p.PageSize - 1) / p.PageSize

	var rows []storedFinding
	if err := tx.Order(findingOrder(p.ListParams)).Offset((p.Page - 1) * p.PageSize).Limit(p.PageSize).Find(&rows).Error; err != nil {
		return out, true, fmt.Errorf("read the findings of the review: %w", err)
	}
	for _, row := range rows {
		out.Items = append(out.Items, row.finding())
	}
	return out, true, nil
}

// findingOrder is the ORDER BY for a sort. Every one ends in seq, which is unique within a
// review, so two findings never compare equal and a page does not shuffle between requests.
func findingOrder(p ListParams) string {
	dir := "ASC"
	if p.Desc {
		dir = "DESC"
	}
	switch p.Sort {
	case "path":
		return "path " + dir + ", line " + dir + ", seq ASC"
	case "class":
		return "class " + dir + ", severity_rank DESC, path ASC, line ASC, seq ASC"
	default:
		return "severity_rank " + dir + ", path ASC, line ASC, seq ASC"
	}
}

// backfillFindings gives a review stored before the findings had rows its rows, from the
// body, once. It does nothing for a review that has them, without reading the body, and the
// insert ignores a row that is already there, so two servers doing it at the same time agree.
// A review whose body has no findings reads the body each time, which is empty.
func (s *Store) backfillFindings(ctx context.Context, id string) error {
	var have int64
	if err := s.db.WithContext(ctx).Model(&storedFinding{}).Where("review_id = ?", id).Limit(1).Count(&have).Error; err != nil {
		return fmt.Errorf("check the findings of the review: %w", err)
	}
	if have > 0 {
		return nil
	}
	rv, ok, err := s.Review(ctx, id)
	if err != nil || !ok || len(rv.Findings) == 0 {
		return err
	}
	rows := findingRows(rv.ID, rv.Findings)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, findingBatch).Error
	})
	if err != nil {
		return fmt.Errorf("keep the findings of the review: %w", err)
	}
	return nil
}
