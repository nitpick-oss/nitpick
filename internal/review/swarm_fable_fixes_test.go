package review

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestSwarmReviewRespectsConfiguredConcurrency(t *testing.T) {
	model := &concurrencyTrackingLLM{hold: 40 * time.Millisecond}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	cfg := config.Defaults()
	cfg.Review.Concurrency = 1
	cfg.Review.Deep.Critique = false

	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	e.Deep = true
	e.SwarmPeers = 3
	e.RepoRoot = appRepo(t)
	e.deepNotes = newDeepNotes()
	e.swarmBoards = newSwarmBoardSet()

	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "system"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	b := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}
	_, outcome := e.swarmReviewBatchWith(t.Context(), []*llm.Client{client}, msgs, b, []string{"correctness"})
	if !outcome.reviewed {
		t.Fatal("swarmReviewBatchWith did not review the batch")
	}
	if model.peak != 1 {
		t.Fatalf("peak concurrent swarm LLM calls = %d, want 1 (review.concurrency)", model.peak)
	}
}

func TestSwarmIsDeepMultiAgentReflectsCompletedPeerCount(t *testing.T) {
	model := &concurrencyTrackingLLM{}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	cfg := config.Defaults()
	cfg.Review.Deep.Critique = false

	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	e.Deep = true
	e.SwarmPeers = 4
	e.RepoRoot = appRepo(t)
	e.deepNotes = newDeepNotes()
	e.swarmBoards = newSwarmBoardSet()

	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "system"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	// Docs-only batch forces peers=1 (trivialOnly).
	docsBatch := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "README.md"}}}}
	_, outcome := e.swarmReviewBatchWith(t.Context(), []*llm.Client{client}, msgs, docsBatch, []string{"correctness"})
	if !outcome.reviewed {
		t.Fatal("swarmReviewBatchWith did not review docs-only batch")
	}
	if e.isDeepMultiAgent() {
		t.Fatal("expected solo threshold when trivial-only swarm batch ran 1 peer")
	}

	// Production batch runs 4 peers, so the multi-agent threshold applies.
	codeBatch := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}
	_, outcome = e.swarmReviewBatchWith(t.Context(), []*llm.Client{client}, msgs, codeBatch, []string{"correctness"})
	if !outcome.reviewed {
		t.Fatal("swarmReviewBatchWith did not review production batch")
	}
	if !e.isDeepMultiAgent() {
		t.Fatal("expected multi-agent threshold when 4 swarm peers completed")
	}
}

func TestSwarmReversedStanceRetractsPriorVerifyCredit(t *testing.T) {
	b := newSwarmBoard()
	claim, err := b.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "app.go", Line: 10, Content: "nil deref"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.post(swarmOverseerName, swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim.ID, Content: "looks real"}); err != nil {
		t.Fatal(err)
	}
	// Overseer reads more code and retracts its verification with a refutation.
	if _, err := b.post(swarmOverseerName, swarmPostInput{Kind: SwarmKindRefute, ClaimID: claim.ID, Content: "guarded by caller check at line 4"}); err != nil {
		t.Fatal(err)
	}
	if got := b.verifiedClaims(); len(got) != 0 {
		t.Fatalf("retracted overseer verify still credited claim: %+v", got)
	}

	// Worker verifies then retracts with refute: claim must be REFUTED, not CONTESTED.
	claim2, err := b.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "app.go", Line: 25, Content: "race"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim2.ID, Content: "confirmed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.post("peer-2", swarmPostInput{Kind: SwarmKindRefute, ClaimID: claim2.ID, Content: "lock held by wrapper"}); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	ledger := b.claimsLedgerLocked()
	b.mu.Unlock()
	if !strings.Contains(ledger, "REFUTED") || strings.Contains(ledger, "CONTESTED") {
		t.Fatalf("retracted worker verify left wrong ledger state:\n%s", ledger)
	}
}

