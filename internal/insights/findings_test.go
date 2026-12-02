package insights

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

// mixed is a review of 25 findings that differ in every field a filter or a sort reads.
// Four share one path and line, so only the order they arrived in tells them apart.
func mixed() Review {
	sevs := []string{"nit", "info", "warning", "error", "critical"}
	var fs []Finding
	for i := range 25 {
		f := Finding{
			Path: fmt.Sprintf("pkg/f%d.go", i%5), Line: 10 + i%3, Severity: sevs[i%5],
			Class: []string{"bug", "style", "security"}[i%3], Title: fmt.Sprintf("title %02d", i),
			Rationale: fmt.Sprintf("because of reason %d", i),
		}
		if i%4 == 0 {
			f.Unresolved = "no check ran"
		}
		fs = append(fs, f)
	}
	fs[7].Title = "100%_sure"
	fs[8].Rationale = "mentions the Needle here"
	return review("acme/api", t0, fs...)
}

func findingsPage(t *testing.T, s *Store, id string, p FindingParams) FindingsPage {
	t.Helper()
	if p.Page == 0 {
		p.Page = 1
	}
	if p.PageSize == 0 {
		p.PageSize = 100
	}
	if p.Sort == "" {
		p.Sort, p.Desc = reviewFindingSorts.def, reviewFindingSorts.defDesc
	}
	got, found, err := s.Findings(context.Background(), id, p)
	if err != nil || !found {
		t.Fatalf("findings: found %v, err %v", found, err)
	}
	return got
}

// The page and the total must agree, and a sort must give every finding exactly once across
// pages, in one order that does not change between requests.
func TestEveryPageOfEverySortHoldsWhatTheTotalSaysAndNoFindingTwice(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		kept, err := s.Add(context.Background(), mixed())
		if err != nil {
			t.Fatal(err)
		}
		for _, sort := range reviewFindingSorts.allowed {
			for _, desc := range []bool{false, true} {
				var seen []string
				for page := 1; ; page++ {
					got := findingsPage(t.T, s, kept.ID, FindingParams{ListParams: ListParams{Page: page, PageSize: 4, Sort: sort, Desc: desc}})
					if got.Total != 25 || got.Pages != 7 {
						t.Fatalf("%s desc=%v page %d: total %d, pages %d", sort, desc, page, got.Total, got.Pages)
					}
					want := 4
					if page == 7 {
						want = 1
					}
					if len(got.Items) != want {
						t.Fatalf("%s desc=%v page %d holds %d, want %d", sort, desc, page, len(got.Items), want)
					}
					for _, f := range got.Items {
						seen = append(seen, f.Title)
					}
					if page == got.Pages {
						break
					}
				}
				unique := map[string]bool{}
				for _, title := range seen {
					unique[title] = true
				}
				whole := findingsPage(t.T, s, kept.ID, FindingParams{ListParams: ListParams{Page: 1, PageSize: 100, Sort: sort, Desc: desc}})
				var one []string
				for _, f := range whole.Items {
					one = append(one, f.Title)
				}
				if len(unique) != 25 || strings.Join(seen, ",") != strings.Join(one, ",") {
					t.Errorf("%s desc=%v: pages of four read %d distinct findings, and not in the order of one page", sort, desc, len(unique))
				}
			}
		}
	})
}

func TestTheDefaultSortIsMostSevereFirstAndEachSortOrdersByItsOwnField(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		kept, _ := s.Add(context.Background(), mixed())
		titles := func(p FindingParams) []Finding { return findingsPage(t.T, s, kept.ID, p).Items }

		def := titles(FindingParams{})
		if def[0].Severity != "critical" || def[24].Severity != "nit" {
			t.Errorf("default order runs %s .. %s", def[0].Severity, def[24].Severity)
		}
		asc := titles(FindingParams{ListParams: ListParams{Sort: "severity"}})
		if asc[0].Severity != "nit" {
			t.Errorf("severity ascending starts with %s", asc[0].Severity)
		}
		byPath := titles(FindingParams{ListParams: ListParams{Sort: "path"}})
		for i := 1; i < len(byPath); i++ {
			a, b := byPath[i-1], byPath[i]
			if a.Path > b.Path || (a.Path == b.Path && a.Line > b.Line) {
				t.Fatalf("path order broke at %d: %s:%d before %s:%d", i, a.Path, a.Line, b.Path, b.Line)
			}
		}
		byClass := titles(FindingParams{ListParams: ListParams{Sort: "class", Desc: true}})
		for i := 1; i < len(byClass); i++ {
			if byClass[i-1].Class < byClass[i].Class {
				t.Fatalf("class descending broke at %d", i)
			}
		}
	})
}

