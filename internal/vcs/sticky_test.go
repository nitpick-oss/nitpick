package vcs

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// stickyAPI is a fake pull request with one issue-comment store and one review
// endpoint, enough to see where a summary went.
type stickyAPI struct {
	mu       sync.Mutex
	comments []map[string]any // issue comments, in order
	nextID   int
	review   capturedReview
	reviews  int
	failEdit bool
	failList bool
}

func (a *stickyAPI) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		const issues = "/api/v3/repos/o/r/issues/"
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, issues+"7/comments"):
			if a.failList {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(a.comments)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, issues+"7/comments"):
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			a.nextID++
			c := map[string]any{"id": a.nextID, "body": in["body"], "user": map[string]any{"id": 42},
				"html_url": "https://example.test/o/r/pull/7#issuecomment-" + string(rune('0'+a.nextID))}
			a.comments = append(a.comments, c)
			_ = json.NewEncoder(w).Encode(c)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, issues+"comments/"):
			if a.failEdit {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			for _, c := range a.comments {
				if strings.HasSuffix(r.URL.Path, "/"+string(rune('0'+c["id"].(int)))) {
					c["body"] = in["body"]
					_ = json.NewEncoder(w).Encode(c)
					return
				}
			}
			http.NotFound(w, r)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls/7/reviews"):
			a.reviews++
			_ = json.NewDecoder(r.Body).Decode(&a.review)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}
}

func stickyReview() Review {
	return Review{
		Summary:  "Read 3 changed files. 1 finding.",
		Head:     "abc123",
		Sticky:   true,
		Comments: []Comment{{Path: "a.go", Line: 1, Title: "T", Body: "b"}},
	}
}

// The summary goes to the sticky comment, and the review keeps a pointer and
// the markers PriorReview reads back.
func TestAStickyReviewPutsTheSummaryInTheCommentAndMarkersInTheReview(t *testing.T) {
	api := &stickyAPI{}
	gh := newFakeGitHub(t, api.handler(t))

	if err := gh.PublishReview(context.Background(), testRef(), stickyReview()); err != nil {
		t.Fatalf("PublishReview: %v", err)
	}

	if len(api.comments) != 1 {
		t.Fatalf("sticky comments = %d, want 1", len(api.comments))
	}
	sticky := api.comments[0]["body"].(string)
	for _, want := range []string{"Read 3 changed files", "inline finding(s)", stickyMarker, DefaultBotMarker} {
		if !strings.Contains(sticky, want) {
			t.Errorf("sticky comment lacks %q:\n%s", want, sticky)
		}
	}
	if strings.Contains(api.review.Body, "Read 3 changed files") {
		t.Errorf("the summary is in both places:\n%s", api.review.Body)
	}
	for _, want := range []string{"Summary: https://example.test/", DefaultBotMarker, headMarker("abc123")} {
		if !strings.Contains(api.review.Body, want) {
			t.Errorf("review body lacks %q:\n%s", want, api.review.Body)
		}
	}
}

// The next round edits the same comment. A second comment per round is the
// pile-up this setting exists to avoid.
func TestASecondStickyRoundEditsTheCommentInsteadOfAddingOne(t *testing.T) {
	api := &stickyAPI{}
	gh := newFakeGitHub(t, api.handler(t))

	first, second := stickyReview(), stickyReview()
	second.Summary = "Round two summary."
	for _, r := range []Review{first, second} {
		if err := gh.PublishReview(context.Background(), testRef(), r); err != nil {
			t.Fatalf("PublishReview: %v", err)
		}
	}

	if len(api.comments) != 1 {
		t.Fatalf("comments = %d after two rounds, want 1", len(api.comments))
	}
	if body := api.comments[0]["body"].(string); !strings.Contains(body, "Round two summary.") || strings.Contains(body, "Read 3 changed files") {
		t.Errorf("the comment was not replaced:\n%s", body)
	}
}