func TestSwarmBoardResetsPeerStateOnRetry(t *testing.T) {
	b := newSwarmBoard()
	b.maxPerPeer = 1
	if _, err := b.post("peer-2", swarmPostInput{Kind: SwarmKindClaim, Path: "app.go", Line: 5, Content: "earlier finding"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.post("peer-1", swarmPostInput{Kind: SwarmKindNote, Content: "used cap"}); err != nil {
		t.Fatal(err)
	}
	if _, _ = b.read("peer-1", true, 0); b.cursors["peer-1"] == 0 {
		t.Fatal("expected cursor to advance")
	}
	if _, err := b.post("peer-1", swarmPostInput{Kind: SwarmKindNote, Content: "over cap"}); err == nil {
		t.Fatal("expected post limit error before reset")
	}

	b.resetPeer("peer-1")
	msgs, _ := b.read("peer-1", true, 0)
	if len(msgs) != 2 {
		t.Fatalf("reset peer saw %d unread messages, want 2", len(msgs))
	}
	if _, err := b.post("peer-1", swarmPostInput{Kind: SwarmKindNote, Content: "retry post"}); err != nil {
		t.Fatalf("reset peer post rejected: %v", err)
	}
}

func TestSwarmExplicitZeroTemperatureIsPreservedForSingleModel(t *testing.T) {
	var mu sync.Mutex
	var gotTemps []float64
	model := &fnLLM{fn: func(_ context.Context, _ []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
		applied := llms.ApplyOptions(opts...)
		mu.Lock()
		if applied.Temperature != nil {
			gotTemps = append(gotTemps, *applied.Temperature)
		}
		mu.Unlock()
		return &llms.Response{
			ToolCalls: []llms.ToolCall{{
				ID:       "s1",
				Type:     "function",
				Function: &llms.FunctionCall{Name: submitFindings, Arguments: `{"findings":[]}`},
			}},
		}, nil
	}}
	zero := 0.0
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m", Temperature: &zero})
	cfg := config.Defaults()
	cfg.Review.Deep.Critique = false

	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	e.Deep = true
	e.SwarmPeers = 2
	e.RepoRoot = appRepo(t)
	e.deepNotes = newDeepNotes()
	e.swarmBoards = newSwarmBoardSet()

	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "system"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	b := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}
	if _, outcome := e.swarmReviewBatchWith(t.Context(), []*llm.Client{client}, msgs, b, []string{"correctness"}); !outcome.reviewed {
		t.Fatal("swarmReviewBatchWith did not review")
	}
	if len(gotTemps) == 0 {
		t.Fatal("no temperature options recorded")
	}
	for _, temp := range gotTemps {
		if temp != 0 {
			t.Fatalf("explicit temperature=0 was clobbered to %v", temp)
		}
	}
}

func TestSwarmResumeRehydratesBoardDigestForCritique(t *testing.T) {
	// Run 1 executes analyzeBatchClientsWithOptions live, posting a board
	// refutation and saving findings plus storedSwarmBoard into progress.
	// Run 2 resumes from that checkpoint through the same production method
	// (with a model that fails if called) and must rehydrate e.swarmBoards.
	repo := appRepo(t)
	cfg := config.Defaults()
	cfg.Review.Incremental = true
	cfg.Review.Deep.Critique = false

	liveModel := &fnLLM{fn: func(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
		args, _ := json.Marshal(map[string]any{
			"kind":    "note",
			"path":    "app.go",
			"line":    4,
			"content": "disproved by guard in caller.go:12",
		})
		return &llms.Response{
			ToolCalls: []llms.ToolCall{
				{ID: "p1", Type: "function", Function: &llms.FunctionCall{Name: swarmToolPost, Arguments: string(args)}},
				{ID: "s1", Type: "function", Function: &llms.FunctionCall{Name: submitFindings, Arguments: `{"findings":[]}`}},
			},
		}, nil
	}}
	liveClient := llm.NewClientForTest(liveModel, config.ModelSpec{Provider: "test", Model: "m"})
	p1 := &reviewProgress{policy: "pol", now: "head1", current: map[string]json.RawMessage{}, rank: map[string]int{}}
	e1 := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: liveClient}, nil
	}, nil)
	e1.Roles = &llm.Roles{Review: liveClient}
	e1.Deep = true
	e1.SwarmPeers = 1
	e1.RepoRoot = repo
	e1.deepNotes = newDeepNotes()
	e1.swarmBoards = newSwarmBoardSet()
	e1.progress = p1

	b := bundle.Batch{Entries: []bundle.Entry{{File: file("app.go", 2, 0)}}}
	if _, err := e1.analyzeBatchClientsWithOptions(t.Context(), []*llm.Client{liveClient}, "system", "", b, false, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e1.swarmBoards.evidenceDigest(swarmCritiqueDigestChars), "disproved by guard in caller.go:12") {
		t.Fatal("run 1 did not record board note")
	}

	// Run 2 resumes from p1.current; any live model call fails the test.
	noCallClient := llm.NewClientForTest(&fnLLM{fn: func(context.Context, []llms.Message, ...llms.CallOption) (*llms.Response, error) {
		t.Fatal("resumed swarm batch should reuse cached findings without calling model")
		return nil, nil
	}}, config.ModelSpec{Provider: "test", Model: "m"})
	p2 := &reviewProgress{policy: "pol", now: "head1", prior: p1.current, current: map[string]json.RawMessage{}, rank: map[string]int{}}
	e2 := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: noCallClient}, nil
	}, nil)
	e2.Roles = &llm.Roles{Review: noCallClient}
	e2.Deep = true
	e2.SwarmPeers = 1
	e2.RepoRoot = repo
	e2.deepNotes = newDeepNotes()
	e2.swarmBoards = newSwarmBoardSet()
	e2.progress = p2

	if _, err := e2.analyzeBatchClientsWithOptions(t.Context(), []*llm.Client{noCallClient}, "system", "", b, false, false); err != nil {
		t.Fatal(err)
	}
	digest := e2.swarmBoards.evidenceDigest(swarmCritiqueDigestChars)
	if !strings.Contains(digest, "disproved by guard in caller.go:12") {
		t.Fatalf("resumed run did not rehydrate board digest:\n%s", digest)
	}
}

