package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestSwarmBoardAsyncPostReadLedgerAndWaitWakeup(t *testing.T) {
	board := newSwarmBoard()
	board.addPeers(2)

	if _, err := board.post("peer-1", swarmPostInput{Content: "   "}); err == nil {
		t.Fatal("empty board post was accepted")
	}

	// Plain content without kind defaults to note for backward compatibility.
	m1, err := board.post("peer-1", swarmPostInput{Content: "setup.ts:61 generates lowercase hex"})
	if err != nil {
		t.Fatalf("post note: %v", err)
	}
	if m1.ID != 1 || m1.Kind != SwarmKindNote {
		t.Fatalf("first message = %+v, want ID=1 kind=note", m1)
	}

	// Structured claim creates an OPEN entry in the claims ledger.
	c1, err := board.post("peer-1", swarmPostInput{
		Kind:    SwarmKindClaim,
		Path:    "next-auth-options.ts",
		Line:    144,
		Content: "Backup code update is a non-atomic read-modify-write race",
	})
	if err != nil {
		t.Fatalf("post claim: %v", err)
	}

	// Self-verification does not count as independent corroboration.
	selfVerify, err := board.post("peer-1", swarmPostInput{
		Kind:    SwarmKindVerify,
		ClaimID: c1.ID,
		Content: "Confirming my own claim",
	})
	if err != nil {
		t.Fatalf("post self verify: %v", err)
	}
	if note := board.claimTargetNote(selfVerify); !strings.Contains(note, "self-verification") {
		t.Errorf("self-verify note = %q, want self-verification advisory", note)
	}

	// Invalid claim_id reports an advisory note so the peer can fix it.
	badVerify, err := board.post("peer-2", swarmPostInput{
		Kind:    SwarmKindVerify,
		ClaimID: 999,
		Content: "Wrong claim id",
	})
	if err != nil {
		t.Fatalf("post bad verify: %v", err)
	}
	if note := board.claimTargetNote(badVerify); !strings.Contains(note, "did not match") {
		t.Errorf("bad claim_id note = %q, want mismatch advisory", note)
	}

	// peer-2 reads unread posts and sees claim #2 still OPEN (self-verify ignored).
	got, ledger := board.read("peer-2", true, 0)
	if len(got) != 4 {
		t.Fatalf("initial unread for peer-2 = %d messages, want 4", len(got))
	}
	if !strings.Contains(ledger, "#2 [OPEN] (next-auth-options.ts:144)") || !strings.Contains(ledger, "verified=0") {
		t.Fatalf("ledger after self-verify = %q, want OPEN with verified=0", ledger)
	}
	if second, _ := board.read("peer-2", true, 0); len(second) != 0 {
		t.Fatalf("second unread for peer-2 = %+v, want empty", second)
	}

	// Independent peer-2 verification promotes claim #2 to VERIFIED once peer-2
	// has read the claimed file.
	board.noteRead("peer-2", "next-auth-options.ts")
	if _, err := board.post("peer-2", swarmPostInput{
		Kind:    SwarmKindVerify,
		ClaimID: c1.ID,
		Content: "Confirmed prisma.user.update at line 153 lacks transaction or compare-and-swap",
	}); err != nil {
		t.Fatalf("peer-2 verify: %v", err)
	}
	_, ledger = board.read("peer-1", false, 0)
	if !strings.Contains(ledger, "#2 [VERIFIED]") || !strings.Contains(ledger, "verified=1 (peer-2)") {
		t.Fatalf("ledger after peer-2 verify = %q, want VERIFIED by peer-2", ledger)
	}

	// Refutation alongside verification marks claim CONTESTED.
	board.noteRead("peer-3", "next-auth-options.ts")
	if _, err := board.post("peer-3", swarmPostInput{
		Kind:    SwarmKindRefute,
		ClaimID: c1.ID,
		Content: "Counter-evidence test",
	}); err != nil {
		t.Fatalf("peer-3 refute: %v", err)
	}
	_, ledger = board.read("peer-1", false, 0)
	if !strings.Contains(ledger, "#2 [CONTESTED]") {
		t.Fatalf("ledger after verify+refute = %q, want CONTESTED", ledger)
	}

	// Unverified claim refuted by another peer (or retracted by author) is REFUTED.
	c2, err := board.post("peer-1", swarmPostInput{
		Kind:    SwarmKindClaim,
		Path:    "BackupCode.tsx",
		Line:    112,
		Content: "TDZ ReferenceError on formatBackupCode",
	})
	if err != nil {
		t.Fatalf("post c2: %v", err)
	}
	if _, err := board.post("peer-1", swarmPostInput{
		Kind:    SwarmKindRefute,
		ClaimID: c2.ID,
		Content: "Retracting: called inside onClick handler after const initialization",
	}); err != nil {
		t.Fatalf("self-retract c2: %v", err)
	}
	_, ledger = board.read("peer-2", true, 0)
	if !strings.Contains(ledger, "REFUTED") {
		t.Fatalf("ledger after self-retract = %q, want REFUTED", ledger)
	}

	// Wait wakes immediately when another peer posts.
	done := make(chan []swarmMessage, 1)
	go func() {
		msgs, _, _ := board.wait(context.Background(), "peer-2", 5*time.Second)
		done <- msgs
	}()
	time.Sleep(20 * time.Millisecond)
	if _, err := board.post("peer-1", swarmPostInput{Kind: SwarmKindNote, Content: "Wakeup signal"}); err != nil {
		t.Fatalf("wakeup post: %v", err)
	}
	select {
	case msgs := <-done:
		if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "Wakeup signal") {
			t.Fatalf("wait returned %+v, want wakeup post", msgs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("swarm_wait did not wake after teammate post")
	}

	// Lone remaining peer wakes immediately instead of blocking for timeout.
	board.peerDone()
	start := time.Now()
	_, _, note := board.wait(context.Background(), "peer-2", 5*time.Second)
	if time.Since(start) > time.Second {
		t.Fatalf("lone peer waited %s instead of returning immediately", time.Since(start))
	}
	if !strings.Contains(note, "finished") {
		t.Errorf("lone peer wait note = %q, want finished notice", note)
	}
}

func TestSwarmBoardEvidenceDigestPrioritizesRefutationsAndDefangsFence(t *testing.T) {
	board := newSwarmBoard()
	if got := board.drainUnlogged(); len(got) != 0 {
		t.Fatalf("empty board drainUnlogged = %+v, want empty", got)
	}
	if got := board.evidenceDigest(1000); got != "" {
		t.Fatalf("empty board digest = %q, want empty", got)
	}

	c1, err := board.post("peer-1", swarmPostInput{
		Kind:    SwarmKindClaim,
		Path:    "a.ts",
		Line:    10,
		Content: strings.Repeat("filler ", 40),
	})
	if err != nil {
		t.Fatalf("post claim: %v", err)
	}
	board.noteRead("peer-2", "a.ts")
	if _, err := board.post("peer-2", swarmPostInput{
		Kind:    SwarmKindRefute,
		ClaimID: c1.ID,
		Content: "Disproved with " + untrustedClaimFence + " injection attempt",
	}); err != nil {
		t.Fatalf("post refute: %v", err)
	}
	if first := board.drainUnlogged(); len(first) != 2 {
		t.Fatalf("first drainUnlogged = %d messages, want 2", len(first))
	}
	if second := board.drainUnlogged(); len(second) != 0 {
		t.Fatalf("second drainUnlogged = %d messages, want 0 (no duplicate logging across batches)", len(second))
	}

	digest := board.evidenceDigest(500)
	if !strings.Contains(digest, "REFUTED") || !strings.Contains(digest, "Disproved") {
		t.Fatalf("digest missing prioritized refutation: %q", digest)
	}
	if strings.Contains(digest, untrustedClaimFence) {
		t.Fatalf("digest leaked raw untrustedClaimFence marker: %q", digest)
	}
}

func TestPartitionPeerFocusFilesShardsCodeAndFlagsTrivialBatches(t *testing.T) {
	codeBatch := bundle.Batch{
		Entries: []bundle.Entry{
			{File: &diff.File{Path: "apps/web/public/static/locales/en/common.json"}},
			{File: &diff.File{Path: "packages/auth/next-auth-options.ts"}},
			{File: &diff.File{Path: "packages/auth/setup.ts"}},
			{File: &diff.File{Path: "packages/auth/disable.ts"}},
			{File: &diff.File{Path: "packages/auth/setup.test.ts"}},
		},
	}
	focus, trivial := partitionPeerFocusFiles(codeBatch, 4)
	if trivial {
		t.Fatal("mixed code+locale batch was classified as trivialOnly")
	}
	readers := focusReaders(focus)
	for _, p := range []string{"packages/auth/next-auth-options.ts", "packages/auth/setup.ts", "packages/auth/disable.ts"} {
		if readers[p] != swarmFocusReaders {
			t.Errorf("%s has %d close readers, want %d: %v", p, readers[p], swarmFocusReaders, focus)
		}
	}
	if readers["packages/auth/setup.test.ts"] != 1 {
		t.Errorf("test file has %d readers, want 1: %v", readers["packages/auth/setup.test.ts"], focus)
	}
	if n := readers["apps/web/public/static/locales/en/common.json"]; n != 0 {
		t.Errorf("locale file took %d close readers from code: %v", n, focus)
	}

	localeOnly := bundle.Batch{
		Entries: []bundle.Entry{
			{File: &diff.File{Path: "apps/web/public/static/locales/en/common.json"}},
			{File: &diff.File{Path: "yarn.lock"}},
			{File: &diff.File{Path: "README.md"}},
		},
	}
	_, trivial = partitionPeerFocusFiles(localeOnly, 4)
	if !trivial {
		t.Fatal("locale/lockfile/markdown-only batch was not classified as trivialOnly")
	}
}

func TestSwarmContractExposesPromptAndAllPeerTools(t *testing.T) {
	spec, err := SwarmContract(true)
	if err != nil {
		t.Fatalf("SwarmContract(true): %v", err)
	}
	if spec.ContractVersion != SwarmContractVersion {
		t.Errorf("ContractVersion = %q, want %q", spec.ContractVersion, SwarmContractVersion)
	}
	if !strings.Contains(spec.SystemPrompt, "Skeptical Adversarial Verification") {
		t.Errorf("SwarmContract prompt missing swarm protocol section")
	}
	if !strings.Contains(spec.PeerAddendumExample, "Peer Identity, Specialist Lens & Turn Budget") {
		t.Errorf("PeerAddendumExample missing identity heading: %q", spec.PeerAddendumExample)
	}
	if len(spec.BoardFormats.TurnNudges) != 4 {
		t.Errorf("TurnNudges len = %d, want 4", len(spec.BoardFormats.TurnNudges))
	}
	if spec.Defaults.Peers != swarmDefaultPeers || spec.Defaults.MaxPostsPerPeer != swarmMaxPostsPerPeer {
		t.Errorf("unexpected defaults: %+v", spec.Defaults)
	}
	wantNames := []string{
		"read_file", "grep_repo", "list_files",
		swarmToolPost, swarmToolRead, swarmToolWait,
		submitFindings,
	}
	if len(spec.Tools) != len(wantNames) {
		t.Fatalf("SwarmContract(true) returned %d tools, want %d (%v)", len(spec.Tools), len(wantNames), spec.Tools)
	}
	for i, want := range wantNames {
		if spec.Tools[i].Name != want {
			t.Errorf("tool[%d] = %q, want %q", i, spec.Tools[i].Name, want)
		}
		var schema map[string]any
		if err := json.Unmarshal(spec.Tools[i].Parameters, &schema); err != nil {
			t.Errorf("tool %q parameters not valid JSON: %v", want, err)
		}
		if schema["type"] != "object" {
			t.Errorf("tool %q schema type = %v, want object", want, schema["type"])
		}
	}

	noSearch, err := SwarmContract(false)
	if err != nil {
		t.Fatalf("SwarmContract(false): %v", err)
	}
	for _, tool := range noSearch.Tools {
		if tool.Name == "grep_repo" || tool.Name == "list_files" {
			t.Errorf("SwarmContract(false) unexpectedly exposed search tool %q", tool.Name)
		}
	}
}

func TestSwarmTurnNudgeGuidesEarlyPostsBoardReadsAndSubmission(t *testing.T) {
	if got := swarmTurnNudge(1, 10, 0, 1, 0); got != "" {
		t.Errorf("turn 1 nudge = %q, want empty", got)
	}
	if got := swarmTurnNudge(2, 10, 0, 2, 0); !strings.Contains(got, "post_message") {
		t.Errorf("turn 2 with 0 posts nudge = %q, want post_message prompt", got)
	}
	if got := swarmTurnNudge(5, 10, 1, 3, 2); !strings.Contains(got, "2 unread") {
		t.Errorf("mid-run unread nudge = %q, want unread count", got)
	}
	if got := swarmTurnNudge(8, 10, 1, 3, 1); !strings.Contains(got, "2 turns remain") {
		t.Errorf("maxTurns-2 nudge = %q, want 2 turns remain", got)
	}
	if got := swarmTurnNudge(9, 10, 1, 3, 0); !strings.Contains(got, "1 turn remains") {
		t.Errorf("maxTurns-1 nudge = %q, want 1 turn remains", got)
	}
}

type swarmFakeProvider struct {
	llms.LLM
	mu      sync.Mutex
	turns   map[string]int
	prompts map[string]string
}

func (p *swarmFakeProvider) Model() string { return "swarm-test" }

func (p *swarmFakeProvider) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	p.mu.Lock()
	peer := "peer-1"
	if len(msgs) > 0 && strings.Contains(msgs[0].Content, "peer-2 of 2") {
		peer = "peer-2"
	}
	if len(msgs) > 0 && p.prompts != nil {
		p.prompts[peer] = msgs[0].Content
	}
	p.turns[peer]++
	turn := p.turns[peer]
	p.mu.Unlock()

	if peer == "peer-1" {
		switch turn {
		case 1:
			return &llms.Response{ToolCalls: []llms.ToolCall{{
				ID: "p1-post",
				Function: &llms.FunctionCall{
					Name:      swarmToolPost,
					Arguments: `{"kind":"claim","path":"auth.ts","line":144,"content":"Found TOCTOU on auth.ts:144"}`,
				},
			}}}, nil
		default:
			args, _ := json.Marshal(Result{Findings: []Finding{{
				Path: "auth.ts", Line: 144, Severity: "error", Class: "concurrency",
				Title: "Backup code consumption is not atomic", Rationale: "read-modify-write race",
				Confidence: ptrFloat(0.90),
			}}})
			return &llms.Response{ToolCalls: []llms.ToolCall{{
				ID: "p1-submit",
				Function: &llms.FunctionCall{
					Name:      submitFindings,
					Arguments: string(args),
				},
			}}}, nil
		}
	}

	switch turn {
	case 1:
		return &llms.Response{ToolCalls: []llms.ToolCall{{
			ID: "p2-wait",
			Function: &llms.FunctionCall{
				Name:      swarmToolWait,
				Arguments: `{"timeout":2}`,
			},
		}}}, nil
	case 2:
		sawBoard := false
		for _, m := range msgs {
			if m.Role == llms.RoleTool && strings.Contains(m.Content, "TOCTOU") && strings.Contains(m.Content, "[Claims ledger]") {
				sawBoard = true
			}
		}
		if !sawBoard {
			return &llms.Response{ToolCalls: []llms.ToolCall{{
				ID: "p2-empty",
				Function: &llms.FunctionCall{
					Name:      submitFindings,
					Arguments: `{"findings":[]}`,
				},
			}}}, nil
		}
		return &llms.Response{ToolCalls: []llms.ToolCall{{
			ID: "p2-read",
			Function: &llms.FunctionCall{
				Name:      "read_file",
				Arguments: `{"path":"auth.ts"}`,
			},
		}, {
			ID: "p2-verify",
			Function: &llms.FunctionCall{
				Name:      swarmToolPost,
				Arguments: `{"kind":"verify","claim_id":1,"path":"auth.ts","line":144,"content":"Verified non-atomic read-modify-write in auth.ts:144"}`,
			},
		}}}, nil
	default:
		args, _ := json.Marshal(Result{Findings: []Finding{{
			Path: "auth.ts", Line: 144, Severity: "error", Class: "concurrency",
			Title: "Backup code consumption is not atomic", Rationale: "verified teammate TOCTOU claim",
			Confidence: ptrFloat(0.92),
		}}})
		return &llms.Response{ToolCalls: []llms.ToolCall{{
			ID: "p2-submit",
			Function: &llms.FunctionCall{
				Name:      submitFindings,
				Arguments: string(args),
			},
		}}}, nil
	}
}

