package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/fix"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// steps is a model that plays a fixed list of replies, one a call.
type steps struct {
	mu    sync.Mutex
	reply []*llms.Response
	n     int
}

func (s *steps) Provider() llms.Provider { return llms.Provider("openrouter") }
func (s *steps) Model() string           { return "steps" }
func (s *steps) GenerateContent(context.Context, []llms.Message, ...llms.CallOption) (*llms.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := min(s.n, len(s.reply)-1)
	s.n++
	return s.reply[i], nil
}
func (s *steps) Stream(context.Context, []llms.Message, ...llms.CallOption) (<-chan llms.StreamChunk, error) {
	return nil, errors.New("unexpected stream")
}

func toolCall(id, name, args string) *llms.Response {
	return &llms.Response{FinishReason: llms.FinishReasonToolCalls,
		ToolCalls: []llms.ToolCall{{ID: id, Type: "function", Function: &llms.FunctionCall{Name: name, Arguments: args}}}}
}

func agentForge() *fakeForge {
	f := newForge()
	f.files = map[string]string{
		"server/server.go": "package server\n",
		"parse/parse.go":   "package parse\n// broken\n",
		"parse/util.go":    "package parse\nfunc Helper() {}\n",
		"docs/readme.md":   "# Helper\n",
		".env":             "SECRET=hunter2\n",
	}
	return f
}

func oneClient(m llms.LLM) roleClients {
	c := llm.NewClientForTest(m, config.ModelSpec{Provider: "openrouter", Model: "steps"})
	return roleClients{Review: c, Implement: c, Critic: c}
}

var headRef = vcs.Ref{Owner: "o", Repo: "r", Number: 7, Head: "head01"}

func serverFinding() fix.Request {
	return fix.Request{
		Findings: []fix.Finding{{Path: "server/server.go", Line: 1, Body: "never rejects", Fingerprint: "fp"}},
		Files:    map[string]string{"server/server.go": "package server\n"},
	}
}

func TestTheImplementerReadsThePullRequestsHeadThroughTheForgeAndFixesAFileTheFindingDoesNotName(t *testing.T) {
	f := agentForge()
	model := &steps{reply: []*llms.Response{
		toolCall("1", "read_file", `{"path":"parse/parse.go"}`),
		toolCall("2", "submit_fix", `{"files":[{"path":"parse/parse.go","content":"package parse\n// fixed\n"}],"skipped":[]}`),
	}}
	roles := rolesFor(f, headRef, oneClient(model), config.Autofix{}, nil, &bytes.Buffer{})
	res, err := roles.Implement(context.Background(), serverFinding())
	if err != nil {
		t.Fatal(err)
	}
	if res.Edits["parse/parse.go"] != "package parse\n// fixed\n" || res.Seen["parse/parse.go"] != "package parse\n// broken\n" {
		t.Errorf("edits %v seen %v", res.Edits, res.Seen)
	}
	if !slices.Contains(f.reads, "parse/parse.go") {
		t.Errorf("the file was not read through the forge: %v", f.reads)
	}
}

func TestNoRoleCanReadASecretFileAndTheForgeIsNeverAskedForIt(t *testing.T) {
	f := agentForge()
	model := &steps{reply: []*llms.Response{
		toolCall("1", "read_file", `{"path":".env"}`),
		toolCall("2", "submit_fix", `{"files":[{"path":".env","content":"x"}],"skipped":[]}`),
	}}
	roles := rolesFor(f, headRef, oneClient(model), config.Autofix{}, nil, &bytes.Buffer{})
	res, err := roles.Implement(context.Background(), serverFinding())
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.reads, ".env") {
		t.Fatal("the secret file was fetched from the forge")
	}
	if _, edited := res.Edits[".env"]; edited || strings.Contains(res.Seen[".env"], "hunter2") {
		t.Errorf("the secret file reached the result: edits %v", res.Edits)
	}
}

func TestRolesThatCannotListTheHeadSayWhyAndReturnAnErrorForEachRole(t *testing.T) {
	f := agentForge()
	f.treeErr = errors.New("the forge truncated the file listing")
	var out bytes.Buffer
	roles := rolesFor(f, headRef, oneClient(&steps{reply: []*llms.Response{toolCall("1", "submit_fix", `{"files":[],"skipped":[]}`)}}), config.Autofix{}, nil, &out)
	if _, err := roles.Review(context.Background(), serverFinding()); err == nil {
		t.Error("the reviewer ran with no listing of the head")
	}
	if _, err := roles.Implement(context.Background(), serverFinding()); err == nil {
		t.Error("the implementer ran with no listing of the head")
	}
	if _, err := roles.Critic(context.Background(), fix.CritiqueRequest{Request: serverFinding(), Diff: "x"}); err == nil {
		t.Error("the critic ran with no listing of the head")
	}
	if !strings.Contains(out.String(), "could not run") || !strings.Contains(out.String(), "truncated") {
		t.Errorf("out %q: want a stated reason", out.String())
	}
}