func TestSwarmClaimWithoutLocationWarnsAndCorroborationCoversAuthorAndEndLine(t *testing.T) {
	b := newSwarmBoard()
	missingLoc, err := b.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Content: "bug somewhere"})
	if err != nil {
		t.Fatal(err)
	}
	if note := b.claimTargetNote(missingLoc); !strings.Contains(note, "path and line") {
		t.Fatalf("claimTargetNote(missing path/line) = %q, want guidance", note)
	}

	claim, err := b.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "app.go", Line: 35, Content: "leak in branch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim.ID, Content: "confirmed"}); err != nil {
		t.Fatal(err)
	}
	// Multi-line finding filed only by peer-2 spanning lines 10..40; claim is at 35.
	findings := []Finding{{Path: "app.go", Line: 10, EndLine: 40, Title: "leak", deepAgents: []string{"peer-2"}}}
	applyBoardCorroboration(findings, b)
	if got := corroborationsOf(findings[0]); got != 2 {
		t.Fatalf("corroborations = %d (agents=%v), want 2 (peer-1 author + peer-2 verifier)", got, findings[0].deepAgents)
	}
}

func TestSwarmReadSinceAheadOfCursorDoesNotSkipUnreadMessages(t *testing.T) {
	b := newSwarmBoard()
	for range 5 {
		if _, err := b.post("peer-2", swarmPostInput{Kind: SwarmKindNote, Content: "msg"}); err != nil {
			t.Fatal(err)
		}
	}
	b.mu.Lock()
	b.cursors["peer-1"] = 1
	b.mu.Unlock()

	_, _ = b.read("peer-1", false, 4)
	if unread := b.unreadCountFromOthers("peer-1"); unread != 4 {
		t.Fatalf("unread after since=4 = %d, want 4 (messages 2..5 must not be skipped)", unread)
	}
}