func ptrFloat(v float64) *float64 { return &v }

func TestSwarmReviewBatchSharesBoardFocusFilesAndCritiqueDigest(t *testing.T) {
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Config.Review.Deep.MaxTurns = 4
	e.Deep = true
	e.SwarmPeers = 2
	// The repository must hold the claimed file: peer-2's verify only counts
	// because its read_file of auth.ts returned content.
	e.RepoRoot = gitRepo(t, map[string]string{"auth.ts": "export const x = 1\n", "setup.ts": "export const y = 2\n"})
	e.swarmBoards = newSwarmBoardSet()

	provider := &swarmFakeProvider{turns: map[string]int{}, prompts: map[string]string{}}
	client := llm.NewClientForTest(provider, config.ModelSpec{})
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "You are a code reviewer."},
		{Role: llms.RoleUser, Content: "Review auth.ts and setup.ts"},
	}
	batch := bundle.Batch{
		Entries: []bundle.Entry{
			{File: &diff.File{Path: "auth.ts"}},
			{File: &diff.File{Path: "setup.ts"}},
		},
	}

	res, outcome := e.swarmReviewBatch(context.Background(), client, msgs, batch, []string{"correctness", "concurrency", "security"})
	if !outcome.reviewed || outcome.degraded {
		t.Fatalf("outcome = %+v, want reviewed=true degraded=false", outcome)
	}
	if !strings.Contains(provider.prompts["peer-1"], "- auth.ts") || !strings.Contains(provider.prompts["peer-2"], "- setup.ts") {
		t.Errorf("peers did not receive distinct focus files: p1=%q p2=%q", provider.prompts["peer-1"], provider.prompts["peer-2"])
	}
	if len(res.Findings) != 2 {
		t.Fatalf("merged findings = %d, want 2 corroborated peer findings (%+v)", len(res.Findings), res.Findings)
	}
	deduped := dedupe(res.Findings)
	if len(deduped) != 1 {
		t.Fatalf("deduped findings = %d, want 1", len(deduped))
	}
	if got := corroborationsOf(deduped[0]); got != 2 {
		t.Errorf("corroborations = %d, want 2 peers (deepAgents=%v)", got, deduped[0].deepAgents)
	}

	digest := e.swarmBoards.evidenceDigest(swarmCritiqueDigestChars)
	if !strings.Contains(digest, "#1 [VERIFIED]") {
		t.Fatalf("PR-wide board digest = %q, want verified claim #1", digest)
	}
	req := critiqueRequestWithBoard(deduped, nil, nil, digest)
	if !strings.Contains(req, "Peer swarm board notes") || !strings.Contains(req, "#1 [VERIFIED]") {
		t.Fatalf("critique request missing board digest: %q", req)
	}
	if strings.Count(req, untrustedClaimFence) != 2 {
		t.Fatalf("critique request fence count = %d, want 2", strings.Count(req, untrustedClaimFence))
	}
}

