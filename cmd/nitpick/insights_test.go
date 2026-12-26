package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestInsightsPostSendsTheReportAndWhereItRan(t *testing.T) {
	var got struct {
		Repo, Ref, Commit string
		Report            struct {
			Result   string
			Complete bool
			Findings []struct{ Path, Severity string }
		}
	}
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil || r.URL.Path != "/v1/reviews" {
			t.Errorf("bad request %s %q: %v", r.URL.Path, b, err)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	var report bytes.Buffer
	rep := &review.Report{Findings: []review.Finding{{Path: "a.go", Line: 3, Severity: "error", Title: "t"}}}
	if err := writeJSONReport(&report, resultFindings, rep); err != nil {
		t.Fatal(err)
	}
	f := insightsFlags{url: srv.URL, repo: "acme/api", token: "tok"}
	err := f.post(context.Background(), report.Bytes(), vcs.Ref{Owner: "acme", Repo: "api", Number: 7, Head: "abc1234"}, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer tok" || got.Repo != "acme/api" || got.Commit != "abc1234" || got.Ref != "pull/7" {
		t.Fatalf("auth %q, sent %+v", auth, got)
	}
	if got.Report.Result != "findings" || len(got.Report.Findings) != 1 || got.Report.Findings[0].Path != "a.go" {
		t.Fatalf("the report was not carried: %+v", got.Report)
	}
}

func TestInsightsClientNeverFollowsARedirect(t *testing.T) {
	var initial, redirected atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			redirected.Add(1)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		initial.Add(1)
		http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	f := insightsFlags{url: srv.URL, repo: "a/b", token: "fixture"}
	if err := f.post(t.Context(), []byte(`{}`), vcs.Ref{}, time.Now()); err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("post error = %v, want the original 307", err)
	}
	if entries, err := f.fetchAutoLearnings(t.Context(), "a/b"); entries != nil || err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("fetchAutoLearnings returned (%v, %v), want no entries and the original 307", entries, err)
	}
	if got := initial.Load(); got != 2 {
		t.Errorf("initial requests = %d, want 2", got)
	}
	if got := redirected.Load(); got != 0 {
		t.Errorf("redirected requests = %d, want 0", got)
	}
}

func TestInsightsRepoDefaultsToTheForgeRefThenTheEnvironment(t *testing.T) {
	f := insightsFlags{}
	if got := f.repoName(vcs.Ref{Owner: "o", Repo: "r"}); got != "o/r" {
		t.Fatalf("from the ref: %q", got)
	}
	t.Setenv("GITHUB_REPOSITORY", "env/repo")
	if got := f.repoName(vcs.Ref{}); got != "env/repo" {
		t.Fatalf("from the environment: %q", got)
	}
	f.repo = "flag/wins"
	if got := f.repoName(vcs.Ref{Owner: "o", Repo: "r"}); got != "flag/wins" {
		t.Fatalf("the flag must win: %q", got)
	}
}

func TestInsightsFlagsAreRefusedWhenTheyCouldDoNothing(t *testing.T) {
	t.Setenv(EnvInsightsToken, "")
	for name, f := range map[string]insightsFlags{
		"repo without url":  {repo: "a/b"},
		"url without token": {url: "https://x"},
	} {
		if err := f.check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	t.Setenv(EnvInsightsToken, "tok")
	f := insightsFlags{url: "https://x"}
	if err := f.check(); err != nil || f.token != "tok" {
		t.Fatalf("a token from the environment must be taken: %v %q", err, f.token)
	}
	if err := (&insightsFlags{}).check(); err != nil {
		t.Fatalf("no flags is no insights: %v", err)
	}
}

func TestInsightsPostSaysWhyItFailedAndNeverEchoesTheToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "this token may read but not post reviews", http.StatusForbidden)
	}))
	defer srv.Close()
	f := insightsFlags{url: srv.URL, repo: "a/b", token: "super-secret-token"}
	err := f.post(context.Background(), []byte(`{"result":"clean","complete":true}`), vcs.Ref{}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "may read but not post") {
		t.Fatalf("the refusal must say what the server said: %v", err)
	}
	if strings.Contains(err.Error(), "super-secret-token") {
		t.Fatalf("the token leaked into an error: %v", err)
	}
}

func TestInsightsPostGivesUpOnASlowServerInsteadOfHoldingTheReview(t *testing.T) {
	// The handler waits on a channel the test releases, not on the request's
	// context: a handler that has not read the body is never told the client left.
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	f := insightsFlags{url: srv.URL, repo: "a/b", token: "t", timeout: 100 * time.Millisecond}
	start := time.Now()
	if err := f.post(context.Background(), []byte(`{}`), vcs.Ref{}, time.Now()); err == nil {
		t.Fatal("a server that never answers was reported as success")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("waited %v", time.Since(start))
	}
}

func runGitForInsightsTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestParseGitRemoteRepoHandlesSSHHTTPSAndRejectsLocalPaths(t *testing.T) {
	for raw, want := range map[string]string{
		"git@github.com:nocturnium/salamander.git":                   "nocturnium/salamander",
		"git@github.com:nocturnium/salamander":                       "nocturnium/salamander",
		"ssh://git@github.com/nocturnium/salamander.git":             "nocturnium/salamander",
		"ssh://git@gitlab.example.com:2222/team/sub/salamander.git":  "team/sub/salamander",
		"https://github.com/nocturnium/salamander.git":               "nocturnium/salamander",
		"https://user:secret-token@github.com/nocturnium/salamander": "nocturnium/salamander",
		"git://github.com/nocturnium/salamander.git/":                "nocturnium/salamander",
		"file:///srv/git/salamander.git":                             "",
		"/srv/git/salamander.git":                                    "",
		"../salamander.git":                                          "",
		"C:\\repos\\salamander":                                      "",
		"https://github.com/nocturnium/../escape.git":                "",
	} {
		if got := parseGitRemoteRepo(raw); got != want {
			t.Errorf("parseGitRemoteRepo(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestInsightsRepoResolvesFromGitOriginUpstreamAndDirectoryName(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")

	originDir := filepath.Join(t.TempDir(), "salamander")
	if err := os.MkdirAll(originDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitForInsightsTest(t, originDir, "init")
	runGitForInsightsTest(t, originDir, "remote", "add", "origin", "git@github.com:nocturnium/salamander.git")

	f := insightsFlags{repoDir: originDir}
	if got := f.repoName(vcs.Ref{}); got != "nocturnium/salamander" {
		t.Fatalf("from git origin = %q, want nocturnium/salamander", got)
	}
	f.repo = "override/repo"
	if got := f.repoName(vcs.Ref{}); got != "override/repo" {
		t.Fatalf("explicit flag = %q, want override/repo", got)
	}

	upstreamDir := filepath.Join(t.TempDir(), "fork")
	if err := os.MkdirAll(upstreamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitForInsightsTest(t, upstreamDir, "init")
	runGitForInsightsTest(t, upstreamDir, "remote", "add", "upstream", "https://github.com/acme/widget.git")
	if got := (&insightsFlags{repoDir: upstreamDir}).repoName(vcs.Ref{}); got != "acme/widget" {
		t.Fatalf("from git upstream = %q, want acme/widget", got)
	}

	localOnlyDir := filepath.Join(t.TempDir(), "brand-new-repo")
	if err := os.MkdirAll(localOnlyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitForInsightsTest(t, localOnlyDir, "init")
	if got := (&insightsFlags{repoDir: localOnlyDir}).repoName(vcs.Ref{}); got != "brand-new-repo" {
		t.Fatalf("from local-only directory = %q, want brand-new-repo", got)
	}
}

func TestInsightsPostFillsLocalBranchAndCommitWhenRefHasNone(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")
	dir := filepath.Join(t.TempDir(), "salamander")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitForInsightsTest(t, dir, "init", "-b", "feat/local-review")
	runGitForInsightsTest(t, dir, "remote", "add", "origin", "git@github.com:nocturnium/salamander.git")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitForInsightsTest(t, dir, "add", "main.go")
	runGitForInsightsTest(t, dir, "commit", "-m", "initial")

	var got struct {
		Repo, Ref, Commit string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	f := insightsFlags{url: srv.URL, repoDir: dir, token: "tok"}
	if err := f.post(context.Background(), []byte(`{"result":"clean","complete":true}`), vcs.Ref{}, time.Now()); err != nil {
		t.Fatalf("post: %v", err)
	}
	if got.Repo != "nocturnium/salamander" || got.Ref != "feat/local-review" || len(got.Commit) != 40 {
		t.Fatalf("sent %+v, want repo=nocturnium/salamander ref=feat/local-review and 40-char commit", got)
	}

	got = struct{ Repo, Ref, Commit string }{}
	if err := f.post(context.Background(), []byte(`{"result":"clean","complete":true}`), vcs.Ref{Head: vcs.Worktree}, time.Now()); err != nil {
		t.Fatalf("post worktree ref: %v", err)
	}
	if got.Repo != "nocturnium/salamander" || got.Ref != "feat/local-review" || len(got.Commit) != 40 || got.Commit == vcs.Worktree {
		t.Fatalf("worktree sent %+v, want 40-char HEAD commit instead of WORKTREE", got)
	}
}

func TestReviewCommandPostsLocalRepoFromGitOriginWithoutInsightsRepoFlag(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "")
	model := newFakeModel(t)
	repo := gitRepo(t, model)
	runGitForInsightsTest(t, repo, "remote", "add", "origin", "git@github.com:nocturnium/salamander.git")

	var got struct {
		Repo, Ref, Commit string
		Report            struct {
			Result   string
			Complete bool
			Findings []struct{ Path string }
		}
	}
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/reviews" {
			http.NotFound(w, r)
			return
		}
		hits++
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	t.Setenv(EnvInsightsToken, "ci-secret")
	if _, err := reviewJSON(t, repo, "-insights", srv.URL); err != nil {
		t.Fatalf("review: %v", err)
	}
	if hits != 1 || got.Repo != "nocturnium/salamander" || len(got.Commit) != 40 || len(got.Report.Findings) == 0 {
		t.Fatalf("hits=%d sent=%+v, want 1 post for nocturnium/salamander with commit and findings", hits, got)
	}
}

func TestInsightsFetchAutoLearningsReadsActiveEntriesOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/insights/auto-learnings" || r.URL.Query().Get("repo") != "acme/api" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer read-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"al-1","repo":"acme/api","kind":"best_practice","title":"Use context first","guidance":"Put ctx first.","status":"active","class":"correctness"},{"id":"al-2","repo":"acme/api","kind":"exception","title":"Revoked entry","guidance":"Old","status":"revoked"}]}`))
	}))
	defer srv.Close()

	f := insightsFlags{url: srv.URL, token: "read-tok"}
	entries, err := f.fetchAutoLearnings(context.Background(), "acme/api")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].ID != "auto:al-1" || entries[0].Title != "Use context first" {
		t.Fatalf("entries = %+v, want 1 active entry", entries)
	}
}
