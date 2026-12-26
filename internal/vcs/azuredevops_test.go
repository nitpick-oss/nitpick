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

func TestAzureDevOpsRefFromEnvParsesPipelinesVariables(t *testing.T) {
	env := map[string]string{
		"SYSTEM_TEAMPROJECT":                "Platform",
		"BUILD_REPOSITORY_NAME":             "gateway",
		"SYSTEM_PULLREQUEST_PULLREQUESTID":  "31",
		"SYSTEM_PULLREQUEST_SOURCECOMMITID": "feedface",
	}
	ref, ok := AzureDevOpsRefFromEnv(func(k string) string { return env[k] })
	if !ok || ref.Owner != "Platform" || ref.Repo != "gateway" || ref.Number != 31 || ref.Head != "feedface" {
		t.Fatalf("AzureDevOpsRefFromEnv = (%+v, %v)", ref, ok)
	}
	if _, ok := AzureDevOpsRefFromEnv(func(string) string { return "" }); ok {
		t.Fatal("empty env returned ok=true")
	}
}

func TestAzureDevOpsProviderReadsPRDiffFilesAndPublishesThreads(t *testing.T) {
	var (
		mu      sync.Mutex
		threads []map[string]any
		vote    int
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Header.Get("Authorization") != "Bearer ado-token":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case r.Method == http.MethodGet && r.URL.Path == "/Platform/_apis/git/repositories/api/pullrequests/5":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"pullRequestId":         5,
				"title":                 "Validate webhook signature",
				"description":           "Verifies HMAC",
				"status":                "active",
				"sourceRefName":         "refs/heads/feat/hmac",
				"targetRefName":         "refs/heads/main",
				"createdBy":             map[string]string{"uniqueName": "alice@example.com"},
				"lastMergeSourceCommit": map[string]string{"commitId": "deadbeef"},
				"lastMergeTargetCommit": map[string]string{"commitId": "aaaa1111"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/Platform/_apis/git/repositories/api/pullrequests/5/iterations":
			_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]int{{"id": 1}, {"id": 2}}})
		case r.Method == http.MethodGet && r.URL.Path == "/Platform/_apis/git/repositories/api/pullrequests/5/iterations/2/changes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"changeEntries": []map[string]any{
					{"changeType": "edit", "item": map[string]string{"path": "/verify.go"}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/Platform/_apis/git/repositories/api/items":
			file := r.URL.Query().Get("path")
			ver := r.URL.Query().Get("versionDescriptor.version")
			if file == "/missing.go" {
				http.NotFound(w, r)
				return
			}
			if ver == "aaaa1111" {
				_, _ = w.Write([]byte("package verify\nfunc check() bool { return true }\n"))
				return
			}
			_, _ = w.Write([]byte("package verify\nfunc check() bool { return hmacValid() }\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/Platform/_apis/git/repositories/api/pullrequests/5/threads":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			threads = append(threads, body)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]int{"id": len(threads)})
		case r.Method == http.MethodPut && r.URL.Path == "/Platform/_apis/git/repositories/api/pullrequests/5/reviewers/rev-1":
			var body map[string]int
			_ = json.NewDecoder(r.Body).Decode(&body)
			vote = body["vote"]
			_ = json.NewEncoder(w).Encode(map[string]int{"vote": vote})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	ado, err := NewAzureDevOps(AzureDevOpsOptions{
		Token:      "ado-token",
		Bearer:     true,
		BaseURL:    ts.URL,
		Project:    "Platform",
		ReviewerID: "rev-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref := Ref{Owner: "Platform", Repo: "api", Number: 5}

	pr, err := ado.PullRequest(ctx, ref)
	if err != nil || pr.Title != "Validate webhook signature" || pr.BaseRef != "main" {
		t.Fatalf("PullRequest = (%+v, %v)", pr, err)
	}
	base, err := BaseRevision(ctx, ado, ref)
	if err != nil || base != "aaaa1111" {
		t.Fatalf("BaseRevision = (%q, %v)", base, err)
	}
	d, err := ado.Diff(ctx, ref)
	if err != nil || !strings.Contains(string(d), "+func check() bool { return hmacValid() }") {
		t.Fatalf("Diff = (%q, %v)", string(d), err)
	}
	if _, err := ado.FileContent(ctx, ref.At("deadbeef"), "missing.go"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file err = %v, want ErrNotFound", err)
	}

	err = ado.PublishReview(ctx, ref, Review{
		Summary:  "Looks good.",
		Head:     "deadbeef",
		Event:    EventApprove,
		Comments: []Comment{{Path: "verify.go", Line: 2, Side: SideRight, Body: "Use constant-time compare", Fingerprint: "aabbcc", Class: "security"}},
	})
	if err != nil {
		t.Fatalf("PublishReview: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(threads) != 2 || vote != 10 {
		t.Fatalf("threads=%d vote=%d, want 2 and 10", len(threads), vote)
	}
}

func TestAzureDevOpsRejectsStaleApproveAndPropagatesBlobErrors(t *testing.T) {
	voteCalled := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pullrequests/5"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"pullRequestId":         5,
				"lastMergeSourceCommit": map[string]string{"commitId": "newhead999"},
				"lastMergeTargetCommit": map[string]string{"commitId": "base1111"},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/iterations"):
			_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]int{{"id": 1}}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/iterations/1/changes"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"changeEntries": []map[string]any{
					{"changeType": "add", "item": map[string]string{"path": "/dir", "gitObjectType": "tree"}},
					{"changeType": "edit", "item": map[string]string{"path": "/boom.go", "gitObjectType": "blob"}},
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/reviewers/"):
			voteCalled = true
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer ts.Close()

	ado, err := NewAzureDevOps(AzureDevOpsOptions{
		Token:      "ado-token",
		Bearer:     true,
		BaseURL:    ts.URL,
		Project:    "Platform",
		ReviewerID: "rev-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref := Ref{Owner: "Platform", Repo: "api", Number: 5}

	if _, err := ado.Diff(ctx, ref); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Diff err = %v, want ErrForbidden", err)
	}
	err = ado.PublishReview(ctx, ref, Review{
		Head:  "oldhead111",
		Event: EventApprove,
	})
	if !errors.Is(err, ErrHeadMoved) {
		t.Fatalf("PublishReview err = %v, want ErrHeadMoved", err)
	}
	if voteCalled {
		t.Fatal("reviewer vote endpoint was called despite head movement")
	}
}
