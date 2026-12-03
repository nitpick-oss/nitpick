package insights

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const overlayReport = `{"result":"clean","complete":true,"findings":[],"learnings":{"state":"retrieved","revision":"base1","digest":"d1","applicable":2,"retrieved":1,"total":2,
 "entries":[{"id":"context","title":"Handler context","classes":["correctness"],"languages":["go"],"paths":["internal/http/**"],"classification":"convention","source_url":"https://example.test/1","approved_by":"operator","content_hash":"h1"},
            {"id":"second","title":"Second"}]}}`

func TestAReportsOverlayIsKeptWithItsEntries(t *testing.T) {
	r := submitted(t, overlayReport)

	c, err := clean(r)
	if err != nil {
		t.Fatal(err)
	}

	l := c.Learnings
	if l == nil || l.State != "retrieved" || l.Revision != "base1" || l.Applicable != 2 || l.Retrieved != 1 || l.Total != 2 || len(l.Entries) != 2 || l.Entries[0].ApprovedBy != "operator" {
		t.Errorf("learnings = %+v", l)
	}
}

// The CLI prints a learnings block for every run, with no state when the overlay is off. That is
// no report of an overlay, and must not read as a repository whose overlay holds nothing.
func TestARunWithTheOverlayOffReportsNoLearnings(t *testing.T) {
	for name, report := range map[string]string{
		"no block":      `{"result":"clean","complete":true,"findings":[]}`,
		"empty block":   `{"result":"clean","complete":true,"findings":[],"learnings":{"state":"","applicable":0,"retrieved":0,"entries":null,"total":0}}`,
		"disabled":      `{"result":"clean","complete":true,"findings":[],"learnings":{"state":"disabled","applicable":0,"retrieved":0,"entries":null,"total":0}}`,
		"stateless one": `{"result":"clean","complete":true,"findings":[],"learnings":{"applicable":3}}`,
	} {
		if got := submitted(t, report).Learnings; got != nil {
			t.Errorf("%s: learnings = %+v, want none reported", name, got)
		}
	}
}