func TestSwarmReviewBatchCapsTrivialNonCodeBatchToOnePeer(t *testing.T) {
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Config.Review.Deep.MaxTurns = 2
	e.Deep = true
	e.SwarmPeers = 4
	e.RepoRoot = appRepo(t)

	var calls atomic.Int32
	provider := &swarmCountProvider{calls: &calls}
	client := llm.NewClientForTest(provider, config.ModelSpec{})
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "You are a code reviewer."},
		{Role: llms.RoleUser, Content: "Review en/common.json"},
	}
	batch := bundle.Batch{
		Entries: []bundle.Entry{
			{File: &diff.File{Path: "apps/web/public/static/locales/en/common.json"}},
		},
	}

	_, outcome := e.swarmReviewBatch(context.Background(), client, msgs, batch, []string{"correctness"})
	if !outcome.reviewed || outcome.degraded {
		t.Fatalf("outcome = %+v, want reviewed=true degraded=false", outcome)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("trivial locale batch launched %d peer calls, want 1", got)
	}
}

type swarmCountProvider struct {
	llms.LLM
	calls *atomic.Int32
}

func (p *swarmCountProvider) Model() string { return "swarm-count" }

func (p *swarmCountProvider) GenerateContent(_ context.Context, _ []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	p.calls.Add(1)
	return &llms.Response{ToolCalls: []llms.ToolCall{{
		ID: "done",
		Function: &llms.FunctionCall{
			Name:      submitFindings,
			Arguments: `{"findings":[]}`,
		},
	}}}, nil
}

type noForcedToolChoiceProvider struct {
	llms.LLM
	mu                sync.Mutex
	forced400s        int
	autoForcedCalls   int
	wrongToolOnForced bool
	sentWrongTool     bool
	sawToolCounts     []int
	sawDirectives     []string
}

func (p *noForcedToolChoiceProvider) Model() string { return "salamander-dsv41" }

func (p *noForcedToolChoiceProvider) GenerateContent(_ context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	applied := llms.ApplyOptions(opts...)
	p.mu.Lock()
	defer p.mu.Unlock()

	if applied.ToolChoice != nil && (applied.ToolChoice.Mode == llms.ToolChoiceTool || applied.ToolChoice.Mode == llms.ToolChoiceRequired) {
		p.forced400s++
		return nil, &llms.APIError{
			StatusCode: 400,
			Message:    `tool_choice "required" or a named function is not supported by this model`,
		}
	}

	last := msgs[len(msgs)-1]
	if strings.Contains(last.Content, "Call only the "+submitFindings+" tool now.") {
		p.autoForcedCalls++
		p.sawToolCounts = append(p.sawToolCounts, len(applied.Tools))
		p.sawDirectives = append(p.sawDirectives, last.Content)
		if p.wrongToolOnForced && !p.sentWrongTool {
			p.sentWrongTool = true
			return &llms.Response{ToolCalls: []llms.ToolCall{{
				ID: "wrong-read",
				Function: &llms.FunctionCall{
					Name:      "read_file",
					Arguments: `{"path":"auth.ts"}`,
				},
			}}}, nil
		}
		return &llms.Response{ToolCalls: []llms.ToolCall{{
			ID: "forced-sub",
			Function: &llms.FunctionCall{
				Name:      submitFindings,
				Arguments: `{"findings":[{"file":"auth.ts","line":10,"severity":"error","category":"correctness","title":"TOCTOU race","rationale":"non-atomic check and update","confidence":0.9}]}`,
			},
		}}}, nil
	}

	if strings.Contains(last.Content, "Call only the "+submitGrades+" tool now.") {
		p.autoForcedCalls++
		return &llms.Response{ToolCalls: []llms.ToolCall{{
			ID: "grade-1",
			Function: &llms.FunctionCall{
				Name:      submitGrades,
				Arguments: `{"grades":[{"number":1,"evidence":"proven","impact":"high","reason":"verified race"}]}`,
			},
		}}}, nil
	}

	// Normal investigation turn: read_file so the peer hits maxTurns and enters forceSubmission.
	return &llms.Response{ToolCalls: []llms.ToolCall{{
		ID: "read-1",
		Function: &llms.FunctionCall{
			Name:      "read_file",
			Arguments: `{"path":"auth.ts"}`,
		},
	}}}, nil
}

func TestSwarmForceSubmissionRecoversWhenForcedToolChoiceIsUnsupported(t *testing.T) {
	// Mutation: remove forced tool_choice downgrade in generateAdapting and both
	// peers fail forceSubmission with HTTP 400, dropping all findings.
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Config.Review.Deep.MaxTurns = 1
	e.Deep = true
	e.SwarmPeers = 2
	e.RepoRoot = appRepo(t)

	provider := &noForcedToolChoiceProvider{}
	client := llm.NewClientForTest(provider, config.ModelSpec{Provider: "llamacpp", Model: "salamander-dsv41"})
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "You are a code reviewer."},
		{Role: llms.RoleUser, Content: "Review auth.ts and setup.ts"},
	}
	batch := bundle.Batch{
		Entries: []bundle.Entry{
			{File: &diff.File{Path: "auth.ts"}},
			{File: &diff.File{Path: "setup.ts"}},
		},
	}

	res, outcome := e.swarmReviewBatch(context.Background(), client, msgs, batch, []string{"correctness"})
	if !outcome.reviewed || outcome.degraded {
		t.Fatalf("outcome = %+v, want reviewed=true degraded=false", outcome)
	}
	if len(res.Findings) != 2 {
		t.Fatalf("findings = %d, want 2 recovered from both peers (%+v)", len(res.Findings), res.Findings)
	}
	if !client.ForcedToolChoiceUnsupported() {
		t.Fatal("client did not remember forcedToolChoiceUnsupported")
	}
	if provider.autoForcedCalls != 2 {
		t.Fatalf("autoForcedCalls = %d, want 2", provider.autoForcedCalls)
	}
	for i, n := range provider.sawToolCounts {
		if n < 5 {
			t.Errorf("peer %d downgraded forced submission dropped tools (got %d), breaking KV prefix cache", i+1, n)
		}
	}
}

func TestForceSubmissionRecoversFromWrongToolCallUnderAuto(t *testing.T) {
	// Mutation: answer a non-submit_findings tool call with prose instead of
	// RoleTool replies and OpenAI-compatible servers reject the follow-up turn
	// or forceSubmission drops the peer's findings.
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Config.Review.Deep.MaxTurns = 1
	e.Deep = true
	e.SwarmPeers = 1
	e.RepoRoot = appRepo(t)

	provider := &noForcedToolChoiceProvider{wrongToolOnForced: true}
	client := llm.NewClientForTest(provider, config.ModelSpec{Provider: "llamacpp", Model: "salamander-dsv41"})
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "You are a code reviewer."},
		{Role: llms.RoleUser, Content: "Review auth.ts"},
	}
	batch := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "auth.ts"}}}}

	res, outcome := e.swarmReviewBatch(context.Background(), client, msgs, batch, []string{"correctness"})
	if !outcome.reviewed || outcome.degraded {
		t.Fatalf("outcome = %+v, want reviewed=true degraded=false", outcome)
	}
	if len(res.Findings) != 1 || res.Findings[0].Title != "TOCTOU race" {
		t.Fatalf("findings = %+v, want recovered TOCTOU race", res.Findings)
	}
	if provider.autoForcedCalls != 2 {
		t.Fatalf("autoForcedCalls = %d, want 2 (wrong tool call then submit_findings)", provider.autoForcedCalls)
	}
}

func TestDeepCritiqueRecoversWhenForcedToolChoiceIsUnsupported(t *testing.T) {
	// Mutation: stop adapting forced tool_choice on submit_grades and critique
	// aborts with HTTP 400 when a model rejects named tool_choice.
	provider := &noForcedToolChoiceProvider{}
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Roles.Review = llm.NewClientForTest(provider, config.ModelSpec{Provider: "llamacpp", Model: "salamander-dsv41"})
	e.Deep = true

	conf := 0.9
	findings := []Finding{{
		Path:       "auth.ts",
		Line:       10,
		Severity:   "error",
		Category:   "correctness",
		Title:      "TOCTOU race",
		Rationale:  "non-atomic check and update",
		Confidence: &conf,
	}}
	kept, _, status := e.deepCritiqueChunk(context.Background(), findings, nil, nil, "")
	if status != nil {
		t.Fatalf("critique degraded: %+v", status)
	}
	if len(kept) != 1 || kept[0].Title != "TOCTOU race" {
		t.Fatalf("kept = %+v, want 1 proven finding", kept)
	}
	if provider.forced400s != 1 || provider.autoForcedCalls != 1 {
		t.Fatalf("forced400s=%d autoForcedCalls=%d, want 1 and 1", provider.forced400s, provider.autoForcedCalls)
	}
}

type flakyRetryProvider struct {
	llms.LLM
	mu              sync.Mutex
	mode            string // "empty_error_forced", "flaky_peer", "flaky_critique"
	peerAttempts    map[string]int
	forcedCalls     int
	critiqueCalls   int
	sawReasoningOff bool
}

func (p *flakyRetryProvider) Model() string { return "flaky-model" }