func TestEachRoleRunsOnItsOwnModelAndTheThreeShareOneListingOfTheHead(t *testing.T) {
	f := agentForge()
	review := &steps{reply: []*llms.Response{toolCall("1", "submit_diagnosis", `{"findings":[{"index":1,"verdict":"confirmed","reason":"r","files":["parse/parse.go"]}]}`)}}
	impl := &steps{reply: []*llms.Response{toolCall("1", "submit_fix", `{"files":[],"skipped":[]}`)}}
	critic := &steps{reply: []*llms.Response{toolCall("1", "submit_verdict", `{"verdict":"accept","reason":"ok"}`)}}
	mk := func(m llms.LLM) *llm.Client {
		return llm.NewClientForTest(m, config.ModelSpec{Provider: "openrouter", Model: "steps"})
	}
	roles := rolesFor(f, headRef, roleClients{Review: mk(review), Implement: mk(impl), Critic: mk(critic)}, config.Autofix{}, nil, &bytes.Buffer{})
	ctx := context.Background()
	if d, err := roles.Review(ctx, serverFinding()); err != nil || d.For(1).Verdict != fix.Confirmed {
		t.Fatalf("review: %+v %v", d, err)
	}
	if _, err := roles.Implement(ctx, serverFinding()); err != nil {
		t.Fatal(err)
	}
	if c, err := roles.Critic(ctx, fix.CritiqueRequest{Request: serverFinding(), Diff: "d"}); err != nil || !c.Accepted() {
		t.Fatalf("critic: %+v %v", c, err)
	}
	if review.n != 1 || impl.n != 1 || critic.n != 1 {
		t.Errorf("model calls: reviewer %d implementer %d critic %d, want one each, each on its own model", review.n, impl.n, critic.n)
	}
	if f.treeCalls != 1 {
		t.Errorf("the head was listed %d times, want once for all three roles", f.treeCalls)
	}
}

func TestListingShowsTheFilesAndDirectoriesDirectlyUnderADirectory(t *testing.T) {
	r, err := newForgeRepo(context.Background(), agentForge(), vcs.Ref{Head: "head01"}, "server/server.go", nil)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := r.List(context.Background(), "")
	slices.Sort(root)
	// The built-in guards refuse .env, so the view does not list it.
	if want := []string{"docs/", "parse/", "server/"}; !slices.Equal(root, want) {
		t.Errorf("root = %v, want %v", root, want)
	}
	parse, _ := r.List(context.Background(), "parse")
	slices.Sort(parse)
	if want := []string{"parse/parse.go", "parse/util.go"}; !slices.Equal(parse, want) {
		t.Errorf("parse = %v, want %v", parse, want)
	}
}

func TestASearchReadsFilesOfTheFindingsKindNearestFirstAndCapsHowManyItReads(t *testing.T) {
	f := agentForge()
	for i := 0; i < 100; i++ {
		f.files["far/dir"+string(rune('a'+i%26))+"/f"+string(rune('a'+i/26))+".go"] = "package far\n"
	}
	r, err := newForgeRepo(context.Background(), f, vcs.Ref{Head: "head01"}, "parse/parse.go", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.reads = nil
	hits, _ := r.Search(context.Background(), "Helper")
	if len(hits) != 1 || !strings.HasPrefix(hits[0], "parse/util.go:2:") {
		t.Errorf("hits = %v, want the helper in the finding's own directory, and not the markdown file", hits)
	}
	if len(f.reads) > searchFiles {
		t.Errorf("a search read %d files, want at most %d", len(f.reads), searchFiles)
	}
	before := len(f.reads)
	_, _ = r.Search(context.Background(), "Helper")
	if len(f.reads) != before {
		t.Errorf("a second search fetched files again: %d then %d", before, len(f.reads))
	}
}

func TestTheForgeViewNeverReadsASecretPathAndDoesNotListIt(t *testing.T) {
	f := agentForge()
	// Even with no extra patterns, the built-in guards refuse .env.
	r, err := newForgeRepo(context.Background(), f, vcs.Ref{Head: "head01"}, "server/server.go", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(context.Background(), ".env"); err == nil {
		t.Fatal("the view read .env")
	}
	if slices.Contains(f.reads, ".env") {
		t.Error(".env was fetched before the guard refused it")
	}
	r, err = newForgeRepo(context.Background(), f, vcs.Ref{Head: "head01"}, "", []string{"credentials*", "secrets/"})
	if err != nil {
		t.Fatal(err)
	}
	f.files["secrets/token.txt"], f.files["credentials.json"] = "AKIA\n", "{}\n"
	f.treeCalls = 0
	r2, _ := newForgeRepo(context.Background(), f, vcs.Ref{Head: "head01"}, "", []string{"credentials*", "secrets/"})
	for _, p := range []string{"secrets/token.txt", "credentials.json"} {
		if _, err := r2.Read(context.Background(), p); err == nil {
			t.Errorf("%q was read although the guards refuse it", p)
		}
	}
	root, _ := r2.List(context.Background(), "")
	for _, p := range root {
		if strings.HasPrefix(p, "secrets") || strings.HasPrefix(p, "credentials") {
			t.Errorf("a denied path was listed: %q", p)
		}
	}
	if slices.Contains(f.reads, "secrets/token.txt") || slices.Contains(f.reads, "credentials.json") {
		t.Errorf("a denied path was fetched from the forge: %v", f.reads)
	}
	_ = r
}

func TestASearchThatCouldNotReadEveryFileSaysSo(t *testing.T) {
	f := agentForge()
	f.files["big.go"] = strings.Repeat("x", searchFileBytes+1)
	f.files["gone.go"] = "Helper // present in the tree listing"
	r, err := newForgeRepo(context.Background(), f, vcs.Ref{Head: "head01"}, "x/y.go", nil)
	if err != nil {
		t.Fatal(err)
	}
	delete(f.files, "gone.go") // listed, but the forge cannot serve it
	hits, _ := r.Search(context.Background(), "Helper")
	joined := strings.Join(hits, "\n")
	if !strings.Contains(joined, "could not be read") {
		t.Errorf("a search that skipped files read as complete: %v", hits)
	}
}
