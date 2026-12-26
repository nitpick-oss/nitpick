package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nitpick-oss/nitpick/internal/skillsmcp"
)

// mcpSession connects a client to the server over in-memory transports.
func mcpSession(t *testing.T, root string) *mcp.ClientSession {
	t.Helper()
	server, skills := newMCPServer(root, slog.New(slog.NewTextHandler(io.Discard, nil)))
	st, ct := mcp.NewInMemoryTransports()
	var serverTransport mcp.Transport = st
	if skills != nil {
		serverTransport = skills.Wrap(st)
	}
	ctx := context.Background()
	if _, err := server.Connect(ctx, serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestMCPServerListsItsTools(t *testing.T) {
	session := mcpSession(t, t.TempDir())
	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		if tool.Description == "" || tool.InputSchema == nil {
			t.Errorf("tool %s has no description or schema", tool.Name)
		}
	}
	want := "ai_slop,code_smell,explain_config,full_review,repo_score,review,security_scan"
	got := strings.Join(sortedStrings(names), ",")
	if got != want {
		t.Errorf("tools = %s, want %s", got, want)
	}
	// Every tree tool and the review carry a structured output schema, so a
	// client can rely on the finding fields.
	for _, tool := range res.Tools {
		if tool.Name == "explain_config" {
			continue
		}
		schema, _ := json.Marshal(tool.OutputSchema)
		if !strings.Contains(string(schema), `"findings"`) {
			t.Errorf("tool %s output schema lacks findings: %s", tool.Name, schema)
		}
	}
}

func TestMCPExplainConfigReadsTheRepository(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".nitpick.yaml"), []byte("models:\n  default:\n    provider: openrouter\n    model: test/model\nreview:\n  fail_on: error\n  ignore: [\"vendor/**\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := mcpSession(t, root)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "explain_config", Arguments: map[string]any{"path": "vendor/x.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("explain_config errored: %s", textOf(res))
	}
	text := textOf(res)
	for _, want := range []string{"Config source:", "fail_on      error", "ignored by review.ignore"} {
		if !strings.Contains(text, want) {
			t.Errorf("explain_config output lacks %q:\n%s", want, text)
		}
	}
}

// A review with no model configured is an error that names the missing
// setting; the server must not print anything to stdout on the way, since
// stdout is the protocol.
func TestMCPReviewWithoutAModelIsAnErrorNotAPanic(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLM_PROVIDER", "")
	t.Setenv("LLM_MODEL", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("LLM_API_KEY", "")
	session := mcpSession(t, root)
	for _, name := range []string{"review", "ai_slop"} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Errorf("%s without a model did not error: %s", name, textOf(res))
		}
	}
}

func TestReviewTextOrdersBySeverityAndCarriesTheGate(t *testing.T) {
	text := reviewText(ReviewOut{
		Summary: "Walkthrough.", Files: 2, FailOn: "warning", Failed: true,
		Findings: []Finding{
			{Path: "b.go", Line: 3, Severity: "nit", Class: "style", Title: "Naming", Rationale: "r"},
			{Path: "a.go", Line: 9, Severity: "error", Class: "correctness", Title: "Nil deref", Rationale: "r", Suggestion: "x := y\nreturn x"},
			{Path: "go.mod", Line: 1, Severity: "warning", Class: "security", Title: "CVE-1", Rationale: "r", Source: "osv-scanner(CVE-1)"},
		},
		Counts: map[string]int{"nit": 1, "error": 1, "warning": 1},
	})
	if !strings.HasPrefix(text, "Walkthrough.\n\n2 file(s) reviewed, 3 finding(s) (1 error, 1 warning, 1 nit); gate warning failed.") {
		t.Errorf("header:\n%s", text)
	}
	if strings.Index(text, "Nil deref") > strings.Index(text, "CVE-1") || strings.Index(text, "CVE-1") > strings.Index(text, "Naming") {
		t.Errorf("not ordered by severity:\n%s", text)
	}
	if !strings.Contains(text, "reported by osv-scanner(CVE-1)") || !strings.Contains(text, "suggestion:\n    x := y\n    return x") {
		t.Errorf("source or suggestion missing:\n%s", text)
	}
}