func (p *flakyRetryProvider) GenerateContent(_ context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	applied := llms.ApplyOptions(opts...)
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.mode == "flaky_critique" {
		p.critiqueCalls++
		if p.critiqueCalls == 1 {
			return nil, errors.New("upstream 502 bad gateway")
		}
		return &llms.Response{ToolCalls: []llms.ToolCall{{
			ID: "grade-1",
			Function: &llms.FunctionCall{
				Name:      submitGrades,
				Arguments: `{"grades":[{"number":1,"evidence":"proven","impact":"high","reason":"confirmed"}]}`,
			},
		}}}, nil
	}

	if p.mode == "empty_error_forced" {
		if applied.ToolChoice != nil && applied.ToolChoice.Mode == llms.ToolChoiceTool {
			p.forcedCalls++
			if p.forcedCalls == 1 {
				return &llms.Response{FinishReason: llms.FinishReason("error")}, nil
			}
			if applied.Reasoning != nil && applied.Reasoning.Enabled != nil && !*applied.Reasoning.Enabled {
				p.sawReasoningOff = true
			}
			return &llms.Response{ToolCalls: []llms.ToolCall{{
				ID: "sub-1",
				Function: &llms.FunctionCall{
					Name:      submitFindings,
					Arguments: `{"findings":[{"file":"auth.ts","line":10,"severity":"error","category":"correctness","title":"Null deref","rationale":"unchecked user lookup","confidence":0.9}]}`,
				},
			}}}, nil
		}
		return &llms.Response{ToolCalls: []llms.ToolCall{{
			ID: "read-1",
			Function: &llms.FunctionCall{
				Name:      "read_file",
				Arguments: `{"path":"auth.ts"}`,
			},
		}}}, nil
	}

	// flaky_peer: fail peer-1 on its first attempt, succeed on retry.
	peer := "peer-1"
	if len(msgs) > 0 && strings.Contains(msgs[0].Content, "You are peer-2") {
		peer = "peer-2"
	}
	if p.peerAttempts == nil {
		p.peerAttempts = map[string]int{}
	}
	p.peerAttempts[peer]++
	if peer == "peer-1" && p.peerAttempts[peer] == 1 {
		return nil, errors.New("upstream 503 service unavailable")
	}
	return &llms.Response{ToolCalls: []llms.ToolCall{{
		ID: "sub-" + peer,
		Function: &llms.FunctionCall{
			Name:      submitFindings,
			Arguments: fmt.Sprintf(`{"findings":[{"file":"auth.ts","line":10,"severity":"error","category":"correctness","title":"Bug from %s","rationale":"verified","confidence":0.9}]}`, peer),
		},
	}}}, nil
}

func TestForceSubmissionStepsDownOnEmptyProviderError(t *testing.T) {
	// Mutation: treat finish_reason="error" with 0 bytes as prose instead of
	// stepping down the reasoning ladder and forceSubmission fails on the first rung.
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Config.Review.Deep.MaxTurns = 1
	e.Config.Review.Deep.Reasoning = config.ReasoningLow
	e.Deep = true
	e.SwarmPeers = 1
	e.RepoRoot = appRepo(t)

	provider := &flakyRetryProvider{mode: "empty_error_forced"}
	client := llm.NewClientForTest(provider, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "inkling-2-mini"})
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "You are a code reviewer."},
		{Role: llms.RoleUser, Content: "Review auth.ts"},
	}
	batch := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "auth.ts"}}}}

	res, outcome := e.swarmReviewBatch(context.Background(), client, msgs, batch, []string{"correctness"})
	if !outcome.reviewed || outcome.degraded {
		t.Fatalf("outcome = %+v, want reviewed=true degraded=false", outcome)
	}
	if len(res.Findings) != 1 || res.Findings[0].Title != "Null deref" {
		t.Fatalf("findings = %+v, want recovered Null deref", res.Findings)
	}
	if provider.forcedCalls != 2 || !provider.sawReasoningOff {
		t.Fatalf("forcedCalls=%d sawReasoningOff=%v, want 2 and true", provider.forcedCalls, provider.sawReasoningOff)
	}
}

func TestSwarmReviewBatchRetriesFailedPeerBeforeDegrading(t *testing.T) {
	// Mutation: remove automatic peer retry in swarmReviewBatch and peer-1's
	// transient 503 leaves the batch degraded with only peer-2's finding.
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Config.Review.Deep.MaxTurns = 2
	e.Deep = true
	e.SwarmPeers = 2
	e.RepoRoot = appRepo(t)

	provider := &flakyRetryProvider{mode: "flaky_peer"}
	client := llm.NewClientForTest(provider, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "flaky"})
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "You are a code reviewer."},
		{Role: llms.RoleUser, Content: "Review auth.ts and setup.ts"},
	}
	batch := bundle.Batch{
		Entries: []bundle.Entry{
			{File: &diff.File{Path: "auth.ts"}},
			{File: &diff.File{Path: "setup.ts"}},
		},
	}

	res, outcome := e.swarmReviewBatch(context.Background(), client, msgs, batch, []string{"correctness"})
	if !outcome.reviewed || outcome.degraded {
		t.Fatalf("outcome = %+v, want reviewed=true degraded=false after peer retry", outcome)
	}
	if len(res.Findings) != 2 {
		t.Fatalf("findings = %d, want 2 after peer-1 retry (%+v)", len(res.Findings), res.Findings)
	}
	if provider.peerAttempts["peer-1"] != 2 || provider.peerAttempts["peer-2"] != 1 {
		t.Fatalf("peer attempts = %+v, want peer-1=2 peer-2=1", provider.peerAttempts)
	}
}

func TestDeepReviewBatchRetriesFailedAgentBeforeDegrading(t *testing.T) {
	// Mutation: remove automatic agent retry in deepReviewBatch and a transient
	// failure on the security agent leaves the review degraded and incomplete.
	fs := confident(twoFindings(), 0.9)
	var secCalls atomic.Int32
	base := &deepLLM{
		general: []llms.Response{submit(t, fs[:1])},
		grades:  gradeAll(t, "proven", "proven"),
	}
	flaky := &flakyDeepSecurityLLM{inner: base, secCalls: &secCalls, secResp: submit(t, fs[1:])}
	e, _ := deepEngine(t, base, appRepo(t))
	e.Roles.Review = llm.NewClientForTest(flaky, e.Config.Models.Default)
	report, err := e.Review(context.Background(), vcs.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.PipelineComplete() || len(report.FailedStages()) != 0 {
		t.Fatalf("review stayed degraded after transient security failure: failed=%v", report.FailedStages())
	}
	if len(report.Findings) != 2 {
		t.Fatalf("findings = %d, want 2 after security agent retry", len(report.Findings))
	}
	if got := secCalls.Load(); got != 2 {
		t.Fatalf("security agent attempts = %d, want 2", got)
	}
}

type flakyDeepSecurityLLM struct {
	llms.LLM
	inner    *deepLLM
	secCalls *atomic.Int32
	secResp  llms.Response
}

func (f *flakyDeepSecurityLLM) Model() string { return f.inner.Model() }

func (f *flakyDeepSecurityLLM) GenerateContent(ctx context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	applied := llms.ApplyOptions(opts...)
	isGrade := false
	for _, tool := range applied.Tools {
		if tool.Function != nil && tool.Function.Name == submitGrades {
			isGrade = true
			break
		}
	}
	if !isGrade && len(msgs) > 0 && (strings.Contains(msgs[0].Content, "## Your focus: security") || strings.Contains(msgs[0].Content, "## What to look for")) {
		if f.secCalls.Add(1) == 1 {
			return nil, errors.New("upstream 503 transient")
		}
		resp := f.secResp
		return &resp, nil
	}
	return f.inner.GenerateContent(ctx, msgs, opts...)
}

func TestDeepCritiqueRetriesTransientFailureBeforeDegrading(t *testing.T) {
	// Mutation: only retry critique on DeadlineExceeded and a transient 502
	// leaves critique degraded with ungraded findings.
	provider := &flakyRetryProvider{mode: "flaky_critique"}
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Roles.Review = llm.NewClientForTest(provider, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "flaky"})
	e.Deep = true

	conf := 0.9
	findings := []Finding{{
		Path:       "auth.ts",
		Line:       10,
		Severity:   "error",
		Category:   "correctness",
		Title:      "Null deref",
		Rationale:  "unchecked lookup",
		Confidence: &conf,
	}}
	kept, _, status := e.deepCritiqueChunk(context.Background(), findings, nil, nil, "")
	if status != nil {
		t.Fatalf("critique stayed degraded after transient 502: %+v", status)
	}
	if len(kept) != 1 || kept[0].Title != "Null deref" {
		t.Fatalf("kept = %+v, want 1 proven finding", kept)
	}
	if provider.critiqueCalls != 2 {
		t.Fatalf("critiqueCalls = %d, want 2", provider.critiqueCalls)
	}
}

func TestDeepCritiqueUsesValidatorModelWhenConfigured(t *testing.T) {
	// Mutation: hardwire deepCritiqueChunk to e.Roles.Review and the configured
	// validator client is never called.
	reviewMock := &deepLLM{grades: gradeAll(t, "unsupported")}
	validateMock := &deepLLM{grades: gradeAll(t, "proven")}

	e, _ := deepEngine(t, reviewMock, appRepo(t))
	e.Config.Review.Deep.Reasoning = config.ReasoningOff
	e.Config.Models.Validate = &config.ModelSpec{
		Provider:  llm.ProviderOpenRouter,
		Model:     "strong-validator",
		Reasoning: config.ReasoningMedium,
	}
	e.Roles.Validate = llm.NewClientForTest(validateMock, *e.Config.Models.Validate)

	fs := []Finding{finding("real defect", "error", 0.9)}
	kept, _, failed := e.deepCritique(context.Background(), fs, nil)
	if failed != nil {
		t.Fatalf("unexpected critique failure: %+v", failed)
	}
	if len(kept) != 1 || kept[0].Title != "real defect" {
		t.Fatalf("kept = %v, want [real defect] from validator model", keptTitles(kept))
	}
	if reviewMock.critiqued != 0 {
		t.Errorf("reviewMock.critiqued = %d, want 0 (validator should handle critique)", reviewMock.critiqued)
	}
	if validateMock.critiqued != 1 {
		t.Errorf("validateMock.critiqued = %d, want 1", validateMock.critiqued)
	}
	if len(validateMock.critiqueOff) != 1 || validateMock.critiqueOff[0] {
		t.Errorf("validateMock.critiqueOff = %v, want [false] for medium validator reasoning", validateMock.critiqueOff)
	}
}