func TestEachFilterNarrowsTheTotalAndAllStaysTheReviewsOwn(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		kept, _ := s.Add(context.Background(), mixed())
		count := func(p FindingParams) FindingsPage { return findingsPage(t.T, s, kept.ID, p) }

		cases := []struct {
			name string
			p    FindingParams
			want int
		}{
			{"one severity", FindingParams{Severities: []string{"error"}}, 5},
			{"two severities", FindingParams{Severities: []string{"error", "critical"}}, 10},
			{"a class", FindingParams{Class: "security"}, 8},
			{"a path", FindingParams{Path: "F3.GO"}, 5},
			{"settled", FindingParams{Settled: "true"}, 18},
			{"not settled", FindingParams{Settled: "false"}, 7},
			{"a search in a title", FindingParams{ListParams: ListParams{Q: "TITLE 03"}}, 1},
			{"a search in a rationale", FindingParams{ListParams: ListParams{Q: "needle"}}, 1},
			{"a search in a path", FindingParams{ListParams: ListParams{Q: "f4.go"}}, 5},
			{"two filters together", FindingParams{Severities: []string{"nit"}, Settled: "false"}, 2},
			{"a pattern character is text", FindingParams{ListParams: ListParams{Q: "100%_sure"}}, 1},
			{"a percent alone is not a wildcard", FindingParams{ListParams: ListParams{Q: "%"}}, 1},
		}
		for _, c := range cases {
			got := count(c.p)
			if got.Total != c.want || got.All != 25 {
				t.Errorf("%s: matched %d of %d, want %d of 25", c.name, got.Total, got.All, c.want)
			}
		}
		if got := count(FindingParams{Severities: []string{"error"}}); strings.Join(got.Classes, ",") != "bug,security,style" {
			t.Errorf("classes follow the filter: %v", got.Classes)
		}
	})
}

// Rule 10: a filter that matches nothing and a review that has nothing are different answers,
// and a review that is not there is a third.
func TestAFilterThatMatchesNothingIsToldApartFromAReviewWithNoFindings(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		full, _ := s.Add(context.Background(), mixed())
		empty, _ := s.Add(context.Background(), review("acme/empty", t0))

		none := findingsPage(t.T, s, full.ID, FindingParams{ListParams: ListParams{Q: "no such text anywhere"}})
		if none.Total != 0 || len(none.Items) != 0 || none.All != 25 {
			t.Errorf("a miss: %+v", none)
		}
		bare := findingsPage(t.T, s, empty.ID, FindingParams{})
		if bare.Total != 0 || bare.All != 0 || len(bare.Items) != 0 || bare.Classes == nil {
			t.Errorf("a review with none: %+v", bare)
		}
		past := findingsPage(t.T, s, full.ID, FindingParams{ListParams: ListParams{Page: 9, PageSize: 4, Sort: "severity", Desc: true}})
		if len(past.Items) != 0 || past.Total != 25 {
			t.Errorf("past the end: %+v", past)
		}
		_, found, err := s.Findings(context.Background(), strings.Repeat("0", 64), FindingParams{ListParams: ListParams{Page: 1, PageSize: 20, Sort: "severity"}})
		if err != nil || found {
			t.Errorf("a missing review: found %v, err %v", found, err)
		}
	})
}

// A review stored before findings had rows still has them in its body. The first read
// gives it rows, and a second read must not give it any again.
func TestAReviewStoredBeforeFindingsHadRowsIsGivenThemOnceOnFirstRead(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		kept, _ := s.Add(context.Background(), mixed())
		if err := s.db.Where("review_id = ?", kept.ID).Delete(&storedFinding{}).Error; err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if got := findingsPage(t.T, s, kept.ID, FindingParams{}); got.All != 25 || got.Total != 25 {
				t.Fatalf("after the backfill: %+v", got)
			}
		}
		var n int64
		s.db.Model(&storedFinding{}).Where("review_id = ?", kept.ID).Count(&n)
		if n != 25 {
			t.Errorf("%d rows, want 25", n)
		}
	})
}