func textOf(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func sortedStrings(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// The citation reaches the text half of the result, not only the JSON.
//
// A client reading the text sees why a finding was removed, and the entry that
// reason rests on is part of it. Rendering it on one half only makes the
// documented promise true for half the consumers.
func TestReviewTextCarriesTheCitation(t *testing.T) {
	text := reviewText(ReviewOut{
		Withheld: []Withheld{{
			Path: "a.go", Line: 4, Title: "Deferred close in a loop",
			Expert: "resource", Reason: "the loop body returns", Cited: "go-defer-in-loop",
		}},
	})
	// The whole line, so the id cannot run into the reason: a reader has to be
	// able to see where the id ends.
	if !strings.Contains(text, "(resource: the loop body returns) (citing go-defer-in-loop)") {
		t.Errorf("the citation did not render after the reason:\n%s", text)
	}

	// And a withheld finding with no citation reads cleanly.
	plain := reviewText(ReviewOut{
		Withheld: []Withheld{{Path: "a.go", Line: 4, Title: "T", Expert: "resource", Reason: "why"}},
	})
	if !strings.Contains(plain, "(resource: why)") {
		t.Errorf("an uncited withheld finding did not render cleanly:\n%s", plain)
	}
}

func TestEveryLocalToolIsReadOnlyAndSaysWhetherItReachesAModel(t *testing.T) {
	session := mcpSession(t, t.TempDir())
	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		a := tool.Annotations
		if tool.Title == "" || a == nil || a.Title == "" || !a.ReadOnlyHint || a.OpenWorldHint == nil {
			t.Errorf("%s needs a title, readOnlyHint and an explicit openWorldHint: %+v", tool.Name, a)
			continue
		}
		// A tool that can call the model provider is open world; the one that
		// reads local files only is closed and gives the same answer twice.
		local := tool.Name == "explain_config"
		if *a.OpenWorldHint == local || a.IdempotentHint != local {
			t.Errorf("%s: openWorld=%v idempotent=%v, want openWorld=%v idempotent=%v", tool.Name, *a.OpenWorldHint, a.IdempotentHint, !local, local)
		}
	}
}

func TestTheLocalServerRoutesAnAgentToTheRightTool(t *testing.T) {
	session := mcpSession(t, t.TempDir())
	text := session.InitializeResult().Instructions
	for _, name := range []string{"review", "full_review", "repo_score", "code_smell", "ai_slop", "security_scan", "explain_config"} {
		if !strings.Contains(text, name) {
			t.Errorf("instructions never route to %s: %q", name, text)
		}
	}
}

func TestTheLocalServerServesItsEmbeddedSkillsOverMCP(t *testing.T) {
	session := mcpSession(t, t.TempDir())
	if _, ok := session.InitializeResult().Capabilities.Extensions[skillsmcp.Extension]; !ok {
		t.Fatalf("capabilities omit %s: %+v", skillsmcp.Extension, session.InitializeResult().Capabilities.Extensions)
	}

	_, cat := newMCPServer(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if cat == nil {
		t.Fatal("local skills catalog is nil")
	}
	msg, err := jsonrpc.DecodeMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	reply, handled := cat.Answer(msg)
	if !handled || reply.Error != nil {
		t.Fatalf("skills/list: handled=%v err=%+v", handled, reply.Error)
	}
	var listed struct {
		Skills []skillsmcp.Skill `json:"skills"`
	}
	if err := json.Unmarshal(reply.Result, &listed); err != nil || len(listed.Skills) != 5 {
		t.Fatalf("skills/list = %v %s, want 5 skills", err, reply.Result)
	}

	read, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://review-change/SKILL.md"})
	if err != nil || len(read.Contents) == 0 {
		t.Fatalf("resources/read review-change: %v %+v", err, read)
	}
	sum := sha256.Sum256([]byte(read.Contents[0].Text))
	wantDigest := "sha256:" + hex.EncodeToString(sum[:])
	found := false
	for _, sk := range listed.Skills {
		for _, f := range sk.Resources {
			if f.URI == "skill://review-change/SKILL.md" {
				found = true
				if f.Digest != wantDigest {
					t.Errorf("listed digest = %s, served bytes digest = %s", f.Digest, wantDigest)
				}
			}
		}
	}
	if !found {
		t.Error("skill://review-change/SKILL.md was not in skills/list")
	}
}

func TestMCPReviewPostsLocalRepoFromGitOriginToInsightsServer(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	model := newFakeModel(t)
	repo := gitRepo(t, model)
	runGitForInsightsTest(t, repo, "remote", "add", "origin", "git@github.com:nocturnium/salamander.git")

	var got struct {
		Repo, Ref, Commit string
		Report            struct {
			Findings []struct{ Path string }
		}
	}
	var authHeader string
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/reviews" {
			http.NotFound(w, r)
			return
		}
		hits++
		authHeader = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	signedInRig(t, srv.URL, nil)
	userCfg := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(userCfg, []byte("server:\n  url: "+srv.URL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NITPICK_USER_CONFIG", userCfg)
	t.Setenv("NITPICK_NO_USER_CONFIG", "")
	t.Setenv("NITPICK_TRUST_CONFIG_ENDPOINTS", "1")
	t.Setenv("GITHUB_REPOSITORY", "")

	session := mcpSession(t, repo)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "review",
		Arguments: map[string]any{"no_linters": true},
	})
	if err != nil {
		t.Fatalf("MCP review: %v", err)
	}
	if res.IsError {
		t.Fatalf("MCP review returned error: %s", textOf(res))
	}
	if hits != 1 || authHeader != "Bearer npt_STORED-I" || got.Repo != "nocturnium/salamander" || got.Ref != "main" || len(got.Commit) != 40 || len(got.Report.Findings) == 0 {
		t.Fatalf("hits=%d auth=%q sent=%+v, want 1 post for nocturnium/salamander with stored insights token", hits, authHeader, got)
	}
}

// MCP review uses the same default compact multi-agent review engine as the
// CLI: on a 1-file diff it invokes submit_findings for general and security
// (without sweep) and submit_grades for critique without calling triage, and
// populates a non-empty summary receipt.
func TestMCPReviewUsesDefaultCompactDeepEngineAndPopulatesSummary(t *testing.T) {
	model := newFakeModel(t)
	repo := gitRepo(t, model)
	t.Setenv("NITPICK_NO_USER_CONFIG", "1")
	t.Setenv("NITPICK_TRUST_CONFIG_ENDPOINTS", "1")
	t.Setenv("GITHUB_REPOSITORY", "")

	session := mcpSession(t, repo)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "review",
		Arguments: map[string]any{"no_linters": true},
	})
	if err != nil {
		t.Fatalf("MCP review: %v", err)
	}
	if res.IsError {
		t.Fatalf("MCP review returned error: %s", textOf(res))
	}
	if got := model.callsMatching(`"submit_findings"`); got != 2 {
		t.Errorf("submit_findings calls = %d, want 2 (general and security on 1-file diff)", got)
	}
	if got := model.callsMatching(`"submit_grades"`); got != 1 {
		t.Errorf("submit_grades calls = %d, want 1 (deep critique)", got)
	}
	if got := model.callsMatching("triaging findings"); got != 0 {
		t.Errorf("triage calls = %d, want 0 under deep review", got)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out ReviewOut
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal ReviewOut: %v", err)
	}
	if !out.Complete || len(out.Findings) != 1 || out.Summary == "" {
		t.Fatalf("ReviewOut = %+v, want complete with 1 finding and non-empty summary", out)
	}
}