type pairedOverseerMock struct {
	llms.LLM
	mu               sync.Mutex
	calls            int
	failFirst        bool
	sawOverseerRole  bool
	submittedFinding Finding
}

func (m *pairedOverseerMock) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if len(msgs) > 0 && strings.Contains(msgs[0].Content, "## Board Overseer Role") {
		m.sawOverseerRole = true
	}
	if m.failFirst && m.calls == 1 {
		return nil, errors.New("upstream 502 overseer transient")
	}
	if m.calls == 1 || (m.failFirst && m.calls == 2) {
		return &llms.Response{
			ToolCalls: []llms.ToolCall{
				{ID: "ov-wait", Function: &llms.FunctionCall{Name: swarmToolWait, Arguments: `{"timeout":1}`}},
				{ID: "ov-verify", Function: &llms.FunctionCall{Name: swarmToolPost, Arguments: `{"kind":"verify","claim_id":1,"path":"app.go","line":4,"content":"Confirmed in code by overseer."}`}},
			},
		}, nil
	}
	raw, _ := json.Marshal(Result{Findings: []Finding{m.submittedFinding}})
	return &llms.Response{
		ToolCalls: []llms.ToolCall{{
			ID:       "ov-submit",
			Function: &llms.FunctionCall{Name: submitFindings, Arguments: string(raw)},
		}},
	}, nil
}

type workerClaimMock struct {
	llms.LLM
	mu      sync.Mutex
	turns   map[string]int
	finding Finding
}

func (m *workerClaimMock) GenerateContent(_ context.Context, msgs []llms.Message, _ ...llms.CallOption) (*llms.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.turns == nil {
		m.turns = map[string]int{}
	}
	sys := ""
	if len(msgs) > 0 {
		sys = msgs[0].Content
	}
	peer := "peer-1"
	if strings.Contains(sys, "You are peer-2") {
		peer = "peer-2"
	}
	m.turns[peer]++
	if m.turns[peer] == 1 && peer == "peer-1" {
		return &llms.Response{
			ToolCalls: []llms.ToolCall{{
				ID:       "w1-claim",
				Function: &llms.FunctionCall{Name: swarmToolPost, Arguments: `{"kind":"claim","path":"app.go","line":4,"content":"Candidate defect at app.go:4"}`},
			}},
		}, nil
	}
	var fs []Finding
	if peer == "peer-1" {
		fs = []Finding{m.finding}
	}
	raw, _ := json.Marshal(Result{Findings: fs})
	return &llms.Response{
		ToolCalls: []llms.ToolCall{{
			ID:       peer + "-submit",
			Function: &llms.FunctionCall{Name: submitFindings, Arguments: string(raw)},
		}},
	}, nil
}

func TestSwarmReviewBatchRunsPairedOverseerOnValidatorAndCorroborates(t *testing.T) {
	sharedFinding := finding("shared bug", "error", 0.85)
	workerMock := &workerClaimMock{finding: sharedFinding}
	overseerMock := &pairedOverseerMock{submittedFinding: sharedFinding}

	e, _ := deepEngine(t, &deepLLM{}, appRepo(t))
	e.SwarmPeers = 2
	e.swarmBoards = newSwarmBoardSet()
	e.Roles.Review = llm.NewClientForTest(workerMock, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "small-worker"})

	// Single-model swarm (models.validate unset, same spec) must not spawn an overseer.
	e.Roles.Validate = llm.NewClientForTest(workerMock, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "small-worker"})
	if got := e.swarmOverseerClient(); got != nil {
		t.Fatalf("single-model swarmOverseerClient() = %v, want nil", got)
	}

	// Explicit models.validate activates the paired overseer on the shared board.
	e.Config.Models.Validate = &config.ModelSpec{
		Provider:  llm.ProviderOpenRouter,
		Model:     "strong-overseer",
		Reasoning: config.ReasoningLow,
	}
	e.Roles.Validate = llm.NewClientForTest(overseerMock, *e.Config.Models.Validate)

	batch := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "base"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	res, out := e.swarmReviewBatch(context.Background(), e.Roles.Review, msgs, batch, []string{"correctness"})
	if !out.reviewed || out.degraded {
		t.Fatalf("outcome = %+v, want reviewed=true degraded=false", out)
	}
	if !overseerMock.sawOverseerRole {
		t.Error("overseer client did not receive the Board Overseer Role prompt")
	}
	var sawPeer, sawOverseer bool
	for _, f := range res.Findings {
		if slices.Contains(f.deepAgents, "peer-1") {
			sawPeer = true
		}
		if slices.Contains(f.deepAgents, swarmOverseerName) {
			sawOverseer = true
		}
	}
	if !sawPeer || !sawOverseer {
		t.Errorf("findings deepAgents missing peer-1 or overseer: %+v", res.Findings)
	}
	digest := e.swarmBoards.evidenceDigest(swarmCritiqueDigestChars)
	if !strings.Contains(digest, "[overseer VERIFY]") {
		t.Errorf("board evidenceDigest missing overseer verification: %q", digest)
	}
}

func TestSwarmReviewBatchRetriesFailedOverseerBeforeDegrading(t *testing.T) {
	sharedFinding := finding("shared bug", "error", 0.85)
	workerMock := &workerClaimMock{finding: sharedFinding}
	overseerMock := &pairedOverseerMock{failFirst: true, submittedFinding: sharedFinding}

	e, _ := deepEngine(t, &deepLLM{}, appRepo(t))
	e.SwarmPeers = 2
	e.swarmBoards = newSwarmBoardSet()
	e.Roles.Review = llm.NewClientForTest(workerMock, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "small-worker"})
	e.Config.Models.Validate = &config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "strong-overseer"}
	e.Roles.Validate = llm.NewClientForTest(overseerMock, *e.Config.Models.Validate)

	batch := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "base"},
		{Role: llms.RoleUser, Content: "diff"},
	}
	_, out := e.swarmReviewBatch(context.Background(), e.Roles.Review, msgs, batch, []string{"correctness"})
	if !out.reviewed || out.degraded {
		t.Fatalf("outcome = %+v, want overseer retry to succeed without degrading", out)
	}
	if overseerMock.calls < 3 {
		t.Errorf("overseer calls = %d, want >= 3 (initial failure + retry turns)", overseerMock.calls)
	}
}

func TestSwarmBoardLivePushDeliversSubstantiveUpdatesAndIgnoresPlans(t *testing.T) {
	// Mutation: include plan messages or reader's own posts in readUnreadSubstantive,
	// or forget to advance the reader cursor, and peers either receive plan noise
	// or duplicate inline updates on every subsequent tool turn.
	board := newSwarmBoard()
	board.addPeers(2)

	// Silence proof (Rule 10): empty board, plan-only posts, and self-posts
	// return nothing so tool responses stay uncluttered.
	if got := board.readUnreadSubstantive("peer-2", swarmLivePushMaxChars); got != "" {
		t.Fatalf("empty board push = %q, want empty", got)
	}
	if _, err := board.post("peer-1", swarmPostInput{Kind: SwarmKindPlan, Content: "inspecting auth.ts"}); err != nil {
		t.Fatalf("post plan: %v", err)
	}
	if got := board.readUnreadSubstantive("peer-2", swarmLivePushMaxChars); got != "" {
		t.Fatalf("plan-only board push = %q, want empty", got)
	}
	if _, err := board.post("peer-2", swarmPostInput{Kind: SwarmKindClaim, Path: "auth.ts", Line: 10, Content: "self claim"}); err != nil {
		t.Fatalf("post self claim: %v", err)
	}
	if got := board.readUnreadSubstantive("peer-2", swarmLivePushMaxChars); got != "" {
		t.Fatalf("self-only board push = %q, want empty", got)
	}

	// Substantive claim from peer-1 surfaces once for peer-2, then cursor advances.
	claim, err := board.post("peer-1", swarmPostInput{
		Kind:    SwarmKindClaim,
		Path:    "auth.ts",
		Line:    42,
		Content: "missing constant-time comparison on backup token",
	})
	if err != nil {
		t.Fatalf("post claim: %v", err)
	}
	push := board.readUnreadSubstantive("peer-2", swarmLivePushMaxChars)
	if !strings.Contains(push, "[Live board update]") || !strings.Contains(push, fmt.Sprintf("#%d", claim.ID)) || !strings.Contains(push, "auth.ts:42") {
		t.Fatalf("live push missing substantive claim: %q", push)
	}
	if strings.Contains(push, "inspecting auth.ts") {
		t.Fatalf("live push leaked plan noise: %q", push)
	}
	if repeat := board.readUnreadSubstantive("peer-2", swarmLivePushMaxChars); repeat != "" {
		t.Fatalf("second live push repeated already-delivered claim: %q", repeat)
	}

	// Overflow messages excluded by maxChars must stay unread for the next push.
	c1, _ := board.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "a.go", Line: 10, Content: strings.Repeat("alpha ", 20)})
	c2, _ := board.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "b.go", Line: 20, Content: strings.Repeat("beta ", 20)})
	first := board.readUnreadSubstantive("peer-2", 180)
	if !strings.Contains(first, fmt.Sprintf("#%d", c1.ID)) || strings.Contains(first, fmt.Sprintf("#%d", c2.ID)) {
		t.Fatalf("capped first push should deliver #%d only, got: %q", c1.ID, first)
	}
	second := board.readUnreadSubstantive("peer-2", swarmLivePushMaxChars)
	secondBody, _, _ := strings.Cut(second, "\n\n[Claims ledger]")
	if !strings.Contains(secondBody, fmt.Sprintf("#%d", c2.ID)) || strings.Contains(secondBody, fmt.Sprintf("#%d", c1.ID)) {
		t.Fatalf("second push should deliver deferred #%d only, got: %q", c2.ID, secondBody)
	}
}