// A marker pasted by someone else is not ours to edit. Matching on the marker
// alone would try to rewrite their comment every round.
func TestAStrangersCommentWithOurMarkerIsLeftAlone(t *testing.T) {
	api := &stickyAPI{nextID: 5, comments: []map[string]any{
		{"id": 5, "body": "look: " + stickyMarker, "user": map[string]any{"id": 999}, "html_url": "x"},
	}}
	gh := newFakeGitHub(t, api.handler(t))

	if err := gh.PublishReview(context.Background(), testRef(), stickyReview()); err != nil {
		t.Fatalf("PublishReview: %v", err)
	}

	if got := api.comments[0]["body"].(string); got != "look: "+stickyMarker {
		t.Errorf("someone else's comment was edited: %q", got)
	}
	if len(api.comments) != 2 {
		t.Errorf("comments = %d, want the stranger's plus our own", len(api.comments))
	}
}

// A sticky comment that cannot be written costs the convenience and nothing
// else: the summary still reaches the reader, in the review.
func TestAStickyWriteThatFailsFallsBackToTheSummaryInTheReview(t *testing.T) {
	for name, set := range map[string]func(*stickyAPI){
		"list fails": func(a *stickyAPI) { a.failList = true },
		"edit fails": func(a *stickyAPI) {
			a.failEdit = true
			a.nextID = 1
			a.comments = []map[string]any{{"id": 1, "body": stickyMarker, "user": map[string]any{"id": 42}, "html_url": "x"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := &stickyAPI{}
			set(api)
			gh := newFakeGitHub(t, api.handler(t))

			if err := gh.PublishReview(context.Background(), testRef(), stickyReview()); err != nil {
				t.Fatalf("PublishReview: %v", err)
			}
			if api.reviews != 1 {
				t.Fatalf("reviews = %d, want 1", api.reviews)
			}
			if !strings.Contains(api.review.Body, "Read 3 changed files") {
				t.Errorf("the summary was lost with the sticky comment:\n%s", api.review.Body)
			}
		})
	}
}

// Not sticky means no extra comment at all.
func TestAReviewThatIsNotStickyWritesNoIssueComment(t *testing.T) {
	api := &stickyAPI{}
	gh := newFakeGitHub(t, api.handler(t))

	r := stickyReview()
	r.Sticky = false
	if err := gh.PublishReview(context.Background(), testRef(), r); err != nil {
		t.Fatalf("PublishReview: %v", err)
	}
	if len(api.comments) != 0 {
		t.Errorf("a non-sticky review wrote %d issue comment(s)", len(api.comments))
	}
	if !strings.Contains(api.review.Body, "Read 3 changed files") {
		t.Errorf("the summary is missing from the review:\n%s", api.review.Body)
	}
}

// A bot comment that merely quotes the marker, as a reply quoting the summary
// would, is not the sticky comment. Only a body that ends with it is.
func TestABotCommentThatQuotesTheMarkerIsNotTheStickyComment(t *testing.T) {
	quoting := "> " + stickyMarker + "\n\nreplying to that\n" + DefaultBotMarker
	api := &stickyAPI{nextID: 1, comments: []map[string]any{
		{"id": 1, "body": quoting, "user": map[string]any{"id": 42}, "html_url": "x"},
	}}
	gh := newFakeGitHub(t, api.handler(t))

	if err := gh.PublishReview(context.Background(), testRef(), stickyReview()); err != nil {
		t.Fatalf("PublishReview: %v", err)
	}
	if got := api.comments[0]["body"].(string); got != quoting {
		t.Errorf("a comment that only quotes the marker was edited: %q", got)
	}
	if len(api.comments) != 2 {
		t.Errorf("comments = %d, want the quoting reply plus a new sticky comment", len(api.comments))
	}
}

// Model prose cannot supply the marker: stripMarkers removes it, so a summary
// that quotes it does not end up looking like the comment to edit.
func TestStripMarkersRemovesTheStickyMarker(t *testing.T) {
	if got := stripMarkers("before " + stickyMarker + " after"); strings.Contains(got, "nitpick-sticky") {
		t.Errorf("the sticky marker survived: %q", got)
	}
}