func TestMCPReviewRejectsFlagLikeBaseOrHeadRevisions(t *testing.T) {
	root := t.TempDir()
	output := filepath.Join(root, "unexpected-output")
	tools := &mcpTools{}
	for _, tc := range []struct {
		field string
		input ReviewIn
	}{
		{"base", ReviewIn{Repo: root, Base: "--output=" + output}},
		{"head", ReviewIn{Repo: root, Head: "--not-a-revision"}},
		{"base", ReviewIn{Repo: root, Base: "main\x00"}},
		{"head", ReviewIn{Repo: root, Head: "main\u00a0"}},
		{"head", ReviewIn{Repo: root, Head: "main\x7f"}},
	} {
		// A second invalid input keeps this test away from Git even without the revision guard.
		tc.input.TimeoutSeconds = -1
		if _, _, err := tools.review(t.Context(), nil, tc.input); err == nil || err.Error() != "invalid "+tc.field+" revision" {
			t.Errorf("%+v: got %v, want invalid %s revision", tc.input, err, tc.field)
		}
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		t.Fatalf("unexpected output file: Lstat error = %v", err)
	}
}

func TestMCPTreeAndSecurityScansPostLocalRepoToInsightsServer(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	model := newFakeModel(t)
	repo := gitRepo(t, model)
	runGitForInsightsTest(t, repo, "remote", "add", "origin", "git@github.com:nocturnium/salamander.git")

	type posted struct {
		Repo, Ref, Commit string
		Auth              string
	}
	var posts []posted
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/reviews" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Repo, Ref, Commit string
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		posts = append(posts, posted{Repo: body.Repo, Ref: body.Ref, Commit: body.Commit, Auth: r.Header.Get("Authorization")})
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	signedInRig(t, srv.URL, nil)
	userCfg := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(userCfg, []byte("server:\n  url: "+srv.URL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NITPICK_USER_CONFIG", userCfg)
	t.Setenv("NITPICK_NO_USER_CONFIG", "")
	t.Setenv("NITPICK_TRUST_CONFIG_ENDPOINTS", "1")
	t.Setenv("GITHUB_REPOSITORY", "")

	session := mcpSession(t, repo)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "full_review",
		Arguments: map[string]any{"no_linters": true},
	})
	if err != nil {
		t.Fatalf("MCP full_review: %v", err)
	}
	if res.IsError {
		t.Fatalf("MCP full_review returned error: %s", textOf(res))
	}

	res, err = session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "security_scan",
		Arguments: map[string]any{"no_model": true},
	})
	if err != nil {
		t.Fatalf("MCP security_scan: %v", err)
	}
	if res.IsError {
		t.Fatalf("MCP security_scan returned error: %s", textOf(res))
	}

	if len(posts) != 2 {
		t.Fatalf("posts = %+v, want 2 (full_review and security_scan)", posts)
	}
	for i, p := range posts {
		if p.Auth != "Bearer npt_STORED-I" || p.Repo != "nocturnium/salamander" || p.Ref != "main" || len(p.Commit) != 40 {
			t.Fatalf("post %d = %+v, want stored insights token, repo=nocturnium/salamander, ref=main, and 40-char commit", i, p)
		}
	}
}

