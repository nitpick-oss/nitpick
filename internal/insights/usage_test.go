package insights

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func submitted(t *testing.T, report string) Review {
	t.Helper()
	var sub Submission
	body := `{"repo":"acme/api","report":` + report + `}`
	if err := json.Unmarshal([]byte(body), &sub); err != nil {
		t.Fatal(err)
	}
	return sub.Review("ci")
}

func ptr[T any](v T) *T { return &v }

func TestASubmissionSumsTheTokensOfEveryMeteredCall(t *testing.T) {
	r := submitted(t, `{"result":"clean","complete":true,"findings":[],"elapsed_ms":4200,
		"usage":{"metered":true,"tokens_complete":true,"attempts":[
			{"usage":{"prompt_tokens":1000,"completion_tokens":200}},
			{"usage":{"prompt_tokens":300,"completion_tokens":50}}]}}`)

	if r.Tokens == nil || *r.Tokens != 1550 {
		t.Errorf("tokens = %v, want 1550 (prompt plus completion over both calls)", r.Tokens)
	}
	if r.DurationMS == nil || *r.DurationMS != 4200 {
		t.Errorf("duration = %v, want 4200", r.DurationMS)
	}
}

// A partial sum is a lower bound and would be read as the review's tokens, so each way a total
// cannot be said leaves it unset and not low.
func TestTokensAreNotKeptWhenTheyCannotBeSaidInFull(t *testing.T) {
	for name, usage := range map[string]string{
		"no usage block":                               ``,
		"no meter installed":                           `"usage":{"metered":false,"tokens_complete":false,"attempts":null}`,
		"a call with no usage":                         `"usage":{"metered":true,"tokens_complete":false,"attempts":[{"usage":{"prompt_tokens":10,"completion_tokens":1}},{"usage":null}]}`,
		"complete flag is false":                       `"usage":{"metered":true,"tokens_complete":false,"attempts":[{"usage":{"prompt_tokens":10,"completion_tokens":1}}]}`,
		"attempt lacks usage but flag claims complete": `"usage":{"metered":true,"tokens_complete":true,"attempts":[{"usage":null}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			report := `{"result":"clean","complete":true,"findings":[]}`
			if usage != "" {
				report = `{"result":"clean","complete":true,"findings":[],` + usage + `}`
			}

			if got := submitted(t, report).Tokens; got != nil {
				t.Errorf("tokens = %d, want unset", *got)
			}
		})
	}
}

// A metered run that made no model call used no tokens, which is a measurement and not a gap.
func TestAMeteredReviewWithNoModelCallUsedZeroTokens(t *testing.T) {
	r := submitted(t, `{"result":"clean","complete":true,"findings":[],"usage":{"metered":true,"tokens_complete":true,"attempts":[]}}`)

	if r.Tokens == nil || *r.Tokens != 0 {
		t.Errorf("tokens = %v, want a set zero", r.Tokens)
	}
}

func TestAReviewWithNoReportedDurationLeavesItUnsetAndNotZero(t *testing.T) {
	if got := submitted(t, `{"result":"clean","complete":true,"findings":[]}`).DurationMS; got != nil {
		t.Errorf("duration = %d, want unset", *got)
	}
}

func TestTheSameReviewRetriedWithDifferentUsageIsOneReview(t *testing.T) {
	a := review("acme/api", t0, finding("a.go", "error"))
	b := a
	a.Tokens, a.DurationMS = ptr(100), ptr(int64(1000))
	b.Tokens, b.DurationMS = ptr(900), ptr(int64(9000))

	ca, err := clean(a)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := clean(b)
	if err != nil {
		t.Fatal(err)
	}
	if ca.ID != cb.ID {
		t.Errorf("ids differ: a retry that took longer was stored as a second review")
	}
}

func TestANegativeTokenOrDurationIsRefused(t *testing.T) {
	for name, r := range map[string]Review{
		"tokens":   {Tokens: ptr(-1)},
		"duration": {DurationMS: ptr(int64(-5))},
	} {
		t.Run(name, func(t *testing.T) {
			r.Repo, r.At, r.Result, r.Complete = "acme/api", t0, "clean", true

			if _, err := clean(r); err == nil {
				t.Error("a negative measurement was accepted")
			}
		})
	}
}

func usageStore(t *testing.T) *Store {
	t.Helper()
	s := openStore(t)
	add := func(r Review) {
		t.Helper()
		if _, err := s.Add(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	day := 24 * time.Hour
	a := review("acme/api", t0.Add(-1*day), finding("a.go", "error"))
	a.Commit, a.Tokens, a.DurationMS = "c1", ptr(1000), ptr(int64(2000))
	b := review("acme/api", t0.Add(-1*day), finding("b.go", "nit"))
	b.Commit, b.Tokens, b.DurationMS = "c2", ptr(500), ptr(int64(4000))
	c := review("acme/api", t0.Add(-1*day), finding("c.go", "nit"))
	c.Commit = "c3" // a poster that reports neither
	d := review("acme/api", t0.Add(-9*day), finding("d.go", "nit"))
	d.Commit, d.Tokens = "c4", ptr(250)
	for _, r := range []Review{a, b, c, d} {
		add(r)
	}
	return s
}

// The totals say how many reviews they cover, so a review that reported nothing is neither a
// zero in the sum nor a silent hole in the average.
func TestTheOverviewTotalsCoverOnlyTheReviewsThatReportedThem(t *testing.T) {
	q := Query{Now: t0, Days: 30}

	o := viewAt(t, usageStore(t), q).Overview(q)

	want := Usage{TokenReviews: 3, Tokens: 1750, DurationReviews: 2, DurationMS: 6000}
	if o.Reviews != 4 || o.Usage != want {
		t.Errorf("reviews = %d, usage = %+v, want 4 reviews and %+v", o.Reviews, o.Usage, want)
	}
}

func TestAPeriodWhereNoReviewReportedHasNoReviewsCounted(t *testing.T) {
	s := openStore(t)
	if _, err := s.Add(context.Background(), review("acme/api", t0.Add(-time.Hour), finding("a.go", "nit"))); err != nil {
		t.Fatal(err)
	}
	q := Query{Now: t0, Days: 30}

	o := viewAt(t, s, q).Overview(q)

	if o.Reviews != 1 || o.Usage != (Usage{}) {
		t.Errorf("reviews = %d, usage = %+v, want one review and nothing reported", o.Reviews, o.Usage)
	}
}

func TestTokensAreCountedPerDayAndFoldedIntoWeeksAndMonths(t *testing.T) {
	q := Query{Now: t0, Days: 30}
	v := viewAt(t, usageStore(t), q)

	days := v.Series(q)
	var tokens, reporting int
	for _, p := range days {
		tokens += p.Tokens
		reporting += p.TokenReviews
	}
	if last := days[len(days)-2]; last.Tokens != 1500 || last.TokenReviews != 2 || last.Reviews != 3 {
		t.Errorf("the day with three reviews = %+v, want 1500 tokens over 2 of 3", last)
	}
	if tokens != 1750 || reporting != 3 {
		t.Errorf("days sum to %d tokens over %d reviews, want 1750 over 3", tokens, reporting)
	}
	for _, b := range []Bucket{BucketWeek, BucketMonth} {
		var folded, over int
		for _, p := range v.Bucketed(q, b) {
			folded += p.Tokens
			over += p.TokenReviews
		}
		if folded != tokens || over != reporting {
			t.Errorf("%s buckets sum to %d tokens over %d reviews, want %d over %d: folding lost some", b, folded, over, tokens, reporting)
		}
	}
}

// A re-sent review keeps what it was first stored with. The retry is the same review whatever it
// reports, so its usage is dropped, and the stored review reads as not recorded and not as the
// retry's numbers.
func TestAReviewResentWithUsageKeepsTheUsageItWasFirstStoredWith(t *testing.T) {
	s := openStore(t)
	first := review("acme/api", t0, finding("a.go", "error"))
	retry := first
	retry.Tokens, retry.DurationMS = ptr(900), ptr(int64(9000))
	a, err := s.Add(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}

	b, err := s.Add(context.Background(), retry)

	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID {
		t.Fatalf("ids differ: %s and %s, the retry was stored as a second review", a.ID, b.ID)
	}
	if b.Tokens != nil || b.DurationMS != nil {
		t.Errorf("tokens = %v, duration = %v, want the first post's unset values", b.Tokens, b.DurationMS)
	}
	stored, ok, err := s.Review(context.Background(), a.ID)
	if err != nil || !ok || stored.Tokens != nil || stored.DurationMS != nil {
		t.Errorf("stored = %+v (found %v, err %v), want the usage still unset", stored, ok, err)
	}
}

func TestASubmissionKeepsTheScopeTheRunReported(t *testing.T) {
	r := submitted(t, `{"result":"clean","complete":true,"findings":[],"scope":{"files":4,"lines":120}}`)

	if r.Scope == nil || *r.Scope != (Scope{Files: 4, Lines: 120}) {
		t.Errorf("scope = %v, want 4 files and 120 lines", r.Scope)
	}
}

// A run that read nothing sends a scope of zero, which is a measurement. A report with no scope key
// is a poster that predates it, and its review must not read as one that read nothing.
func TestAScopeOfZeroIsKeptAndAMissingScopeIsNot(t *testing.T) {
	zero := submitted(t, `{"result":"clean","complete":true,"findings":[],"scope":{"files":0,"lines":0}}`)
	none := submitted(t, `{"result":"clean","complete":true,"findings":[]}`)

	if zero.Scope == nil || *zero.Scope != (Scope{}) {
		t.Errorf("a reported zero scope = %v, want a set zero", zero.Scope)
	}
	if none.Scope != nil {
		t.Errorf("a report with no scope = %+v, want unset", *none.Scope)
	}
}

func TestANegativeScopeIsRefused(t *testing.T) {
	for name, scope := range map[string]*Scope{"files": {Files: -1}, "lines": {Lines: -1}} {
		t.Run(name, func(t *testing.T) {
			r := review("acme/api", t0, finding("a.go", "nit"))
			r.Scope = scope

			if _, err := clean(r); err == nil {
				t.Error("a negative scope was accepted")
			}
		})
	}
}

func TestTheSameReviewRetriedWithADifferentScopeIsOneReview(t *testing.T) {
	a := review("acme/api", t0, finding("a.go", "error"))
	b := a
	a.Scope, b.Scope = &Scope{Files: 1, Lines: 10}, &Scope{Files: 9, Lines: 900}

	ca, err := clean(a)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := clean(b)
	if err != nil {
		t.Fatal(err)
	}
	if ca.ID != cb.ID {
		t.Error("ids differ: a retry that read a different scope was stored as a second review")
	}
}

func scopeStore(t *testing.T) *Store {
	t.Helper()
	s := openStore(t)
	day := 24 * time.Hour
	a := review("acme/api", t0.Add(-1*day), finding("a.go", "error"))
	a.Commit, a.Scope = "c1", &Scope{Files: 3, Lines: 100}
	b := review("acme/api", t0.Add(-1*day), finding("b.go", "nit"))
	b.Commit, b.Scope = "c2", &Scope{Files: 0, Lines: 0}
	c := review("acme/api", t0.Add(-1*day), finding("c.go", "nit"))
	c.Commit = "c3" // a poster that reports no scope
	d := review("acme/api", t0.Add(-9*day), finding("d.go", "nit"))
	d.Commit, d.Scope = "c4", &Scope{Files: 2, Lines: 50}
	for _, r := range []Review{a, b, c, d} {
		if _, err := s.Add(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestTheOverviewCountsFilesAndLinesOverTheReviewsThatReportedAScope(t *testing.T) {
	q := Query{Now: t0, Days: 30}

	o := viewAt(t, scopeStore(t), q).Overview(q)

	// Three reviews reported, one of them a reported zero, and one did not report at all.
	if o.Reviews != 4 || o.Usage.ScopeReviews != 3 || o.Usage.Files != 5 || o.Usage.Lines != 150 {
		t.Errorf("reviews = %d, usage = %+v, want 4 reviews and 3 reporting 5 files and 150 lines", o.Reviews, o.Usage)
	}
}

func TestLinesAreCountedPerDayAndFoldedIntoWeeksAndMonths(t *testing.T) {
	q := Query{Now: t0, Days: 30}
	v := viewAt(t, scopeStore(t), q)

	days := v.Series(q)
	if last := days[len(days)-2]; last.Lines != 100 || last.ScopeReviews != 2 || last.Reviews != 3 {
		t.Errorf("the day with three reviews = %+v, want 100 lines over 2 of 3", last)
	}
	for _, b := range []Bucket{BucketWeek, BucketMonth} {
		var lines, over int
		for _, p := range v.Bucketed(q, b) {
			lines += p.Lines
			over += p.ScopeReviews
		}
		if lines != 150 || over != 3 {
			t.Errorf("%s buckets sum to %d lines over %d reviews, want 150 over 3: folding lost some", b, lines, over)
		}
	}
}

// A category is free text the model chose, so the overview counts every finding under one, most
// frequent first, and keeps the findings that have none under the empty label and not out of the sum.
func TestTheOverviewCountsFindingsByCategoryAndKeepsTheUncategorised(t *testing.T) {
	s := openStore(t)
	q := Query{Now: t0, Days: 30}
	f := func(path, category string) Finding {
		x := finding(path, "warning")
		x.Category = category
		return x
	}
	r := review("acme/api", t0.Add(-time.Hour), f("a.go", "security"), f("b.go", "correctness"), f("c.go", "correctness"), f("d.go", ""))
	if _, err := s.Add(context.Background(), r); err != nil {
		t.Fatal(err)
	}

	o := viewAt(t, s, q).Overview(q)

	want := []Count{{"correctness", 2}, {"", 1}, {"security", 1}}
	if !reflect.DeepEqual(o.ByCategory, want) {
		t.Errorf("by category = %+v, want %+v", o.ByCategory, want)
	}
}

// Rule 10: a window with no finding answers an empty list, which encodes as [] and not as null, so
// the page can tell no findings from a server that sends no breakdown.
func TestAnEmptyWindowAnswersNoCategoriesAsAnEmptyList(t *testing.T) {
	q := Query{Now: t0, Days: 30}
	o := viewAt(t, openStore(t), q).Overview(q)
	body, err := json.Marshal(o)
	if err != nil || !strings.Contains(string(body), `"by_category":[]`) {
		t.Errorf("overview = %s, %v, want by_category as an empty list", body, err)
	}
}

func TestCommentsPostedDistinguishesZeroFromUnreportedAndRejectsNegative(t *testing.T) {
	zero := submitted(t, `{"result":"clean","complete":true,"findings":[],"comments_posted":0}`)
	none := submitted(t, `{"result":"clean","complete":true,"findings":[]}`)
	if zero.CommentsPosted == nil || *zero.CommentsPosted != 0 {
		t.Fatalf("reported zero comments_posted = %v, want 0", zero.CommentsPosted)
	}
	if none.CommentsPosted != nil {
		t.Fatalf("unreported comments_posted = %v, want nil", *none.CommentsPosted)
	}

	s := openStore(t)
	bad := review("acme/api", t0, finding("a.go", "warning"))
	bad.CommentsPosted = ptr(-1)
	if _, err := s.Add(context.Background(), bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative comments_posted err = %v, want ErrInvalid", err)
	}

	r1 := review("acme/api", t0.Add(-2*time.Hour), finding("a.go", "warning"))
	r1.Commit, r1.CommentsPosted = "c1", ptr(4)
	r2 := review("acme/api", t0.Add(-time.Hour), finding("b.go", "warning"))
	r2.Commit, r2.CommentsPosted = "c2", ptr(0)
	r3 := review("acme/api", t0, finding("c.go", "warning"))
	r3.Commit = "c3"
	for _, r := range []Review{r1, r2, r3} {
		if _, err := s.Add(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	q := Query{Now: t0, Days: 30}
	o := viewAt(t, s, q).Overview(q)
	if o.Usage.CommentReviews != 2 || o.Usage.CommentsPosted != 4 {
		t.Fatalf("usage comments = (%d over %d reviews), want (4 over 2 reviews)", o.Usage.CommentsPosted, o.Usage.CommentReviews)
	}
}
