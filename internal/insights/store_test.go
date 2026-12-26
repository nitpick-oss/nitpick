package insights

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
)

// openStore is a store on a fresh database on the engine this run is for.
func openStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(databasetest.One(t, Models()))
}

// openServerStore is openStore for a test that also starts a server over the same
// database, which keeps its sessions there.
func openServerStore(t *testing.T) (*Store, *database.DB) {
	t.Helper()
	db := databasetest.One(t, append(Models(), server.Models()...))
	return NewStore(db), db
}

// viewAt loads the window a query asks about, failing the test when it cannot.
func viewAt(t *testing.T, s *Store, q Query) *View {
	t.Helper()
	v, err := s.View(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// all is every review in the store, as a View over a window wide enough to hold them.
func all(t *testing.T, s *Store) []Review {
	t.Helper()
	return viewAt(t, s, Query{Now: time.Now().UTC().Add(maxSkew), Days: MaxDays}).Reviews(Filter{})
}

var t0 = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func review(repo string, at time.Time, fs ...Finding) Review {
	return Review{Repo: repo, Commit: "abc1234", At: at, Result: "findings", Complete: true, Findings: fs}
}

func finding(path, sev string) Finding {
	return Finding{Path: path, Line: 10, Severity: sev, Class: "bug", Title: "t " + path}
}

func TestAReviewAddedByOneServerIsReadByAnother(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		db := t.DB
		a, b := NewStore(db), NewStore(db)
		kept, err := a.Add(context.Background(), review("acme/api", t0, finding("a.go", "error")))
		if err != nil {
			t.Fatal(err)
		}
		got, ok, err := b.Review(context.Background(), kept.ID)
		if err != nil || !ok || got.Repo != "acme/api" || len(got.Findings) != 1 || got.Findings[0].Path != "a.go" {
			t.Fatalf("the second server read %+v, %v, %v", got, ok, err)
		}
		if n := len(all(t.T, b)); n != 1 {
			t.Errorf("the second server's view holds %d reviews, want 1", n)
		}
		if _, ok, err := b.Review(context.Background(), "no-such-id"); err != nil || ok {
			t.Errorf("a missing review: %v, %v", ok, err)
		}
	})
}

func TestTheSameReviewSentToTwoServersAtOnceIsKeptOnce(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		db := t.DB
		r := review("acme/api", t0, finding("a.go", "error"))
		var wg sync.WaitGroup
		ids := make(chan string, 16)
		for i := range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got, err := NewStore(db).Add(context.Background(), r)
				if err != nil {
					t.Errorf("writer %d: %v", i, err)
					return
				}
				ids <- got.ID
			}()
		}
		wg.Wait()
		close(ids)
		seen := map[string]bool{}
		for id := range ids {
			seen[id] = true
		}
		if len(seen) != 1 {
			t.Errorf("sixteen sends of one review returned %d ids", len(seen))
		}
		if n := len(all(t.T, NewStore(db))); n != 1 {
			t.Errorf("sixteen sends of one review made %d records, a CI retry must not double a repo's findings", n)
		}
	})
}

func TestManyDistinctReviewsWrittenAtOnceAreAllKept(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		db := t.DB
		var wg sync.WaitGroup
		for i := range 40 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := review("acme/api", t0.Add(time.Duration(i)*time.Minute), finding(fmt.Sprintf("f%d.go", i), "error"))
				if _, err := NewStore(db).Add(context.Background(), r); err != nil {
					t.Errorf("review %d: %v", i, err)
				}
			}()
		}
		wg.Wait()
		if n := len(all(t.T, NewStore(db))); n != 40 {
			t.Errorf("40 reviews written at once left %d", n)
		}
	})
}