func TestAReviewAndItsFindingRowsAreOneWriteAndASecondSendAddsNone(t *testing.T) {
	s := openStore(t)
	if err := s.db.Migrator().DropTable(&storedFinding{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(context.Background(), mixed()); err == nil {
		t.Fatal("the write succeeded with nowhere to keep the findings")
	}
	if n := len(all(t, s)); n != 0 {
		t.Fatalf("a review was kept without its findings: %d", n)
	}
	s = openStore(t)
	first, _ := s.Add(context.Background(), mixed())
	if _, err := s.Add(context.Background(), mixed()); err != nil {
		t.Fatal(err)
	}
	if got := findingsPage(t, s, first.ID, FindingParams{}); got.All != 25 {
		t.Fatalf("a resend left %d findings", got.All)
	}
}

func TestAFindingKeepsItsUnresolvedReasonWithoutASecretAndAnUnsettledOneIsCounted(t *testing.T) {
	s := openStore(t)
	f := finding("a.go", "error")
	f.Unresolved = "expert said ghp_abcdefghijklmnopqrstuvwxyz0123456789 is live"
	kept, err := s.Add(context.Background(), review("acme/api", t0, f, finding("b.go", "nit")))
	if err != nil {
		t.Fatal(err)
	}
	got := findingsPage(t, s, kept.ID, FindingParams{Settled: "false"})
	if got.Total != 1 || strings.Contains(got.Items[0].Unresolved, "ghp_") || got.Items[0].Unresolved == "" {
		t.Fatalf("unsettled = %+v", got.Items)
	}
}

func TestTheFindingsRouteTakesTheListParametersAndRefusesWhatItDoesNotKnow(t *testing.T) {
	ts, _ := newHub(t)
	rv, _ := json.Marshal(map[string]any{"repo": "acme/api", "at": "2026-10-31T10:00:00Z", "report": map[string]any{"result": "findings", "complete": true, "findings": mixed().Findings}})
	_, body := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, string(rv))
	var made struct {
		ID string `json:"id"`
	}
	if json.Unmarshal([]byte(body), &made) != nil || made.ID == "" {
		t.Fatalf("post: %s", body)
	}
	base := ts.URL + "/v1/reviews/" + made.ID + "/findings"
	read := func(query string) FindingsPage {
		t.Helper()
		code, b := do(t, "GET", base+query, readSecret, "")
		var page FindingsPage
		if code != http.StatusOK || json.Unmarshal([]byte(b), &page) != nil {
			t.Fatalf("%s: %d %s", query, code, b)
		}
		return page
	}
	if p := read("?severity=error,critical&settled=false&class=bug&page_size=2&sort=path&order=asc"); p.PageSize != 2 || len(p.Items) > 2 || p.All != 25 || p.Total > 10 {
		t.Errorf("combined = %+v", p)
	}
	if p := read("?q=" + url.QueryEscape("100%_sure")); p.Total != 1 {
		t.Errorf("a search = %+v", p)
	}
	for _, bad := range []string{"?severity=huge", "?severity=error,huge", "?settled=maybe", "?sort=title", "?page_size=101", "?q=" + strings.Repeat("x", 201), "?path=" + strings.Repeat("x", 201), "?class=" + strings.Repeat("x", 201)} {
		if code, _ := do(t, "GET", base+bad, readSecret, ""); code != http.StatusBadRequest {
			t.Errorf("%s answered %d, want 400", bad, code)
		}
	}
	if code, _ := do(t, "GET", base, "", ""); code != http.StatusUnauthorized {
		t.Errorf("no token answered %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/reviews/"+strings.Repeat("0", 64)+"/findings", readSecret, ""); code != http.StatusNotFound {
		t.Errorf("a missing review answered %d", code)
	}
}

// A page of one review must not decode the review's body, which holds all its findings. A body
// that cannot be decoded still serves its rows, which only a read that skips it can do.
func TestAPageOfFindingsDoesNotReadTheReviewBody(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		s := NewStore(t.DB)
		kept, _ := s.Add(context.Background(), mixed())
		if err := s.db.Model(&storedReview{}).Where("id = ?", kept.ID).Update("body", []byte("not json")).Error; err != nil {
			t.Fatal(err)
		}
		if got := findingsPage(t.T, s, kept.ID, FindingParams{}); got.Total != 25 {
			t.Fatalf("total %d", got.Total)
		}
	})
}