func TestTreeAndSecurityHelpersDowngradeInsightsCheckFailureToWarning(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	model := newFakeModel(t)
	repo := gitRepo(t, model)
	t.Setenv("NITPICK_NO_USER_CONFIG", "1")
	t.Setenv("NITPICK_TRUST_CONFIG_ENDPOINTS", "1")
	t.Setenv(EnvInsightsToken, "")

	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))

	treeFlags := &reviewFlags{repo: repo, noLinters: true, insights: insightsFlags{url: "https://np.example.com"}}
	if _, _, err := treeReviewWithOptions(context.Background(), treeFlags, nil, 0, false, log, io.Discard); err != nil {
		t.Fatalf("treeReviewWithOptions failed on missing insights token: %v", err)
	}
	if treeFlags.insights.url != "" {
		t.Fatalf("treeReviewWithOptions kept invalid insights url %q", treeFlags.insights.url)
	}

	secFlags := &reviewFlags{repo: repo, insights: insightsFlags{url: "https://np.example.com"}}
	if _, err := securityScan(context.Background(), secFlags, nil, true, "", false, log); err != nil {
		t.Fatalf("securityScan failed on missing insights token: %v", err)
	}
	if secFlags.insights.url != "" {
		t.Fatalf("securityScan kept invalid insights url %q", secFlags.insights.url)
	}
	if !strings.Contains(logs.String(), "insights unavailable for tree review") || !strings.Contains(logs.String(), "insights unavailable for security scan") {
		t.Fatalf("expected downgrade warnings in logs:\n%s", logs.String())
	}
}