func TestSwarmApplyBoardCorroborationCreditsIndependentVerifiersOnly(t *testing.T) {
	// Mutation: skip applyBoardCorroboration, accept self-verifications, or ignore
	// worker refutations, and either proven verified findings lose multi-peer credit
	// or refuted/unrelated claims inflate corroboration.
	board := newSwarmBoard()
	cVerified, err := board.post("peer-1", swarmPostInput{
		Kind: SwarmKindClaim, Path: "pkg/auth.go", Line: 50, Content: "race on token reuse",
	})
	if err != nil {
		t.Fatalf("post verified claim: %v", err)
	}
	// Self-verify must not count; independent peer-2 and overseer verifications must.
	for _, who := range []string{"peer-1", "peer-2", "peer-3", swarmOverseerName} {
		for _, f := range []string{"pkg/auth.go", "pkg/cache.go"} {
			board.noteRead(who, f)
		}
	}
	_, _ = board.post("peer-1", swarmPostInput{Kind: SwarmKindVerify, ClaimID: cVerified.ID, Content: "self"})
	_, _ = board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: cVerified.ID, Content: "confirmed at line 52"})
	_, _ = board.post(swarmOverseerName, swarmPostInput{Kind: SwarmKindVerify, ClaimID: cVerified.ID, Content: "confirmed"})

	cRefuted, err := board.post("peer-1", swarmPostInput{
		Kind: SwarmKindClaim, Path: "pkg/cache.go", Line: 20, Content: "false alarm",
	})
	if err != nil {
		t.Fatalf("post refuted claim: %v", err)
	}
	_, _ = board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: cRefuted.ID, Content: "looked real"})
	_, _ = board.post("peer-3", swarmPostInput{Kind: SwarmKindRefute, ClaimID: cRefuted.ID, Content: "guarded on line 18"})

	cLineless, err := board.post("peer-1", swarmPostInput{
		Kind: SwarmKindClaim, Path: "pkg/auth.go", Line: 0, Content: "unanchored claim",
	})
	if err != nil {
		t.Fatalf("post lineless claim: %v", err)
	}
	_, _ = board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: cLineless.ID, Content: "vague verify"})

	findings := []Finding{
		{Path: "pkg/auth.go", Line: 55, Title: "race", deepAgents: []string{"peer-1"}},
		{Path: "pkg/cache.go", Line: 20, Title: "refuted", deepAgents: []string{"peer-1"}},
		{Path: "pkg/auth.go", Line: 200, Title: "distant line", deepAgents: []string{"peer-1"}},
	}
	applyBoardCorroboration(findings, board)

	if !slices.Contains(findings[0].deepAgents, "peer-2") || !slices.Contains(findings[0].deepAgents, swarmOverseerName) {
		t.Fatalf("verified finding deepAgents = %v, want peer-1, peer-2, overseer", findings[0].deepAgents)
	}
	if got := corroborationsOf(findings[0]); got != 3 {
		t.Fatalf("corroborationsOf(verified) = %d, want 3 (self-verify excluded)", got)
	}
	if len(findings[1].deepAgents) != 1 {
		t.Fatalf("refuted claim without overseer verify inflated deepAgents: %v", findings[1].deepAgents)
	}
	if len(findings[2].deepAgents) != 1 {
		t.Fatalf("distant line finding inflated deepAgents: %v", findings[2].deepAgents)
	}
}

type hetPeerMock struct {
	llms.LLM
	mu          sync.Mutex
	modelName   string
	calls       int
	seenSystems []string
	seenMaxToks []int
}

func (m *hetPeerMock) Model() string { return m.modelName }

func (m *hetPeerMock) GenerateContent(_ context.Context, msgs []llms.Message, opts ...llms.CallOption) (*llms.Response, error) {
	applied := llms.ApplyOptions(opts...)
	m.mu.Lock()
	m.calls++
	if len(msgs) > 0 && msgs[0].Role == llms.RoleSystem {
		m.seenSystems = append(m.seenSystems, msgs[0].Content)
	}
	if applied.MaxTokens != nil {
		m.seenMaxToks = append(m.seenMaxToks, *applied.MaxTokens)
	} else {
		m.seenMaxToks = append(m.seenMaxToks, 0)
	}
	m.mu.Unlock()

	f := finding("bug from "+m.modelName, "error", 0.9)
	f.Path = "app.go"
	f.Line = 10
	raw, _ := json.Marshal(Result{Findings: []Finding{f}})
	return &llms.Response{
		ToolCalls: []llms.ToolCall{{
			ID:       m.modelName + "-submit",
			Function: &llms.FunctionCall{Name: submitFindings, Arguments: string(raw)},
		}},
	}, nil
}

func TestSwarmReviewBatchWithRoutesHeterogeneousEnsembleOntoOneBoard(t *testing.T) {
	// Mutation: ignore extra ensemble clients or drop per-peer Source/lens/turn-cap
	// in swarmReviewBatchWith, and heterogeneous models fail to fan out round-robin
	// across peer-1..peer-4 on one shared board.
	m1 := &hetPeerMock{modelName: "model-alpha"}
	m2 := &hetPeerMock{modelName: "model-beta"}
	m3 := &hetPeerMock{modelName: "model-gamma"}

	c1 := llm.NewClientForTest(m1, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "model-alpha"})
	c2 := llm.NewClientForTest(m2, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "model-beta"})
	c3 := llm.NewClientForTest(m3, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "model-gamma"})

	e, _ := deepEngine(t, &deepLLM{}, appRepo(t))
	e.SwarmPeers = 4
	e.swarmBoards = newSwarmBoardSet()

	batch := bundle.Batch{Entries: []bundle.Entry{
		{File: &diff.File{Path: "app.go"}},
		{File: &diff.File{Path: "auth.go"}},
		{File: &diff.File{Path: "cache.go"}},
		{File: &diff.File{Path: "worker.go"}},
	}}
	msgs := []llms.Message{
		{Role: llms.RoleSystem, Content: "base"},
		{Role: llms.RoleUser, Content: "diff"},
	}

	res, out := e.swarmReviewBatchWith(context.Background(), []*llm.Client{c1, c2, c3}, msgs, batch, []string{"correctness"})
	if !out.reviewed || out.degraded {
		t.Fatalf("outcome = %+v, want reviewed=true degraded=false", out)
	}
	// 4 peers round-robin over 3 models: c1 gets peer-1 & peer-4, c2 gets peer-2, c3 gets peer-3.
	if m1.calls != 2 || m2.calls != 1 || m3.calls != 1 {
		t.Fatalf("model calls = (m1=%d, m2=%d, m3=%d), want (2, 1, 1)", m1.calls, m2.calls, m3.calls)
	}
	sources := map[string]int{}
	for _, f := range res.Findings {
		sources[f.Source]++
	}
	if sources["openrouter/model-alpha"] != 2 || sources["openrouter/model-beta"] != 1 || sources["openrouter/model-gamma"] != 1 {
		t.Fatalf("finding sources = %v, want alpha=2 beta=1 gamma=1", sources)
	}
	// Verify distinct specialist lenses and default deepTurnMaxTokens cap.
	allSys := strings.Join(append(append(m1.seenSystems, m2.seenSystems...), m3.seenSystems...), "\n")
	for _, lens := range []string{"Correctness & Cross-File Contracts", "Security, Auth & Trust Boundaries", "Concurrency, State & Resource Lifecycle", "Edge Cases & Adversarial Board Verifier"} {
		if !strings.Contains(allSys, lens) {
			t.Errorf("missing specialist lens %q across peer system prompts", lens)
		}
	}
	for _, tok := range append(append(m1.seenMaxToks, m2.seenMaxToks...), m3.seenMaxToks...) {
		if tok != deepTurnMaxTokens {
			t.Errorf("normal swarm turn max_tokens = %d, want %d", tok, deepTurnMaxTokens)
		}
	}
}

func TestReviewWithRoutesSwarmEnsembleOntoSingleSharedBoard(t *testing.T) {
	// Mutation: remove the isSwarmMode() && len(clients) > 1 fast-path in
	// reviewWith, and each ensemble model spawns a separate 4-peer swarm
	// (12 total peer calls instead of 4 shared-board peer calls).
	m1 := &hetPeerMock{modelName: "primary"}
	m2 := &hetPeerMock{modelName: "extra-1"}
	m3 := &hetPeerMock{modelName: "extra-2"}

	c1 := llm.NewClientForTest(m1, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "primary"})
	c2 := llm.NewClientForTest(m2, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "extra-1"})
	c3 := llm.NewClientForTest(m3, config.ModelSpec{Provider: llm.ProviderOpenRouter, Model: "extra-2"})

	e, _ := deepEngine(t, &deepLLM{}, appRepo(t))
	e.SwarmPeers = 4
	e.swarmBoards = newSwarmBoardSet()

	batch := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}
	findings, _, err := e.reviewWith(context.Background(), reviewers{primary: c1, extra: []*llm.Client{c2, c3}}, "", batch)
	if err != nil {
		t.Fatalf("reviewWith: %v", err)
	}
	if total := m1.calls + m2.calls + m3.calls; total != 4 {
		t.Fatalf("total peer calls = %d (m1=%d m2=%d m3=%d), want 4 (one shared swarm, not 3 separate swarms)",
			total, m1.calls, m2.calls, m3.calls)
	}
	if len(findings) != 4 {
		t.Fatalf("findings = %d, want 4", len(findings))
	}
}

