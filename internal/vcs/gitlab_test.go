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

func TestGitLabRefFromEnvParsesNestedGroupAndMRVariables(t *testing.T) {
	env := map[string]string{
		"CI_PROJECT_PATH":                "acme/platform/payments",
		"CI_MERGE_REQUEST_IID":           "42",
		"CI_MERGE_REQUEST_DIFF_BASE_SHA": "base123",
		"CI_COMMIT_SHA":                  "head456",
	}
	ref, ok := GitLabRefFromEnv(func(k string) string { return env[k] })
	if !ok {
		t.Fatal("GitLabRefFromEnv returned false")
	}
	if ref.Owner != "acme/platform" || ref.Repo != "payments" || ref.Number != 42 || ref.Base != "base123" || ref.Head != "head456" {
		t.Fatalf("ref = %+v", ref)
	}
	if _, ok := GitLabRefFromEnv(func(string) string { return "" }); ok {
		t.Fatal("empty env should return false")
	}
}

func TestGitLabProviderReadsMRDiffFilesPublishesStickyAndPriorReview(t *testing.T) {
	var (
		mu              sync.Mutex
		postedDiscs     []map[string]any
		postedNotes     []string
		updatedNoteID   string
		approved        bool
		existingNoteRaw string
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Header.Get("PRIVATE-TOKEN") != "glpat-secret":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"username": "nitpick-bot"})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid":               17,
				"title":             "Fix auth check",
				"description":       "Tightens token check",
				"state":             "opened",
				"draft":             false,
				"source_branch":     "fix/auth",
				"target_branch":     "main",
				"source_project_id": 99,
				"target_project_id": 10,
				"web_url":           "https://gitlab.example.com/acme/api/-/merge_requests/17",
				"author":            map[string]string{"username": "alice"},
				"diff_refs": map[string]string{
					"base_sha":  "aaaa1111",
					"start_sha": "bbbb1111",
					"head_sha":  "deadbeef",
				},
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/diffs":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"old_path": "auth.go", "new_path": "auth.go", "diff": "@@ -1,2 +1,2 @@\n-old()\n+new()\n"},
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/repository/files/auth.go/raw":
			_, _ = w.Write([]byte("package auth\nfunc new() {}\n"))
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/repository/files/sub%2Fnested.go/raw":
			_, _ = w.Write([]byte("package sub\n"))
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/repository/files/missing.go/raw":
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/repository/tree":
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"name": "auth.go", "type": "blob"},
				{"name": "sub", "type": "tree"},
			})
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/discussions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			postedDiscs = append(postedDiscs, body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "d1"})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/notes":
			if existingNoteRaw != "" {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": 501, "body": existingNoteRaw, "author": map[string]string{"username": "nitpick-bot"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/notes":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			postedNotes = append(postedNotes, body["body"])
			existingNoteRaw = body["body"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]int{"id": 501})
		case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/notes/501":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			updatedNoteID = "501"
			existingNoteRaw = body["body"]
			_ = json.NewEncoder(w).Encode(map[string]int{"id": 501})
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/approve":
			approved = true
			_ = json.NewEncoder(w).Encode(map[string]bool{"approved": true})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/discussions":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id": "disc-1",
					"notes": []map[string]any{
						{
							"id":       101,
							"body":     "Summary\n<!-- open-nitpick head:deadbeef -->\n<!-- open-nitpick complete:deadbeef -->\n<!-- open-nitpick round -->\n<!-- open-nitpick spend:0.125000 -->\n" + DefaultBotMarker,
							"resolved": false,
							"author":   map[string]string{"username": "nitpick-bot"},
						},
					},
				},
				{
					"id": "disc-2",
					"notes": []map[string]any{
						{
							"id":       202,
							"body":     "Finding\n<!-- open-nitpick fp:abcdef12 class:security -->\n<!-- open-nitpick sev:error -->\n" + DefaultBotMarker,
							"resolved": false,
							"author":   map[string]string{"username": "nitpick-bot"},
							"position": map[string]any{"new_path": "auth.go", "new_line": 2},
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/repository/merge_base":
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "aaaa1111"})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/repository/compare":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"diffs": []map[string]string{{"old_path": "auth.go", "new_path": "auth.go"}},
			})
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/discussions/disc-2/notes":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]int{"id": 999})
		case r.Method == http.MethodPut && r.URL.EscapedPath() == "/api/v4/projects/acme%2Fapi/merge_requests/17/discussions/disc-2":
			_ = json.NewEncoder(w).Encode(map[string]bool{"resolved": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	gl, err := NewGitLab(GitLabOptions{Token: "glpat-secret", BaseURL: ts.URL + "/api/v4"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref := Ref{Owner: "acme", Repo: "api", Number: 17}

	pr, err := gl.PullRequest(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Title != "Fix auth check" || pr.BaseSHA != "aaaa1111" || pr.HeadSHA != "deadbeef" {
		t.Fatalf("pr = %+v", pr)
	}
	if pr.HeadRepo == pr.BaseRepo {
		t.Fatalf("fork MR was not detected: base=%q head=%q", pr.BaseRepo, pr.HeadRepo)
	}

	base, err := BaseRevision(ctx, gl, ref)
	if err != nil || base != "aaaa1111" {
		t.Fatalf("BaseRevision = (%q, %v)", base, err)
	}

	rawDiff, err := gl.Diff(ctx, ref)
	if err != nil || !strings.Contains(string(rawDiff), "diff --git a/auth.go b/auth.go") {
		t.Fatalf("Diff = (%q, %v)", string(rawDiff), err)
	}

	fc, err := gl.FileContent(ctx, ref.At("deadbeef"), "auth.go")
	if err != nil || !strings.Contains(string(fc), "package auth") {
		t.Fatalf("FileContent = (%q, %v)", string(fc), err)
	}
	nested, err := gl.FileContent(ctx, ref.At("deadbeef"), "sub/nested.go")
	if err != nil || string(nested) != "package sub\n" {
		t.Fatalf("nested FileContent = (%q, %v)", string(nested), err)
	}
	if _, err := gl.FileContent(ctx, ref.At("deadbeef"), "missing.go"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file err = %v, want ErrNotFound", err)
	}

	entries, err := gl.ListDir(ctx, ref.At("deadbeef"), "")
	if err != nil || len(entries) != 2 || entries[1] != "sub/" {
		t.Fatalf("ListDir = (%v, %v)", entries, err)
	}

	rev := Review{
		Summary: "Looks mostly good.",
		Head:    "deadbeef",
		Round:   true,
		Spend:   0.125,
		Sticky:  true,
		Event:   EventApprove,
		Comments: []Comment{
			{Path: "auth.go", Line: 2, Side: SideRight, Body: "Check error", Fingerprint: "abcdef12", Class: "security", Severity: "error"},
		},
	}
	if err := gl.PublishReview(ctx, ref, rev); err != nil {
		t.Fatalf("PublishReview 1: %v", err)
	}
	// Second sticky publish updates existing note 501 in place.
	if err := gl.PublishReview(ctx, ref, Review{Summary: "Updated summary", Head: "deadbeef", Sticky: true}); err != nil {
		t.Fatalf("PublishReview 2: %v", err)
	}

	mu.Lock()
	if len(postedDiscs) != 1 || len(postedNotes) != 1 || updatedNoteID != "501" || !approved {
		mu.Unlock()
		t.Fatalf("publish state: discs=%d notes=%d updated=%q approved=%v", len(postedDiscs), len(postedNotes), updatedNoteID, approved)
	}
	mu.Unlock()

	prior, err := gl.PriorReview(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if prior.Head != "deadbeef" || prior.Rounds != 1 || prior.Spend < 0.12 || len(prior.Comments) != 1 || prior.Comments[0].Fingerprint != "abcdef12" {
		t.Fatalf("PriorReview = %+v", prior)
	}

	changed, ok, err := gl.ChangedSince(ctx, ref.At("deadbeef"), "aaaa1111")
	if err != nil || !ok || len(changed) != 1 || changed[0] != "auth.go" {
		t.Fatalf("ChangedSince = (%v, %v, %v)", changed, ok, err)
	}

	resolved, err := gl.ResolveThreads(ctx, ref, []int64{202}, "Resolved.")
	if err != nil || len(resolved) != 1 || resolved[0] != 202 {
		t.Fatalf("ResolveThreads = (%v, %v)", resolved, err)
	}
}

func TestGitLabGuardsHeadMovedActorErrorOrderingAndDivergence(t *testing.T) {
	userStatus := http.StatusForbidden
	mergeBaseID := "other0000"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/user":
			if userStatus != http.StatusOK {
				http.Error(w, "forbidden", userStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"username": "nitpick-bot"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.EscapedPath(), "/merge_requests/17"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"iid":       17,
				"diff_refs": map[string]string{"head_sha": "beef9999"},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.EscapedPath(), "/merge_requests/17/discussions"):
			// Return newer note first and older note second to verify highest-ID ordering.
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id": "d-new",
					"notes": []map[string]any{{
						"id":     500,
						"body":   "<!-- open-nitpick head:beef9999 -->\n<!-- open-nitpick complete:beef9999 -->\n" + DefaultBotMarker,
						"author": map[string]string{"username": "nitpick-bot"},
					}},
				},
				{
					"id": "d-old",
					"notes": []map[string]any{{
						"id":     100,
						"body":   "<!-- open-nitpick head:cafe1111 -->\n<!-- open-nitpick complete:cafe1111 -->\n" + DefaultBotMarker,
						"author": map[string]string{"username": "nitpick-bot"},
					}},
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.EscapedPath(), "/repository/merge_base"):
			_ = json.NewEncoder(w).Encode(map[string]string{"id": mergeBaseID})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	gl, err := NewGitLab(GitLabOptions{Token: "glpat-secret", BaseURL: ts.URL + "/api/v4"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref := Ref{Owner: "acme", Repo: "api", Number: 17}

	if err := gl.PublishReview(ctx, ref, Review{Head: "cafe1111", Event: EventApprove}); !errors.Is(err, ErrHeadMoved) {
		t.Fatalf("PublishReview stale head err = %v, want ErrHeadMoved", err)
	}
	if _, err := gl.PriorReview(ctx, ref); !errors.Is(err, ErrForbidden) {
		t.Fatalf("PriorReview /user 403 err = %v, want ErrForbidden", err)
	}

	userStatus = http.StatusOK
	prior, err := gl.PriorReview(ctx, ref)
	if err != nil {
		t.Fatalf("PriorReview: %v", err)
	}
	if prior.Head != "beef9999" {
		t.Fatalf("PriorReview.Head = %q, want beef9999 (highest note ID)", prior.Head)
	}

	_, ok, err := gl.ChangedSince(ctx, ref.At("beef9999"), "aaaa1111")
	if err != nil || ok {
		t.Fatalf("ChangedSince diverged = (ok=%v, err=%v), want ok=false nil", ok, err)
	}
}

func TestGitLabRefusesCrossOriginTokenRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("GitLab followed a cross-origin redirect")
		if r.Header.Get("PRIVATE-TOKEN") != "" {
			t.Error("off-origin GitLab request carried PRIVATE-TOKEN")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "fixture" {
			t.Error("GitLab API did not receive its credential")
		}
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(api.Close)
	for _, client := range []*http.Client{nil, api.Client()} {
		g, err := NewGitLab(GitLabOptions{BaseURL: api.URL, Token: "fixture", HTTPClient: client})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := g.do(t.Context(), http.MethodGet, "/user", nil); err == nil || !strings.Contains(err.Error(), "cross-origin redirect refused") {
			t.Fatalf("expected cross-origin redirect refusal, got %v", err)
		}
	}
}
