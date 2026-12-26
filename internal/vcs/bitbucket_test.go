package vcs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestBitbucketRefFromEnvParsesPipelinesVariables(t *testing.T) {
	env := map[string]string{
		"BITBUCKET_WORKSPACE": "acme",
		"BITBUCKET_REPO_SLUG": "billing",
		"BITBUCKET_PR_ID":     "19",
		"BITBUCKET_COMMIT":    "cafe1234",
	}
	ref, ok := BitbucketRefFromEnv(func(k string) string { return env[k] })
	if !ok || ref.Owner != "acme" || ref.Repo != "billing" || ref.Number != 19 || ref.Head != "cafe1234" {
		t.Fatalf("BitbucketRefFromEnv = (%+v, %v)", ref, ok)
	}
	if _, ok := BitbucketRefFromEnv(func(string) string { return "" }); ok {
		t.Fatal("empty env returned ok=true")
	}
}

func TestBitbucketProviderReadsPRDiffFilesAndPublishesReview(t *testing.T) {
	var (
		mu       sync.Mutex
		comments []map[string]any
		approved bool
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Header.Get("Authorization") != "Bearer bb-tok":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case r.Method == http.MethodGet && r.URL.Path == "/2.0/repositories/acme/api/pullrequests/9":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          9,
				"title":       "Add retry backoff",
				"description": "Adds jitter",
				"state":       "OPEN",
				"author":      map[string]string{"nickname": "alice"},
				"source": map[string]any{
					"branch":     map[string]string{"name": "feat/backoff"},
					"commit":     map[string]string{"hash": "deadbeef"},
					"repository": map[string]string{"full_name": "contrib/api"},
				},
				"destination": map[string]any{
					"branch":     map[string]string{"name": "main"},
					"commit":     map[string]string{"hash": "aaaa1111"},
					"repository": map[string]string{"full_name": "acme/api"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/2.0/repositories/acme/api/pullrequests/9/diff":
			_, _ = w.Write([]byte("diff --git a/retry.go b/retry.go\n--- a/retry.go\n+++ b/retry.go\n@@ -1 +1 @@\n-old\n+new\n"))
		case r.Method == http.MethodGet && r.URL.Path == "/2.0/repositories/acme/api/src/deadbeef/retry.go":
			_, _ = w.Write([]byte("package retry\n"))
		case r.Method == http.MethodGet && r.URL.Path == "/2.0/repositories/acme/api/src/deadbeef/missing.go":
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/2.0/repositories/acme/api/pullrequests/9/comments":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			comments = append(comments, body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]int{"id": len(comments)})
		case r.Method == http.MethodPost && r.URL.Path == "/2.0/repositories/acme/api/pullrequests/9/approve":
			approved = true
			_ = json.NewEncoder(w).Encode(map[string]bool{"approved": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	bb, err := NewBitbucket(BitbucketOptions{Token: "bb-tok", BaseURL: ts.URL + "/2.0"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref := Ref{Owner: "acme", Repo: "api", Number: 9}

	pr, err := bb.PullRequest(ctx, ref)
	if err != nil || pr.Title != "Add retry backoff" || pr.HeadRepo == pr.BaseRepo {
		t.Fatalf("PullRequest = (%+v, %v)", pr, err)
	}
	base, err := BaseRevision(ctx, bb, ref)
	if err != nil || base != "aaaa1111" {
		t.Fatalf("BaseRevision = (%q, %v)", base, err)
	}
	d, err := bb.Diff(ctx, ref)
	if err != nil || !strings.Contains(string(d), "diff --git a/retry.go b/retry.go") {
		t.Fatalf("Diff = (%q, %v)", string(d), err)
	}
	fc, err := bb.FileContent(ctx, ref.At("deadbeef"), "retry.go")
	if err != nil || string(fc) != "package retry\n" {
		t.Fatalf("FileContent = (%q, %v)", string(fc), err)
	}
	if _, err := bb.FileContent(ctx, ref.At("deadbeef"), "missing.go"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file err = %v, want ErrNotFound", err)
	}

	err = bb.PublishReview(ctx, ref, Review{
		Summary:  "Clean change.",
		Head:     "deadbeef",
		Event:    EventApprove,
		Comments: []Comment{{Path: "retry.go", Line: 1, Side: SideRight, Body: "Check jitter", Fingerprint: "112233", Class: "correctness"}},
	})
	if err != nil {
		t.Fatalf("PublishReview: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(comments) != 2 || !approved {
		t.Fatalf("comments=%d approved=%v, want 2 and true", len(comments), approved)
	}
}

func TestBitbucketPublishReviewRejectsApproveWhenHeadMoved(t *testing.T) {
	approveCalled := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/2.0/repositories/acme/api/pullrequests/9":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 9,
				"source": map[string]any{
					"commit": map[string]string{"hash": "newhead999"},
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/approve"):
			approveCalled = true
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer ts.Close()

	bb, err := NewBitbucket(BitbucketOptions{Token: "bb-tok", BaseURL: ts.URL + "/2.0"})
	if err != nil {
		t.Fatal(err)
	}
	err = bb.PublishReview(context.Background(), Ref{Owner: "acme", Repo: "api", Number: 9}, Review{
		Head:  "oldhead111",
		Event: EventApprove,
	})
	if !errors.Is(err, ErrHeadMoved) {
		t.Fatalf("PublishReview err = %v, want ErrHeadMoved", err)
	}
	if approveCalled {
		t.Fatal("approve endpoint was called despite head movement")
	}
}
