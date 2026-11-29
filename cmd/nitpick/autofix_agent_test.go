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

func TestTheAgentReadsThePullRequestsHeadThroughTheForgeAndFixesAFileTheFindingDoesNotName(t *testing.T) {
	f := agentForge()
	model := &steps{reply: []*llms.Response{
		toolCall("1", "read_file", `{"path":"parse/parse.go"}`),
		toolCall("2", "submit_fix", `{"files":[{"path":"parse/parse.go","content":"package parse\n// fixed\n"}],"skipped":[]}`),
	}}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "openrouter", Model: "steps"})
	var out bytes.Buffer
	agent := agentFor(f, vcs.Ref{Owner: "o", Repo: "r", Number: 7, Head: "head01"}, client, config.Autofix{}, nil, &out)
	res, err := agent(context.Background(), fix.Request{
		Findings: []fix.Finding{{Path: "server/server.go", Line: 1, Body: "never rejects", Fingerprint: "fp"}},
		Files:    map[string]string{"server/server.go": "package server\n"},
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if res.Edits["parse/parse.go"] != "package parse\n// fixed\n" || res.Seen["parse/parse.go"] != "package parse\n// broken\n" {
		t.Errorf("edits %v seen %v", res.Edits, res.Seen)
	}
	if !slices.Contains(f.reads, "parse/parse.go") {
		t.Errorf("the file was not read through the forge: %v", f.reads)
	}
}

func TestTheAgentCannotReadASecretFileAndNeverAsksTheForgeForIt(t *testing.T) {
	f := agentForge()
	model := &steps{reply: []*llms.Response{
		toolCall("1", "read_file", `{"path":".env"}`),
		toolCall("2", "submit_fix", `{"files":[{"path":".env","content":"x"}],"skipped":[]}`),
	}}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "openrouter", Model: "steps"})
	agent := agentFor(f, vcs.Ref{Owner: "o", Repo: "r", Number: 7, Head: "head01"}, client, config.Autofix{}, nil, &bytes.Buffer{})
	res, err := agent(context.Background(), fix.Request{
		Findings: []fix.Finding{{Path: "server/server.go", Line: 1, Body: "x", Fingerprint: "fp"}},
		Files:    map[string]string{"server/server.go": "package server\n"},
	})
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

func TestAnAgentThatCannotListTheTreeSaysSoAndReturnsAnErrorNotAFix(t *testing.T) {
	f := agentForge()
	f.treeErr = errors.New("the forge truncated the file listing")
	client := llm.NewClientForTest(&steps{reply: []*llms.Response{toolCall("1", "submit_fix", `{"files":[],"skipped":[]}`)}},
		config.ModelSpec{Provider: "openrouter", Model: "steps"})
	var out bytes.Buffer
	agent := agentFor(f, vcs.Ref{Owner: "o", Repo: "r", Number: 7, Head: "head01"}, client, config.Autofix{}, nil, &out)
	_, err := agent(context.Background(), fix.Request{
		Findings: []fix.Finding{{Path: "server/server.go", Line: 1, Body: "x", Fingerprint: "fp"}},
		Files:    map[string]string{"server/server.go": "package server\n"},
	})
	if err == nil || !strings.Contains(out.String(), "the agent could not run") || !strings.Contains(out.String(), "truncated") {
		t.Errorf("err %v, out %q: want a stated reason", err, out.String())
	}
}

func TestListingShowsTheFilesAndDirectoriesDirectlyUnderADirectory(t *testing.T) {
	r, err := newForgeRepo(context.Background(), agentForge(), vcs.Ref{Head: "head01"}, "server/server.go")
	if err != nil {
		t.Fatal(err)
	}
	root, _ := r.List(context.Background(), "")
	slices.Sort(root)
	if want := []string{".env", "docs/", "parse/", "server/"}; !slices.Equal(root, want) {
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
	r, err := newForgeRepo(context.Background(), f, vcs.Ref{Head: "head01"}, "parse/parse.go")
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