// An overlay of no entries and a poster that predates the list differ: the first is an empty list,
// the second has none, and the page says which.
func TestAnEmptyOverlayIsNotAReportThatNamedNoList(t *testing.T) {
	empty, err := clean(submitted(t, `{"result":"clean","complete":true,"findings":[],"learnings":{"state":"no applicable entries","entries":[],"total":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	older, err := clean(submitted(t, `{"result":"clean","complete":true,"findings":[],"learnings":{"state":"retrieved","applicable":2,"retrieved":2}}`))
	if err != nil {
		t.Fatal(err)
	}

	if empty.Learnings == nil || empty.Learnings.Entries == nil {
		t.Errorf("an empty overlay = %+v, want an empty list", empty.Learnings)
	}
	if older.Learnings == nil || older.Learnings.Entries != nil {
		t.Errorf("a report with no list = %+v, want no list", older.Learnings)
	}
	raw, _ := json.Marshal(empty.Learnings)
	if !strings.Contains(string(raw), `"entries":[]`) {
		t.Errorf("an empty overlay encodes as %s, want entries as []", raw)
	}
}

func TestMoreEntriesThanTheCapAreCutAndTheTotalKeepsTheTruth(t *testing.T) {
	var entries []LearningEntry
	for i := 0; i < MaxLearningEntries+10; i++ {
		entries = append(entries, LearningEntry{ID: fmt.Sprintf("e%03d", i), Title: "t"})
	}
	r := review("acme/api", t0, finding("a.go", "error"))
	r.Learnings = &Learnings{State: "loaded", Total: MaxLearningEntries + 10, Entries: entries}

	c, err := clean(r)
	if err != nil {
		t.Fatal(err)
	}

	if len(c.Learnings.Entries) != MaxLearningEntries || c.Learnings.Total != MaxLearningEntries+10 {
		t.Errorf("kept %d of %d, want %d of %d", len(c.Learnings.Entries), c.Learnings.Total, MaxLearningEntries, MaxLearningEntries+10)
	}
	r.Learnings = &Learnings{State: "loaded", Total: 0, Entries: entries[:3]}
	if c, _ = clean(r); c.Learnings.Total != 3 {
		t.Errorf("total = %d, want at least the 3 listed", c.Learnings.Total)
	}
}

func TestANegativeLearningsCountIsRefused(t *testing.T) {
	r := review("acme/api", t0, finding("a.go", "error"))
	r.Learnings = &Learnings{State: "loaded", Applicable: -1}
	if _, err := clean(r); err == nil {
		t.Error("a negative count was accepted")
	}
}

func TestTheSameReviewRetriedWithADifferentOverlayIsOneReview(t *testing.T) {
	a := review("acme/api", t0, finding("a.go", "error"))
	b := a
	a.Learnings, b.Learnings = &Learnings{State: "loaded", Total: 1}, &Learnings{State: "retrieved", Total: 9}
	ca, _ := clean(a)
	cb, _ := clean(b)
	if ca.ID != cb.ID {
		t.Error("ids differ: a retry that held a different overlay was stored as a second review")
	}
}

func overlayStore(t *testing.T) *Store {
	t.Helper()
	s := openStore(t)
	hour := time.Hour
	add := func(repo, commit string, at time.Time, l *Learnings) {
		r := review(repo, at, finding(commit+".go", "nit"))
		r.Commit, r.Learnings = commit, l
		if _, err := s.Add(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	add("acme/api", "old", t0.Add(-5*hour), &Learnings{State: "loaded", Total: 1, Entries: []LearningEntry{{ID: "a", Title: "old entry"}}})
	add("acme/api", "new", t0.Add(-1*hour), &Learnings{State: "loaded", Total: 2, Entries: []LearningEntry{{ID: "a", Title: "a"}, {ID: "b", Title: "b"}}})
	add("acme/api", "later-silent", t0.Add(-30*time.Minute), nil) // a newer review that reported none
	add("acme/web", "w1", t0.Add(-2*hour), &Learnings{State: "no applicable entries", Entries: []LearningEntry{}})
	add("acme/cli", "c1", t0.Add(-3*hour), nil) // never reported an overlay
	return s
}

func TestEachRepoShowsTheOverlayOfItsNewestReviewThatReportedOne(t *testing.T) {
	q := Query{Now: t0, Days: 30}

	rows := viewAt(t, overlayStore(t), q).LearningsByRepo(q)

	if len(rows) != 2 || rows[0].Repo != "acme/api" || rows[1].Repo != "acme/web" {
		t.Fatalf("rows = %+v, want acme/api and acme/web only: a repo that reported nothing is absent", rows)
	}
	if rows[0].Commit != "new" || rows[0].Total != 2 {
		t.Errorf("acme/api shows %q with %d entries, want the newest that reported (new, 2), not an older one and not the newer silent review", rows[0].Commit, rows[0].Total)
	}
}

func TestTheLearningsRouteListsThemForAReadTokenAndNotWithoutOne(t *testing.T) {
	ts, _ := newHub(t)
	for _, repo := range []string{"acme/api", "acme/web"} {
		sub := `{"repo":"` + repo + `","commit":"abc1234","at":"2026-11-01T10:00:00Z","report":` + overlayReport + `}`
		if code, body := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, sub); code != http.StatusCreated && code != http.StatusOK {
			t.Fatalf("post = %d %s", code, body)
		}
	}
	type page struct {
		Items []LearningsRow `json:"items"`
		Total int            `json:"total"`
	}
	get := func(query string) (int, page) {
		code, body := do(t, "GET", ts.URL+"/v1/insights/learnings"+query, readSecret, "")
		var got page
		if code == http.StatusOK && json.Unmarshal([]byte(body), &got) != nil {
			t.Fatalf("learnings = %s", body)
		}
		return code, got
	}

	if code, _ := do(t, "GET", ts.URL+"/v1/insights/learnings", "", ""); code != http.StatusUnauthorized {
		t.Errorf("no token = %d, want 401", code)
	}
	code, all := get("?q=web")
	if code != http.StatusOK || all.Total != 1 || all.Items[0].Repo != "acme/web" || all.Items[0].Total != 2 || !all.Items[0].Listed {
		t.Fatalf("list = %d %+v", code, all)
	}
	// Every repository's entries in one answer would not be bounded, so the list leaves them out.
	if len(all.Items[0].Entries) != 0 {
		t.Errorf("the list carries %d entries, want none", len(all.Items[0].Entries))
	}
	_, one := get("?repo=acme/web")
	if len(one.Items) != 1 || len(one.Items[0].Entries) != 2 {
		t.Errorf("one repository = %+v, want its two entries", one)
	}
}

// A page links the source and shows the approver, so what a poster supplied must not survive as a
// script address, a secret, or a control character.
func TestAnEntrysFieldsAreMadeSafeToShow(t *testing.T) {
	entry := func(url string) LearningEntry {
		return LearningEntry{ID: "a\nb", Title: "t", SourceURL: url, ApprovedBy: "op\u202erator ghp_" + strings.Repeat("a", 36), Paths: []string{"x/\n**"}}
	}
	for url, want := range map[string]string{
		"https://example.test/p/1#c":     "https://example.test/p/1#c",
		"javascript:alert(1)":            "",
		"data:text/html,<script>":        "",
		"/relative/path":                 "",
		"https://user:pw@example.test/x": "",
		"ftp://example.test/x":           "",
		"https://example.test/?token=ghp_" + strings.Repeat("b", 36): "https://example.test/?REDACTED",
	} {
		r := review("acme/api", t0, finding("a.go", "error"))
		r.Learnings = &Learnings{State: "loaded", Entries: []LearningEntry{entry(url)}}
		c, err := clean(r)
		if err != nil {
			t.Fatal(err)
		}
		got := c.Learnings.Entries[0]
		if got.SourceURL != want {
			t.Errorf("source %q kept as %q, want %q", url, got.SourceURL, want)
		}
		if strings.ContainsAny(got.ID+got.ApprovedBy+got.Paths[0], "\n\u202e") || strings.Contains(got.ApprovedBy, "ghp_") {
			t.Errorf("fields kept unsafe text: %+v", got)
		}
	}
}

// A report from a reviewer that predates the list reports counts and no entries, and the list says
// so with Listed, since it leaves the entries out for every repository.
func TestARepoWhoseReportNamedNoListIsNotListedAsEmpty(t *testing.T) {
	s := openStore(t)
	named := review("acme/named", t0.Add(-time.Hour), finding("a.go", "nit"))
	named.Learnings = &Learnings{State: "no applicable entries", Entries: []LearningEntry{}}
	older := review("acme/older", t0.Add(-time.Hour), finding("a.go", "nit"))
	older.Learnings = &Learnings{State: "retrieved", Applicable: 2, Retrieved: 2}
	for _, r := range []Review{named, older} {
		if _, err := s.Add(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	q := Query{Now: t0, Days: 30}

	rows := viewAt(t, s, q).LearningsByRepo(q)

	if len(rows) != 2 || rows[0].Repo != "acme/named" || !rows[0].Listed || rows[1].Repo != "acme/older" || rows[1].Listed {
		t.Errorf("rows = %+v, want the empty overlay listed and the older report not", rows)
	}
}