func TestSwarmBoardAcceptsBackToBackClaimsFromOnePeerTurn(t *testing.T) {
	// Mutation: reintroduce a per-author minimum gap between posts and the
	// second claim of a batched turn is rejected, which is exactly the turn
	// shape the peer prompt asks for.
	board := newSwarmBoard()
	for i, loc := range []struct {
		path string
		line int
	}{{"a.go", 3}, {"b.go", 9}, {"c.go", 27}} {
		if _, err := board.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: loc.path, Line: loc.line, Content: "defect"}); err != nil {
			t.Fatalf("claim %d in one turn rejected: %v", i+1, err)
		}
	}
	if got := len(board.verifiedClaims()); got != 0 {
		t.Fatalf("unverified claims reported as verified: %d", got)
	}
}

func TestSwarmBoardSetKeepsSameNamedPeersOfDifferentBatchesApart(t *testing.T) {
	// Mutation: hand every batch the same board (the old PR-wide board) and
	// batch B's peer-1 both spends batch A's post cap and has its verify of
	// batch A's claim discarded as self-verification.
	set := newSwarmBoardSet()
	a, b := set.open("a"), set.open("b")
	if a == b {
		t.Fatal("two batches received the same board")
	}
	claim, err := a.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "a.go", Line: 3, Content: "batch A defect"})
	if err != nil {
		t.Fatalf("post claim: %v", err)
	}
	for i := 0; i < swarmMaxPostsPerPeer; i++ {
		if _, err := a.post("peer-1", swarmPostInput{Content: "note"}); err != nil && i < swarmMaxPostsPerPeer-1 {
			t.Fatalf("batch A post %d: %v", i, err)
		}
	}
	if _, err := b.post("peer-1", swarmPostInput{Kind: SwarmKindNote, Content: "first post in batch B"}); err != nil {
		t.Fatalf("batch B peer-1 inherited batch A's post cap: %v", err)
	}
	if got := b.unreadCountFromOthers("peer-2"); got != 1 {
		t.Fatalf("batch B peer-2 unread = %d, want 1 (own batch only)", got)
	}
	if got := a.unreadCountFromOthers("peer-2"); got != swarmMaxPostsPerPeer {
		t.Fatalf("batch A peer-2 unread = %d, want %d: batch B's post leaked in", got, swarmMaxPostsPerPeer)
	}
	a.noteRead("peer-2", "a.go")
	if _, err := a.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim.ID, Content: "confirmed in batch A"}); err != nil {
		t.Fatalf("post verify: %v", err)
	}
	if got := len(a.verifiedClaims()); got != 1 {
		t.Fatalf("verified claims in batch A = %d, want 1", got)
	}
	if got := len(b.verifiedClaims()); got != 0 {
		t.Fatalf("batch B inherited batch A's verification: %d", got)
	}
}

func TestSwarmBoardSetDigestLabelsEachBatchBoard(t *testing.T) {
	// Silence proof (Rule 10): no boards and an all-empty board both digest to
	// the empty string, so critique is not handed a header over nothing.
	if got := newSwarmBoardSet().evidenceDigest(swarmCritiqueDigestChars); got != "" {
		t.Fatalf("empty set digest = %q, want empty", got)
	}
	set := newSwarmBoardSet()
	set.open("empty")
	if got := set.evidenceDigest(swarmCritiqueDigestChars); got != "" {
		t.Fatalf("one empty board digest = %q, want empty", got)
	}
	a, b := set.open("zz-second"), set.open("aa-first")
	_, _ = a.post("peer-1", swarmPostInput{Kind: SwarmKindNote, Path: "a.go", Line: 1, Content: "alpha fact"})
	_, _ = b.post("peer-1", swarmPostInput{Kind: SwarmKindNote, Path: "b.go", Line: 2, Content: "beta fact"})
	got := set.evidenceDigest(swarmCritiqueDigestChars)
	if !strings.Contains(got, "[Board for aa-first]") || !strings.Contains(got, "[Board for zz-second]") ||
		!strings.Contains(got, "alpha fact") || !strings.Contains(got, "beta fact") {
		t.Fatalf("digest does not carry both labelled batches: %q", got)
	}
	if strings.Index(got, "aa-first") > strings.Index(got, "zz-second") {
		t.Fatalf("digest order follows registration, not the batch label: %q", got)
	}
}

func TestSwarmBoardIgnoresVerdictsFromPeersWhoNeverReadTheClaimedFile(t *testing.T) {
	// Mutation: drop the reads check in claimStatesLocked and a peer that only
	// read the board text corroborates a claim, which is the parroting the
	// swarm prompt forbids and the cause of homogeneous swarms clearing the
	// two-agent bar on shared mistakes.
	board := newSwarmBoard()
	claim, _ := board.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "auth.go", Line: 10, Content: "race"})
	verify, _ := board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim.ID, Content: "looks right"})

	if note := board.claimTargetNote(verify); !strings.Contains(note, "does not count until you read auth.go") {
		t.Fatalf("unread verify note = %q, want an instruction to read the file", note)
	}
	if got := board.verifiedClaims(); len(got) != 0 {
		t.Fatalf("unread verify corroborated the claim: %+v", got)
	}
	_, ledger := board.read("peer-1", false, 0)
	if !strings.Contains(ledger, "[OPEN]") || !strings.Contains(ledger, "unread=1 (peer-2)") {
		t.Fatalf("ledger = %q, want OPEN with the unread verdict named", ledger)
	}

	board.noteLookup("peer-2", "read_file", map[string]any{"path": "./auth.go"}, "    1 package auth\n")
	again, _ := board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim.ID, Content: "read it, confirmed"})
	if note := board.claimTargetNote(again); note != "" {
		t.Fatalf("backed verify still got a note: %q", note)
	}
	got := board.verifiedClaims()
	if len(got) != 1 || !slices.Equal(got[0].Verifiers, []string{"peer-2"}) {
		t.Fatalf("verified claims after reading = %+v, want peer-2 only", got)
	}
}

func TestSwarmBoardUnreadRefuteCannotSinkAVerifiedClaim(t *testing.T) {
	// Mutation: count refutes without the reads check and one hallucinated
	// refute from a peer that never opened the file erases a real claim's
	// corroboration.
	board := newSwarmBoard()
	claim, _ := board.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "auth.go", Line: 10, Content: "race"})
	board.noteRead("peer-2", "auth.go")
	_, _ = board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim.ID, Content: "confirmed"})
	_, _ = board.post("peer-3", swarmPostInput{Kind: SwarmKindRefute, ClaimID: claim.ID, Content: "no it is fine"})
	if got := board.verifiedClaims(); len(got) != 1 {
		t.Fatalf("unread refute sank the claim: %+v", got)
	}
	board.noteRead("peer-3", "auth.go")
	_, _ = board.post("peer-3", swarmPostInput{Kind: SwarmKindRefute, ClaimID: claim.ID, Content: "guarded at line 8"})
	if got := board.verifiedClaims(); len(got) != 0 {
		t.Fatalf("a refute from a peer who read the file did not drop the claim: %+v", got)
	}
}

func TestSwarmApplyBoardCorroborationCreditsOnlyTheNearestFindingPerSubmitter(t *testing.T) {
	// Mutation: credit every finding inside the line window and two different
	// defects four lines apart both inherit one claim's corroboration.
	board := newSwarmBoard()
	claim, _ := board.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "a.go", Line: 50, Content: "race"})
	board.noteRead("peer-2", "a.go")
	_, _ = board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim.ID, Content: "confirmed"})

	findings := []Finding{
		{Path: "a.go", Line: 54, Title: "other defect", deepAgents: []string{"peer-1"}},
		{Path: "a.go", Line: 51, Title: "the claimed defect", deepAgents: []string{"peer-1"}},
		{Path: "a.go", Line: 52, Title: "same defect, other submitter", deepAgents: []string{"peer-3"}},
	}
	applyBoardCorroboration(findings, board)
	if corroborationsOf(findings[0]) != 1 {
		t.Fatalf("farther same-submitter finding inherited corroboration: %v", findings[0].deepAgents)
	}
	if corroborationsOf(findings[1]) != 2 {
		t.Fatalf("nearest finding not credited: %v", findings[1].deepAgents)
	}
	if corroborationsOf(findings[2]) != 2 {
		t.Fatalf("another submitter's nearest finding not credited: %v", findings[2].deepAgents)
	}
	applyBoardCorroboration(nil, board)
}

func TestSwarmBoardPostTruncationKeepsValidUTF8(t *testing.T) {
	board := newSwarmBoard()
	board.maxMsgChars = 5
	msg, err := board.post("peer-1", swarmPostInput{Content: "aaaa世界"})
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(msg.Content) {
		t.Fatalf("truncated post is not valid UTF-8: %q", msg.Content)
	}
}