func TestAViewHoldsOnlyTheWindowsAQueryCanAskAboutNewestFirst(t *testing.T) {
	s := openStore(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	days := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	for _, r := range []Review{
		review("acme/api", days(1), finding("a.go", "error")),              // in the window
		review("acme/web", days(5), finding("b.go", "error")),              // in the window, another repo
		review("acme/api", days(10), finding("c.go", "error")),             // in the prior window
		review("acme/api", days(40), finding("d.go", "error")),             // before both
		review("acme/api", now.Add(time.Minute), finding("e.go", "error")), // after now
	} {
		if _, err := s.Add(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	got := viewAt(t, s, Query{Now: now, Days: 7}).Reviews(Filter{})
	var paths []string
	for _, r := range got {
		paths = append(paths, r.Findings[0].Path)
	}
	if strings.Join(paths, ",") != "a.go,b.go,c.go" {
		t.Errorf("a 7 day view holds %v, want the window and the one before it, newest first, and nothing after now", paths)
	}
}

func TestAReadThatFailsIsAnErrorAndNotAnEmptyDashboard(t *testing.T) {
	db := databasetest.One(t, Models())
	s := NewStore(db)
	if _, err := s.Add(context.Background(), review("acme/api", t0, finding("a.go", "error"))); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.View(context.Background(), Query{Now: t0, Days: 7}); err == nil {
		t.Error("a view over a closed database returned no error, so a dashboard would read as empty")
	}
	if _, _, err := s.Review(context.Background(), "x"); err == nil {
		t.Error("a review read from a closed database returned no error")
	}
}

func TestAStoredReviewThatCannotBeDecodedFailsTheReadAndIsNotSkipped(t *testing.T) {
	db := databasetest.One(t, Models())
	s := NewStore(db)
	if _, err := s.Add(context.Background(), review("acme/api", t0, finding("a.go", "error"))); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&storedReview{}).Where("1 = 1").Update("body", []byte("{broken")).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.View(context.Background(), Query{Now: t0.Add(time.Hour), Days: 30}); err == nil || !strings.Contains(err.Error(), "cannot be decoded") {
		t.Errorf("a damaged review was passed over in silence: %v", err)
	}
}

func TestStoreIsIdempotentForTheSameReview(t *testing.T) {
	s := openStore(t)
	r := review("acme/api", t0, finding("a.go", "error"))
	a, _ := s.Add(context.Background(), r)
	b, _ := s.Add(context.Background(), r)
	if a.ID != b.ID || len(all(t, s)) != 1 {
		t.Fatalf("resending one review made %d records", len(all(t, s)))
	}
}

func TestStoreRefusesWhatCannotBeARepoOrAPath(t *testing.T) {
	s := openStore(t)
	for name, r := range map[string]Review{
		"no repo":        review("", t0),
		"repo with ctrl": review("a\nb", t0),
		"huge repo":      review(strings.Repeat("x", 300), t0),
		"future":         review("acme/api", time.Now().Add(48*time.Hour)),
		"bad severity":   review("acme/api", t0, finding("a.go", "catastrophic")),
		"path escapes":   review("acme/api", t0, finding("../../etc/passwd", "error")),
	} {
		if _, err := s.Add(context.Background(), r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := len(all(t, s)); n != 0 {
		t.Fatalf("a refused review was kept: %d", n)
	}
}

func TestStoreScrubsSecretsFromFindingText(t *testing.T) {
	s := openStore(t)
	f := finding("a.go", "error")
	f.Rationale = "the key ghp_abcdefghijklmnopqrstuvwxyz0123456789 is committed"
	got, err := s.Add(context.Background(), review("acme/api", t0, f))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.Findings[0].Rationale, "ghp_") {
		t.Fatalf("a token reached the store: %q", got.Findings[0].Rationale)
	}
	stored, _, _ := s.Review(context.Background(), got.ID)
	if strings.Contains(stored.Findings[0].Rationale, "ghp_") {
		t.Fatalf("a token reached the database: %q", stored.Findings[0].Rationale)
	}
}

func TestStoreCapsFindingsPerReviewAndSaysSo(t *testing.T) {
	s := openStore(t)
	var fs []Finding
	for i := 0; i < MaxFindings+5; i++ {
		fs = append(fs, finding("a.go", "nit"))
	}
	got, err := s.Add(context.Background(), review("acme/api", t0, fs...))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Findings) != MaxFindings || got.Truncated != 5 {
		t.Fatalf("kept %d, truncated %d", len(got.Findings), got.Truncated)
	}
}

func withheld(path, sev, by, reason string) WithheldFinding {
	return WithheldFinding{Finding: finding(path, sev), By: by, Reason: reason}
}

// dropped adds withheld findings to a review the way the client posts them: the list, and a
// count of how many were dropped.
func dropped(r Review, list ...WithheldFinding) Review {
	r.Withheld, r.WithheldFindings = len(list), list
	return r
}

// pageOf reads one page of what a review dropped, failing the test when it cannot.
func pageOf(t *testing.T, s *Store, id string, p ListParams) Paged[WithheldFinding] {
	t.Helper()
	if p.Page == 0 {
		p.Page = 1
	}
	if p.PageSize == 0 {
		p.PageSize = 20
	}
	if p.Sort == "" {
		p.Sort, p.Desc = withheldSorts.def, withheldSorts.defDesc
	}
	got, found, err := s.Withheld(context.Background(), id, p)
	if err != nil || !found {
		t.Fatalf("Withheld(%s): found %v, err %v", id, found, err)
	}
	return got
}

func TestStoreKeepsWhatWasWithheldWithTheCheckAndItsReason(t *testing.T) {
	s := openStore(t)
	refuted := withheld("a.go", "critical", "Correctness reviewer", "the slice is bounded two lines above")
	rated := withheld("b.go", "error", "Security reviewer", "real, but a hardening note")
	rated.Revised = "info"
	got, err := s.Add(context.Background(), dropped(review("acme/api", t0), refuted, rated))
	if err != nil {
		t.Fatal(err)
	}
	if got.Withheld != 2 || got.WithheldListed != 2 {
		t.Fatalf("counted %d, listed %d", got.Withheld, got.WithheldListed)
	}
	page := pageOf(t, s, got.ID, ListParams{})
	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("read back %d of %d", len(page.Items), page.Total)
	}
	one, two := page.Items[0], page.Items[1] // most severe first
	if one.By != "Correctness reviewer" || one.Reason != refuted.Reason || one.Severity != "critical" || one.Revised != "" {
		t.Errorf("refuted = %+v", one)
	}
	// A re-rated finding is told from a refuted one by Revised alone.
	if two.Revised != "info" || two.Severity != "error" {
		t.Errorf("re-rated = %+v", two)
	}
}

// The body is decoded by every page that lists reviews. What a review dropped stays out of
// it, and only the two counts are in.
func TestWhatWasWithheldIsNotInTheStoredBodyOfTheReview(t *testing.T) {
	s := openStore(t)
	got, err := s.Add(context.Background(), dropped(review("acme/api", t0), withheld("a.go", "error", "Check", "a distinctive reason")))
	if err != nil {
		t.Fatal(err)
	}
	stored, _, _ := s.Review(context.Background(), got.ID)
	b, _ := json.Marshal(stored)
	if strings.Contains(string(b), "a distinctive reason") || strings.Contains(string(b), "withheld_findings") {
		t.Fatalf("the review's body holds the findings: %s", b)
	}
	if stored.Withheld != 1 || stored.WithheldListed != 1 {
		t.Fatalf("counts = %d, %d", stored.Withheld, stored.WithheldListed)
	}
}

func TestStoreDropsAWithheldFindingItCannotReadAndKeepsTheReview(t *testing.T) {
	s := openStore(t)
	r := review("acme/api", t0)
	r.Withheld = 3
	r.WithheldFindings = []WithheldFinding{
		withheld("a.go", "catastrophic", "x", "bad severity"),
		withheld("../../etc/passwd", "error", "x", "path escapes"),
		withheld("ok.go", "warning", "x", "fine"),
	}
	got, err := s.Add(context.Background(), r)
	if err != nil {
		t.Fatalf("a malformed withheld finding refused the review: %v", err)
	}
	if got.Withheld != 3 || got.WithheldListed != 1 {
		t.Fatalf("counted %d, listed %d, want 3 and 1: the dropped ones were still withheld", got.Withheld, got.WithheldListed)
	}
	if page := pageOf(t, s, got.ID, ListParams{}); page.Total != 1 || page.Items[0].Path != "ok.go" {
		t.Fatalf("kept %+v", page)
	}
}

func TestAReviewThatDroppedManyIsReadBackWholeAPageAtATime(t *testing.T) {
	s := openStore(t)
	const n = 413 // not a round number of pages
	var list []WithheldFinding
	for i := 0; i < n; i++ {
		w := withheld(fmt.Sprintf("f%04d.go", i), "nit", "Filter", "below the floor")
		if i%100 == 0 {
			w.Severity = "critical"
		}
		list = append(list, w)
	}
	got, err := s.Add(context.Background(), dropped(review("acme/api", t0), list...))
	if err != nil {
		t.Fatal(err)
	}
	if got.Withheld != n || got.WithheldListed != n {
		t.Fatalf("counted %d, listed %d", got.Withheld, got.WithheldListed)
	}

	seen := map[string]bool{}
	var order []string
	first := pageOf(t, s, got.ID, ListParams{PageSize: 100})
	if first.Total != n || first.Pages != 5 {
		t.Fatalf("total %d over %d pages", first.Total, first.Pages)
	}
	for p := 1; p <= first.Pages; p++ {
		page := pageOf(t, s, got.ID, ListParams{Page: p, PageSize: 100})
		for _, w := range page.Items {
			if seen[w.Path] {
				t.Fatalf("%s is on two pages", w.Path)
			}
			seen[w.Path] = true
			order = append(order, w.Path)
		}
	}
	if len(seen) != n {
		t.Fatalf("pages held %d of %d", len(seen), n)
	}
	// Severity first, and the order the client sent breaks the tie: the five criticals, then the rest.
	if order[0] != "f0000.go" || order[4] != "f0400.go" || order[5] != "f0001.go" {
		t.Errorf("order starts %v", order[:15])
	}
}

// Two reviews drop findings with the same paths. Each reads back only its own.
func TestEachReviewReadsBackOnlyWhatItDropped(t *testing.T) {
	s := openStore(t)
	one, err := s.Add(context.Background(), dropped(review("acme/api", t0), withheld("same.go", "error", "A", "from the first"), withheld("only-one.go", "nit", "A", "r")))
	if err != nil {
		t.Fatal(err)
	}
	two, err := s.Add(context.Background(), dropped(review("acme/web", t0.Add(time.Hour)), withheld("same.go", "warning", "B", "from the second")))
	if err != nil {
		t.Fatal(err)
	}
	a, b := pageOf(t, s, one.ID, ListParams{}), pageOf(t, s, two.ID, ListParams{})
	if a.Total != 2 || b.Total != 1 {
		t.Fatalf("totals %d and %d, want 2 and 1", a.Total, b.Total)
	}
	for _, w := range a.Items {
		if w.By != "A" {
			t.Errorf("the first review reads %+v", w)
		}
	}
	if b.Items[0].Reason != "from the second" {
		t.Errorf("the second review reads %+v", b.Items[0])
	}
}

func TestWithheldDetailIsCappedWithoutReducingTheTotal(t *testing.T) {
	s := openStore(t)
	const n = 65535/7 + 600
	list := make([]WithheldFinding, n)
	for i := range list {
		list[i] = withheld("f.go", "nit", "Filter", "r")
	}
	got, err := s.Add(context.Background(), dropped(review("acme/api", t0), list...))
	if err != nil {
		t.Fatalf("a large review was refused: %v", err)
	}
	if got.Withheld != n || got.WithheldListed != MaxFindings {
		t.Fatalf("counted %d, listed %d; want %d and %d", got.Withheld, got.WithheldListed, n, MaxFindings)
	}
	if page := pageOf(t, s, got.ID, ListParams{Page: 1, PageSize: 1}); page.Total != MaxFindings {
		t.Fatalf("stored %d details, want %d", page.Total, MaxFindings)
	}
}

// The details are not what a review is. The same review sent again keeps the first, and
// is kept once: a retry whose reasons were worded differently is not a second review.
func TestTheDetailsOfWhatWasDroppedDoNotMakeAReviewADifferentOne(t *testing.T) {
	s := openStore(t)
	first, err := s.Add(context.Background(), dropped(review("acme/api", t0), withheld("a.go", "error", "Check", "the first wording")))
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Add(context.Background(), dropped(review("acme/api", t0), withheld("a.go", "error", "Check", "another wording")))
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID || len(all(t, s)) != 1 {
		t.Fatalf("ids %s and %s, %d reviews", first.ID, again.ID, len(all(t, s)))
	}
	if page := pageOf(t, s, first.ID, ListParams{}); page.Items[0].Reason != "the first wording" {
		t.Fatalf("kept %q", page.Items[0].Reason)
	}
}

func TestPagesOfWhatWasWithheldAreCutByTheDatabase(t *testing.T) {
	s := openStore(t)
	var list []WithheldFinding
	for i := 0; i < 25; i++ {
		list = append(list, withheld(fmt.Sprintf("f%02d.go", i), "warning", "Filter", "r"))
	}
	got, _ := s.Add(context.Background(), dropped(review("acme/api", t0), list...))

	last := pageOf(t, s, got.ID, ListParams{Page: 3, PageSize: 10})
	if len(last.Items) != 5 || last.Total != 25 || last.Pages != 3 || last.Page != 3 {
		t.Fatalf("last page = %d items of %d, page %d of %d", len(last.Items), last.Total, last.Page, last.Pages)
	}
	// A page past the end is empty with the true total, which a person reaches by deleting rows.
	past := pageOf(t, s, got.ID, ListParams{Page: 9, PageSize: 10})
	if len(past.Items) != 0 || past.Total != 25 {
		t.Fatalf("past the end = %d items of %d", len(past.Items), past.Total)
	}
}

func TestWhatWasWithheldCanBeOrderedBySeverityPathAndTitleBothWays(t *testing.T) {
	s := openStore(t)
	a := withheld("b.go", "error", "x", "r")
	a.Title = "alpha"
	b := withheld("c.go", "critical", "x", "r")
	b.Title = "bravo"
	c := withheld("a.go", "nit", "x", "r")
	c.Title = "charlie"
	got, _ := s.Add(context.Background(), dropped(review("acme/api", t0), a, b, c))
	paths := func(p ListParams) string {
		var out []string
		for _, w := range pageOf(t, s, got.ID, p).Items {
			out = append(out, w.Path)
		}
		return strings.Join(out, " ")
	}
	for name, tc := range map[string]struct {
		p    ListParams
		want string
	}{
		"most severe first by default": {ListParams{}, "c.go b.go a.go"},
		"least severe first":           {ListParams{Sort: "severity", Desc: false}, "a.go b.go c.go"},
		"by path":                      {ListParams{Sort: "path"}, "a.go b.go c.go"},
		"by path, reversed":            {ListParams{Sort: "path", Desc: true}, "c.go b.go a.go"},
		"by title":                     {ListParams{Sort: "title"}, "b.go c.go a.go"},
	} {
		if got := paths(tc.p); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func TestWhatWasWithheldCanBeSearchedWithoutALikePatternBeingRead(t *testing.T) {
	s := openStore(t)
	a := withheld("pkg/Cache.go", "error", "Correctness reviewer", "r")
	a.Title = "100% of keys expire"
	b := withheld("pkg/other.go", "error", "Security reviewer", "r")
	b.Title = "a_b is read as a wildcard"
	c := withheld("pkg/plain.go", "error", "Filter", "r")
	c.Title = "nothing special"
	got, _ := s.Add(context.Background(), dropped(review("acme/api", t0), a, b, c))
	find := func(q string) []string {
		var out []string
		for _, w := range pageOf(t, s, got.ID, ListParams{Q: q}).Items {
			out = append(out, w.Path)
		}
		return out
	}
	for q, want := range map[string]string{
		"cache":      "pkg/Cache.go", // ignoring case, in the path
		"SECURITY":   "pkg/other.go", // and in the check's name
		"expire":     "pkg/Cache.go", // and in the title
		"100%":       "pkg/Cache.go", // a percent sign is a character
		"a_b":        "pkg/other.go", // and so is an underscore
		"nothing sp": "pkg/plain.go", // and a space
	} {
		if got := find(q); len(got) != 1 || got[0] != want {
			t.Errorf("q=%q found %v, want [%s]", q, got, want)
		}
	}
	if got := find("%"); len(got) != 1 { // only the title with a percent sign, not everything
		t.Errorf("q=%%25 found %v, want the one title that holds a percent sign", got)
	}
	if got := find("no such thing"); len(got) != 0 { // Rule 10: no match is an empty page
		t.Errorf("found %v", got)
	}
	if page := pageOf(t, s, got.ID, ListParams{Q: "no such thing"}); page.Total != 0 || page.Pages != 0 {
		t.Errorf("a search that matched nothing says total %d over %d pages", page.Total, page.Pages)
	}
}

func TestStoreNeverCountsFewerWithheldThanItListsFor(t *testing.T) {
	s := openStore(t)
	r := review("acme/api", t0)
	r.WithheldFindings = []WithheldFinding{withheld("a.go", "nit", "x", "y"), withheld("b.go", "nit", "x", "y")}
	got, err := s.Add(context.Background(), r) // Withheld left at zero
	if err != nil {
		t.Fatal(err)
	}
	if got.Withheld != 2 {
		t.Fatalf("count %d for a list of 2", got.Withheld)
	}
}

func TestStoreScrubsSecretsFromWhatWasWithheld(t *testing.T) {
	s := openStore(t)
	w := withheld("a.go", "error", "Check", "the key ghp_abcdefghijklmnopqrstuvwxyz0123456789 is not real")
	w.Title = "leaks ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	got, err := s.Add(context.Background(), dropped(review("acme/api", t0), w))
	if err != nil {
		t.Fatal(err)
	}
	read := pageOf(t, s, got.ID, ListParams{}).Items[0]
	for _, text := range []string{read.Reason, read.Title} {
		if strings.Contains(text, "ghp_") {
			t.Fatalf("a token reached the database: %q", text)
		}
	}
}

func TestStoreKeepsOnlyARevisedSeverityItKnowsAndANameThatIsPrintable(t *testing.T) {
	s := openStore(t)
	odd := withheld("a.go", "error", "bad\nname", "r")
	odd.Revised = "catastrophic"
	got, err := s.Add(context.Background(), dropped(review("acme/api", t0), odd))
	if err != nil {
		t.Fatal(err)
	}
	if w := pageOf(t, s, got.ID, ListParams{}).Items[0]; w.Revised != "" || w.By != "" {
		t.Fatalf("an unknown severity or an unprintable name was kept: %+v", w)
	}
}

// Rule 10: a review that dropped nothing is found, with an empty page. A review that is not
// there is another answer, and the two must not be mixed up.
func TestAReviewThatDroppedNothingHasAnEmptyPageAndAMissingOneIsNotFound(t *testing.T) {
	s := openStore(t)
	got, err := s.Add(context.Background(), review("acme/api", t0, finding("a.go", "error")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Withheld != 0 || got.WithheldListed != 0 {
		t.Fatalf("counted %d, listed %d", got.Withheld, got.WithheldListed)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "withheld") {
		t.Fatalf("the body mentions findings that were not dropped: %s", b)
	}
	if page := pageOf(t, s, got.ID, ListParams{}); page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("an empty review has %+v", page)
	}
	_, found, err := s.Withheld(context.Background(), strings.Repeat("0", 64), ListParams{Page: 1, PageSize: 20, Sort: "severity", Desc: true})
	if err != nil || found {
		t.Fatalf("a review that is not there: found %v, err %v", found, err)
	}
}

func TestTheSameReviewSentAgainDoesNotDoubleWhatItDropped(t *testing.T) {
	s := openStore(t)
	r := dropped(review("acme/api", t0), withheld("a.go", "error", "x", "y"), withheld("b.go", "nit", "x", "y"))
	first, err := s.Add(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Add(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID {
		t.Fatalf("ids differ: %s %s", first.ID, again.ID)
	}
	if page := pageOf(t, s, first.ID, ListParams{}); page.Total != 2 {
		t.Fatalf("a resend left %d findings, want 2", page.Total)
	}
}

// The review and what it dropped are one write. If the second part fails, there is no
// review with a count and no details, which would read as one kept before the details were.
func TestAReviewIsNotKeptWhenWhatItDroppedCannotBe(t *testing.T) {
	s := openStore(t)
	if err := s.db.Migrator().DropTable(&storedWithheld{}); err != nil {
		t.Fatal(err)
	}
	r := dropped(review("acme/api", t0), withheld("a.go", "error", "x", "y"))
	if _, err := s.Add(context.Background(), r); err == nil {
		t.Fatal("the write succeeded with nowhere to keep what was dropped")
	}
	if n := len(all(t, s)); n != 0 {
		t.Fatalf("a review was kept without its details: %d", n)
	}
}

func TestAReviewDatedMinutesAheadIsRefusedButSmallClockSkewIsNot(t *testing.T) {
	s := openStore(t)
	if _, err := s.Add(context.Background(), review("r", time.Now().Add(time.Minute))); err != nil {
		t.Fatalf("one minute of skew was refused: %v", err)
	}
	if _, err := s.Add(context.Background(), review("r", time.Now().Add(30*time.Minute))); err == nil {
		t.Fatal("a review dated 30 minutes ahead is invisible to every query and must be refused, not accepted")
	}
}

func TestAReviewSentWithoutATimeIsKeptOnceWhenSentAgain(t *testing.T) {
	s := openStore(t)
	r := Review{Repo: "acme/api", Commit: "abc", Result: "clean", Complete: true}
	a, _ := s.Add(context.Background(), r)
	time.Sleep(2 * time.Millisecond)
	b, _ := s.Add(context.Background(), r)
	if a.ID != b.ID || len(all(t, s)) != 1 {
		t.Fatalf("a retry with no at was kept twice: %d reviews", len(all(t, s)))
	}
}

func TestAResentReviewReturnsTheOneThatWasKeptNotTheOneJustSent(t *testing.T) {
	s := openStore(t)
	r := review("acme/api", t0, finding("a.go", "error"))
	r.Source = "first-sender"
	first, err := s.Add(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Source = "second-sender" // the id ignores who sent it, so this is the same review
	again, err := s.Add(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID || again.Source != "first-sender" {
		t.Errorf("a resend returned source %q, want the kept review's %q", again.Source, "first-sender")
	}
}

func TestAStoredBodyThatBelongsToAnotherReviewFailsTheRead(t *testing.T) {
	db := databasetest.One(t, Models())
	s := NewStore(db)
	a, _ := s.Add(context.Background(), review("acme/api", t0, finding("a.go", "error")))
	b, _ := s.Add(context.Background(), review("acme/web", t0.Add(time.Hour), finding("b.go", "error")))
	var other storedReview
	if err := db.Where("id = ?", b.ID).First(&other).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&storedReview{}).Where("id = ?", a.ID).Update("body", other.Body).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Review(context.Background(), a.ID); err == nil {
		t.Error("a row whose body is another review's was read as that review")
	}
}

func incomplete(r Review, why ...IncompleteReason) Review {
	r.Complete, r.Incomplete = false, why
	return r
}

func TestStoreKeepsWhyAReviewDidNotFinishAndReadsItBack(t *testing.T) {
	s := openStore(t)
	why := []IncompleteReason{{Kind: "stage", Name: "triage", Detail: "timeout"}, {Kind: "unread", Name: "a.go"}}
	kept, err := s.Add(context.Background(), incomplete(review("acme/api", t0), why...))
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Review(context.Background(), kept.ID)
	if err != nil || !ok {
		t.Fatalf("Review: found %v, err %v", ok, err)
	}
	if len(got.Incomplete) != 2 || got.Incomplete[0] != why[0] || got.Incomplete[1] != why[1] {
		t.Fatalf("stored reasons = %+v, want %+v", got.Incomplete, why)
	}
}

// cleaned runs the checks Add runs before storing, without a database, so these cases run
// wherever the tests do.
func cleaned(t *testing.T, r Review) Review {
	t.Helper()
	got, err := clean(r)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Rule 10: an incomplete review with no cause from its poster stores a reason that says so,
// because an empty list beside complete false reads as a review nobody looked into.
func TestAnIncompleteReviewWithNoCauseStoresThatTheCauseWasNotSent(t *testing.T) {
	got := cleaned(t, incomplete(review("acme/api", t0))).Incomplete
	if len(got) != 1 || got[0].Kind != "unknown" {
		t.Fatalf("reasons = %+v, want one unknown entry", got)
	}
}

func TestEveryKindTheRunnerSendsIsKeptAsItIs(t *testing.T) {
	var why []IncompleteReason
	for _, k := range []string{"unread", "stage", "practices", "skipped", "result"} {
		why = append(why, IncompleteReason{Kind: k, Name: "n", Detail: "d"})
	}
	for i, got := range cleaned(t, incomplete(review("acme/api", t0), why...)).Incomplete {
		if got.Kind != why[i].Kind {
			t.Errorf("kind %q was stored as %q", why[i].Kind, got.Kind)
		}
	}
}

func TestACompleteReviewKeepsNoReasonsEvenIfTheyAreSent(t *testing.T) {
	r := review("acme/api", t0)
	r.Incomplete = []IncompleteReason{{Kind: "stage", Name: "triage"}}
	if got := cleaned(t, r).Incomplete; len(got) != 0 {
		t.Fatalf("a complete review kept reasons: %+v", got)
	}
}

// The reason text comes from a runner and is printed on a page, so a token in it is scrubbed, a
// control character cannot break a line, and the list and each entry are bounded.
func TestStoredIncompleteReasonsAreScrubbedClippedAndBounded(t *testing.T) {
	var why []IncompleteReason
	for i := 0; i < maxIncomplete+20; i++ {
		why = append(why, IncompleteReason{Kind: "unread", Name: fmt.Sprintf("f%d.go", i)})
	}
	why[1] = IncompleteReason{Kind: "unread", Name: "ghp_abcdefghijklmnopqrstuvwxyz0123456789\nx" + strings.Repeat("y", 500)}
	why[2] = IncompleteReason{Kind: "stage", Detail: strings.Repeat("ab ", 96) + "ghp_abcdefghijklmnopqrstuvwxyz0123456789"}
	// 288 bytes of filler put the clip at byte 300, 12 bytes into the token: clipped first, the redactor
	// no longer sees a whole token and the stored text keeps "ghp_abcdefgh".
	why[0] = IncompleteReason{Kind: "made-up", Detail: "key ghp_abcdefghijklmnopqrstuvwxyz0123456789\nnext " + strings.Repeat("x", 2000)}
	got := cleaned(t, incomplete(review("acme/api", t0), why...)).Incomplete
	if len(got) != maxIncomplete {
		t.Fatalf("kept %d reasons, want %d", len(got), maxIncomplete)
	}
	if n := got[1].Name; strings.Contains(n, "ghp_") || strings.Contains(n, "\n") || len(n) > 200 {
		t.Errorf("name not scrubbed or clipped: %q", n)
	}
	if d := got[2].Detail; strings.Contains(d, "ghp_") {
		t.Errorf("a token cut by the clip survived: %q", d[280:])
	}
	if last := got[len(got)-1]; !strings.Contains(last.Detail, "more causes were not kept") {
		t.Errorf("the cut is not stated: %+v", last)
	}
	first := got[0]
	if first.Kind != "other" {
		t.Errorf("kind = %q, want other for an unknown kind", first.Kind)
	}
	if strings.Contains(first.Detail, "ghp_") {
		t.Errorf("a token survived: %q", first.Detail)
	}
	if strings.Contains(first.Detail, "\n") {
		t.Errorf("a newline survived: %q", first.Detail)
	}
	if len(first.Detail) > 300 {
		t.Errorf("detail is %d bytes, want at most 300", len(first.Detail))
	}
}

func TestRewordingWhyAReviewDidNotFinishDoesNotMakeItADifferentReview(t *testing.T) {
	a := cleaned(t, incomplete(review("acme/api", t0), IncompleteReason{Kind: "stage", Name: "triage", Detail: "timeout"}))
	b := cleaned(t, incomplete(review("acme/api", t0), IncompleteReason{Kind: "stage", Name: "triage", Detail: "failed"}))
	none := cleaned(t, incomplete(review("acme/api", t0)))
	if a.ID != b.ID || a.ID != none.ID {
		t.Fatalf("ids differ: %s, %s, %s", a.ID, b.ID, none.ID)
	}
	other := cleaned(t, incomplete(review("acme/other", t0), IncompleteReason{Kind: "stage", Name: "triage", Detail: "timeout"}))
	if other.ID == a.ID {
		t.Fatal("a different repository must be a different review")
	}
}

func TestReviewWindowExcludesUnrelatedRowsBeforeDecoding(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	if _, err := s.Add(ctx, review("acme/api", t0)); err != nil {
		t.Fatal(err)
	}
	if err := s.db.WithContext(ctx).Create(&storedReview{ID: "invalid-body", Repo: "acme/other", At: t0, Body: []byte("invalid JSON")}).Error; err != nil {
		t.Fatal(err)
	}
	if v, err := s.View(ctx, Query{Repo: "acme/api", Now: t0, Days: 1}); err != nil || v.Len() != 1 {
		t.Fatalf("repo window: %+v, %v", v, err)
	}
	if _, err := s.View(ctx, Query{Now: t0, Days: 1}); err == nil {
		t.Fatal("unfiltered query did not report the corrupt row")
	}
}

func TestReviewWindowRefusesUnboundedRanges(t *testing.T) {
	var store Store
	for _, q := range []Query{{Days: 1}, {Now: t0, Days: MaxDays + 1}, {Now: t0, Days: -1}} {
		if _, err := store.View(t.Context(), q); !errors.Is(err, ErrInvalid) {
			t.Errorf("View(%+v) = %v, want validation error before opening SQL", q, err)
		}
	}
}

func TestFindingFieldsRedactBeforeTruncating(t *testing.T) {
	value := func(n int) string { return strings.Repeat("x", n-10) + " ghp_" + strings.Repeat("Z", 36) }
	f := Finding{Path: "main.go", Severity: "warning", Title: value(300), Rationale: value(maxText), Unresolved: value(300), Class: value(60), Category: value(60)}
	r, err := clean(Review{Repo: "acme/api", WithheldFindings: []WithheldFinding{{Finding: f, By: value(100), Reason: value(maxText)}}})
	if err != nil || len(r.WithheldFindings) != 1 {
		t.Fatalf("review: %+v, %v", r, err)
	}
	w := r.WithheldFindings[0]
	for field, got := range map[string]string{"title": w.Title, "rationale": w.Rationale, "unresolved": w.Unresolved, "class": w.Class, "category": w.Category, "by": w.By, "reason": w.Reason} {
		if strings.Contains(got, "ghp_") || !strings.Contains(got, "REDACTED") {
			t.Errorf("%s was not redacted before truncation", field)
		}
	}
}

func TestReviewWindowRefusesTooManyRowsInsteadOfReturningPartialResults(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	rows := make([]storedReview, 10_001)
	for i := range rows {
		id := fmt.Sprint(i)
		rows[i] = storedReview{ID: id, Repo: "acme/api", At: t0, Body: fmt.Appendf(nil, `{"id":%q}`, id)}
	}
	if err := s.db.WithContext(ctx).CreateInBatches(rows, 250).Error; err != nil {
		t.Fatal(err)
	}
	q := Query{Repo: "acme/api", Now: t0, Days: 1}
	if v, err := s.View(ctx, q); v != nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized window: view returned = %t, error = %v", v != nil, err)
	}
	if err := s.db.WithContext(ctx).Delete(&rows[0]).Error; err != nil {
		t.Fatal(err)
	}
	if v, err := s.View(ctx, q); err != nil || v.Len() != 10_000 {
		t.Fatalf("window at cap: view returned = %t, error = %v", v != nil, err)
	}
}