func TestSwarmBoardTrafficDoesNotExhaustRepoLookupBudget(t *testing.T) {
	b := newSwarmBoard()
	big := strings.Repeat("x", 3500)
	for range 12 {
		_, _ = b.post("peer-2", swarmPostInput{Kind: SwarmKindNote, Content: big})
	}
	// Turn 1..25: read_board(unread=false) repeatedly (each ~10KB, well past 180KB),
	// then call read_file on app.go and verify it still returns file content.
	turn := 0
	sawFileContent := false
	model := &fnLLM{fn: func(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
		turn++
		if turn <= 20 {
			return &llms.Response{
				ToolCalls: []llms.ToolCall{{
					ID:       "rb",
					Type:     "function",
					Function: &llms.FunctionCall{Name: swarmToolRead, Arguments: `{"unread":false}`},
				}},
			}, nil
		}
		if turn == 21 {
			return &llms.Response{
				ToolCalls: []llms.ToolCall{{
					ID:       "rf",
					Type:     "function",
					Function: &llms.FunctionCall{Name: "read_file", Arguments: `{"path":"app.go","start_line":1,"end_line":5}`},
				}},
			}, nil
		}
		last := msgs[len(msgs)-1].Content
		if strings.Contains(last, "package ") && !strings.Contains(last, "lookup budget is spent") {
			sawFileContent = true
		}
		return &llms.Response{
			ToolCalls: []llms.ToolCall{{
				ID:       "sub",
				Type:     "function",
				Function: &llms.FunctionCall{Name: submitFindings, Arguments: `{"findings":[]}`},
			}},
		}, nil
	}}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	cfg := config.Defaults()
	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	tools := newRepoTools(appRepo(t), nil, vcs.Ref{})

	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "system"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	if _, err := e.runSwarmPeer(t.Context(), client, "peer-1", msgs, []string{"correctness"}, tools, b, 25, config.ReasoningOff, 0, 0); err != nil {
		t.Fatal(err)
	}
	if !sawFileContent {
		t.Fatal("board reads exhausted the repo lookup budget and blocked read_file")
	}
}

func TestSwarmPeerExecutesPostMessageAlongsideSubmitFindings(t *testing.T) {
	b := newSwarmBoard()
	claim, _ := b.post("peer-2", swarmPostInput{Kind: SwarmKindClaim, Path: "app.go", Line: 4, Content: "bug"})

	model := &fnLLM{fn: func(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
		args, _ := json.Marshal(map[string]any{"kind": "verify", "claim_id": claim.ID, "content": "verified in app.go"})
		return &llms.Response{
			ToolCalls: []llms.ToolCall{
				{
					ID:       "sub",
					Type:     "function",
					Function: &llms.FunctionCall{Name: submitFindings, Arguments: `{"findings":[]}`},
				},
				{
					ID:       "pm",
					Type:     "function",
					Function: &llms.FunctionCall{Name: swarmToolPost, Arguments: string(args)},
				},
			},
		}, nil
	}}
	client := llm.NewClientForTest(model, config.ModelSpec{Provider: "test", Model: "m"})
	cfg := config.Defaults()
	e := NewEngine(cfg, &stubProvider{diff: engineDiff}, nil, func(*config.Config) (*llm.Roles, error) {
		return &llm.Roles{Review: client}, nil
	}, nil)
	e.Roles = &llm.Roles{Review: client}
	tools := newRepoTools(appRepo(t), nil, vcs.Ref{})

	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "system"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	if _, err := e.runSwarmPeer(t.Context(), client, "peer-1", msgs, []string{"correctness"}, tools, b, 4, config.ReasoningOff, 0, 0); err != nil {
		t.Fatal(err)
	}
	if got := b.verifiedClaims(); len(got) != 1 {
		t.Fatalf("same-turn post_message alongside submit_findings was dropped: verified=%+v", got)
	}
}