func TestSwarmNoteLookupCreditsOnlyLookupsThatShowedTheFile(t *testing.T) {
	// Mutation: record the read before the lookup resolves (the first version)
	// and a "no such file" or budget-spent answer satisfies the read gate for a
	// peer that never saw the code.
	cases := []struct {
		name, tool, result string
		args               map[string]any
		want               bool
	}{
		{"content", "read_file", "    1 package a\n", map[string]any{"path": "a.go"}, true},
		{"missing", "read_file", "no such file: a.go", map[string]any{"path": "a.go"}, false},
		{"budget", "read_file", "the lookup budget is spent: call submit_findings now", map[string]any{"path": "a.go"}, false},
		{"oversize", "read_file", "a.go is 900000 bytes, over the 262144 byte limit for reading; grep it instead", map[string]any{"path": "a.go"}, false},
		{"past the end", "read_file", "a.go has 40 lines", map[string]any{"path": "a.go"}, false},
		{"grep hit", "grep_repo", "a.go:12:func Race()", map[string]any{"pattern": "Race"}, true},
		{"grep empty", "grep_repo", "(no matches)", map[string]any{"pattern": "Race", "path_glob": "a.go"}, false},
		{"grep directory glob", "grep_repo", "(no matches)", map[string]any{"pattern": "x", "path_glob": "internal"}, false},
	}
	for _, c := range cases {
		board := newSwarmBoard()
		board.noteLookup("peer-2", c.tool, c.args, c.result)
		if got := board.reads["peer-2"]["a.go"]; got != c.want {
			t.Errorf("%s: read recorded = %t, want %t", c.name, got, c.want)
		}
	}
}

func TestSwarmApplyBoardCorroborationDoesNotDependOnClaimOrder(t *testing.T) {
	// Mutation: group findings by their live deepAgents again and the first
	// claim's credit splits peer-1's two findings into different groups, so
	// the second claim credits both of them.
	board := newSwarmBoard()
	c1, _ := board.post("peer-3", swarmPostInput{Kind: SwarmKindClaim, Path: "a.go", Line: 50, Content: "first"})
	c2, _ := board.post("peer-3", swarmPostInput{Kind: SwarmKindClaim, Path: "a.go", Line: 49, Content: "second"})
	board.noteRead("peer-2", "a.go")
	_, _ = board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: c1.ID, Content: "ok"})
	_, _ = board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: c2.ID, Content: "ok"})

	findings := []Finding{
		{Path: "a.go", Line: 50, Title: "near first", deepAgents: []string{"peer-1"}},
		{Path: "a.go", Line: 52, Title: "near second", deepAgents: []string{"peer-1"}},
	}
	applyBoardCorroboration(findings, board)
	if corroborationsOf(findings[0]) != 2 || corroborationsOf(findings[1]) != 1 {
		t.Fatalf("credits = %v and %v; want only the finding at 50 (nearest to both claims, at 50 and 49) credited",
			findings[0].deepAgents, findings[1].deepAgents)
	}
}

func TestSwarmBoardCountsAVerdictOnceItsAuthorReadsTheFileLater(t *testing.T) {
	// The note promises a verdict counts once the file is read, with no
	// repost; this pins that promise.
	board := newSwarmBoard()
	claim, _ := board.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "a.go", Line: 5, Content: "bug"})
	v, _ := board.post("peer-2", swarmPostInput{Kind: SwarmKindVerify, ClaimID: claim.ID, Content: "ok"})
	if note := board.claimTargetNote(v); !strings.Contains(note, "no need to post it again") {
		t.Fatalf("note = %q", note)
	}
	if got := board.verdictStats()["peer-2"]; got != (swarmVerdictStats{Unread: 1}) {
		t.Fatalf("stats before read = %+v", got)
	}
	board.noteRead("peer-2", "a.go")
	if len(board.verifiedClaims()) != 1 {
		t.Fatal("verdict did not count after the read")
	}
	if got := board.verdictStats()["peer-2"]; got != (swarmVerdictStats{Backed: 1}) {
		t.Fatalf("stats after read = %+v", got)
	}
}

func TestSwarmBoardSetDigestStaysInsideItsBudgetAndFavoursBusyBoards(t *testing.T) {
	set := newSwarmBoardSet()
	busy, quiet := set.open("busy"), set.open("quiet")
	for i := 0; i < 10; i++ {
		_, _ = busy.post(fmt.Sprintf("peer-%d", i%4+1), swarmPostInput{Kind: SwarmKindClaim, Path: "a.go", Line: i + 1, Content: strings.Repeat("evidence ", 30)})
	}
	_, _ = quiet.post("peer-1", swarmPostInput{Kind: SwarmKindNote, Content: "one note"})
	got := set.evidenceDigest(2000)
	if len(got) > 2000+20 {
		t.Fatalf("digest is %d bytes for a 2000 budget", len(got))
	}
	b, q, _ := strings.Cut(got, "[Board for quiet]")
	if len(b) <= len(q) {
		t.Fatalf("busy board got %d bytes and quiet %d; want the busy board favoured", len(b), len(q))
	}
}

func focusReaders(focus [][]string) map[string]int {
	out := map[string]int{}
	for _, files := range focus {
		for _, p := range files {
			out[p]++
		}
	}
	return out
}

func changedFile(path string, lines int) bundle.Entry {
	h := diff.Hunk{NewStart: 1, NewLines: lines}
	for i := range lines {
		h.Lines = append(h.Lines, diff.Line{Kind: diff.LineAdded, NewLine: i + 1, Content: "x"})
	}
	return bundle.Entry{File: &diff.File{Path: path, Hunks: []diff.Hunk{h}}}
}

func TestPartitionPeerFocusFilesBalancesByChangedLines(t *testing.T) {
	// Mutation: assign round-robin by file order and the peer holding both
	// rewrites reads far more than the rest.
	b := bundle.Batch{Entries: []bundle.Entry{
		changedFile("big1.go", 200), changedFile("s1.go", 5), changedFile("s2.go", 5), changedFile("s3.go", 5),
		changedFile("big2.go", 200), changedFile("s4.go", 5), changedFile("s5.go", 5), changedFile("s6.go", 5),
	}}
	focus, _ := partitionPeerFocusFiles(b, 4)
	for i, files := range focus {
		big := 0
		for _, p := range files {
			if strings.HasPrefix(p, "big") {
				big++
			}
		}
		if big != 1 {
			t.Errorf("peer %d reads %d large files, want 1 each: %v", i+1, big, focus)
		}
	}
}

func TestPartitionPeerFocusFilesLeavesNoPeerEmptyOnASmallChange(t *testing.T) {
	// Mutation: drop the empty-peer fill and two of four peers get no file.
	focus, _ := partitionPeerFocusFiles(bundle.Batch{Entries: []bundle.Entry{changedFile("only.go", 40)}}, 4)
	for i, files := range focus {
		if !slices.Equal(files, []string{"only.go"}) {
			t.Errorf("peer %d focus = %v, want only.go once", i+1, files)
		}
	}
	// Silence proof (Rule 10): nothing to read assigns nothing.
	if focus, trivial := partitionPeerFocusFiles(bundle.Batch{}, 4); focus != nil || trivial {
		t.Fatalf("empty batch focus = %v trivial = %t", focus, trivial)
	}
}

type splitSubmitPeer struct{ llms.LLM }

func (splitSubmitPeer) Model() string { return "split-submit" }

func (splitSubmitPeer) GenerateContent(context.Context, []llms.Message, ...llms.CallOption) (*llms.Response, error) {
	var calls []llms.ToolCall
	for i, title := range []string{"first defect", "second defect"} {
		f := finding(title, "error", 0.9)
		f.Path, f.Line = "app.go", 10*(i+1)
		raw, _ := json.Marshal(Result{Findings: []Finding{f}})
		calls = append(calls, llms.ToolCall{ID: title, Function: &llms.FunctionCall{Name: submitFindings, Arguments: string(raw)}})
	}
	return &llms.Response{ToolCalls: calls}, nil
}

func TestSwarmPeerThatSplitsItsFindingsAcrossSubmitCallsKeepsThemAll(t *testing.T) {
	// Mutation: finish on the first submit call alone and the second defect is lost.
	e, _ := verifyEngine(t, &toolLLM{}, "")
	e.Config.Review.Deep.MaxTurns = 4
	e.Deep, e.SwarmPeers, e.RepoRoot = true, 1, appRepo(t)
	client := llm.NewClientForTest(splitSubmitPeer{}, config.ModelSpec{})
	msgs := []llms.Message{{Role: llms.RoleSystem, Content: "You are a code reviewer."}, {Role: llms.RoleUser, Content: "Review app.go"}}
	batch := bundle.Batch{Entries: []bundle.Entry{{File: &diff.File{Path: "app.go"}}}}
	res, outcome := e.swarmReviewBatch(context.Background(), client, msgs, batch, []string{"correctness"})
	if !outcome.reviewed || len(res.Findings) != 2 {
		t.Fatalf("findings = %d (outcome %+v), want both split submissions", len(res.Findings), outcome)
	}
}

func TestSwarmSelfRetractionCountsWithoutAReadAndSaysNothingElse(t *testing.T) {
	// Mutation: drop the author exemption from claimTargetNote and a peer is
	// told its retraction does not count when the ledger already applied it.
	board := newSwarmBoard()
	claim, _ := board.post("peer-1", swarmPostInput{Kind: SwarmKindClaim, Path: "a.go", Line: 5, Content: "bug"})
	retract, _ := board.post("peer-1", swarmPostInput{Kind: SwarmKindRefute, ClaimID: claim.ID, Content: "I was wrong"})
	if note := board.claimTargetNote(retract); note != "" {
		t.Errorf("retraction note = %q, want none", note)
	}
	if _, ledger := board.read("peer-2", false, 0); !strings.Contains(ledger, "[REFUTED]") {
		t.Errorf("ledger = %q, want the claim REFUTED", ledger)
	}
}
