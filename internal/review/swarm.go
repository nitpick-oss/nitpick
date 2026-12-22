package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/llm"
	"github.com/nitpick-oss/nitpick/internal/prompt"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

const (
	swarmToolPost = "post_message"
	swarmToolRead = "read_board"
	swarmToolWait = "swarm_wait"

	swarmOverseerName          = "overseer"
	swarmDefaultPeers          = 4
	swarmMaxPeers              = 16
	swarmMaxPostsPerPeer       = 12
	swarmMaxMessageChars       = 4000
	swarmDefaultWaitSecs       = 5
	swarmMaxWaitSecs           = 15
	swarmMinPostGap            = 200 * time.Millisecond
	swarmCritiqueDigestChars   = 6000
	swarmMaxFocusFilesRendered = 20
)

// SwarmMessageKind classifies a post on the peer coordination board.
type SwarmMessageKind string

const (
	// SwarmKindPlan announces which files or risk areas a peer is auditing.
	SwarmKindPlan SwarmMessageKind = "plan"
	// SwarmKindClaim proposes a concrete candidate defect with file and line.
	SwarmKindClaim SwarmMessageKind = "claim"
	// SwarmKindVerify confirms an earlier claim after independent code inspection.
	SwarmKindVerify SwarmMessageKind = "verify"
	// SwarmKindRefute disproves an earlier claim with cited code counter-evidence.
	SwarmKindRefute SwarmMessageKind = "refute"
	// SwarmKindNote shares a verified cross-file fact for teammates and critique.
	SwarmKindNote SwarmMessageKind = "note"
)

func normalizeSwarmKind(raw string) SwarmMessageKind {
	switch SwarmMessageKind(strings.ToLower(strings.TrimSpace(raw))) {
	case SwarmKindPlan:
		return SwarmKindPlan
	case SwarmKindClaim:
		return SwarmKindClaim
	case SwarmKindVerify:
		return SwarmKindVerify
	case SwarmKindRefute:
		return SwarmKindRefute
	default:
		return SwarmKindNote
	}
}

// SwarmContractVersion identifies the wire format of SwarmContractSpec so
// training pipelines can detect schema or prompt updates.
const SwarmContractVersion = "v1"

// SwarmToolSpec describes one tool exposed to swarm-review peers, exported so
// training pipelines can align tool definitions byte-for-byte with nitpick.
type SwarmToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// SwarmBoardFormats documents the exact tool-response formatting and pacing
// nudges emitted by the nitpick swarm board at runtime.
type SwarmBoardFormats struct {
	PostMessageOK      string   `json:"post_message_ok"`
	ReadBoardLine      string   `json:"read_board_line"`
	ClaimsLedgerHeader string   `json:"claims_ledger_header"`
	ClaimsLedgerLine   string   `json:"claims_ledger_line"`
	TurnNudges         []string `json:"turn_nudges"`
}

// SwarmDefaults documents the runtime limits and defaults used by
// nitpick swarm-review.
type SwarmDefaults struct {
	Peers              int     `json:"peers"`
	MaxPeers           int     `json:"max_peers"`
	MaxTurns           int     `json:"max_turns"`
	MaxPostsPerPeer    int     `json:"max_posts_per_peer"`
	MaxMessageChars    int     `json:"max_message_chars"`
	WaitDefaultSeconds int     `json:"wait_default_seconds"`
	WaitMaxSeconds     int     `json:"wait_max_seconds"`
	DefaultTemperature float64 `json:"default_temperature"`
}

// SwarmContractSpec is the complete prompt, tool, and board-format contract
// exported by `nitpick swarm-review -dump-contract`.
type SwarmContractSpec struct {
	ContractVersion     string            `json:"contract_version"`
	SystemPrompt        string            `json:"system_prompt"`
	PeerAddendumExample string            `json:"peer_addendum_example"`
	Tools               []SwarmToolSpec   `json:"tools"`
	BoardFormats        SwarmBoardFormats `json:"board_formats"`
	Defaults            SwarmDefaults     `json:"defaults"`
}

// SwarmContract returns the complete swarm peer contract (system prompt, peer
// addendum example, tool schemas, board output formats, and runtime defaults)
// used by nitpick swarm-review.
func SwarmContract(canSearch bool) (SwarmContractSpec, error) {
	base, err := prompt.SwarmReview()
	if err != nil {
		return SwarmContractSpec{}, err
	}
	defaults := config.Defaults()
	allowed := publishableClasses(offeredClasses(defaults.Review.Slop), defaults.Persona.Nitpick, defaults.Review.Slop)
	schema, err := findingsSchemaFor(allowed, defaults.Review.MinSeverity)
	if err != nil {
		return SwarmContractSpec{}, err
	}
	all := swarmTools(canSearch, schema)
	specs := make([]SwarmToolSpec, 0, len(all))
	for _, t := range all {
		if t.Function == nil {
			continue
		}
		params, _ := json.Marshal(t.Function.Parameters)
		specs = append(specs, SwarmToolSpec{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  params,
		})
	}
	return SwarmContractSpec{
		ContractVersion:     SwarmContractVersion,
		SystemPrompt:        base,
		PeerAddendumExample: strings.TrimPrefix(swarmPeerAddendum("peer-1", swarmDefaultPeers, 10, []string{"src/auth.ts", "src/session.ts"}, canSearch), "\n\n"),
		Tools:               specs,
		BoardFormats: SwarmBoardFormats{
			PostMessageOK:      "posted message #<id> (<kind>) to the board",
			ReadBoardLine:      "#<id> [<author> <KIND>] (claim=#<claim_id>, <path>:<line>): <content>",
			ClaimsLedgerHeader: "[Claims ledger]",
			ClaimsLedgerLine:   "- #<id> [<OPEN|VERIFIED|REFUTED|CONTESTED>] (<path>:<line>) by <author> | verified=<n> (<peers>) refuted=<n> (<peers>) — <summary>",
			TurnNudges: []string{
				swarmTurnNudge(2, 10, 0, 1, 0),
				swarmTurnNudge(5, 10, 1, 3, 2),
				swarmTurnNudge(8, 10, 1, 3, 1),
				swarmTurnNudge(9, 10, 1, 3, 0),
			},
		},
		Defaults: SwarmDefaults{
			Peers:              swarmDefaultPeers,
			MaxPeers:           swarmMaxPeers,
			MaxTurns:           10,
			MaxPostsPerPeer:    swarmMaxPostsPerPeer,
			MaxMessageChars:    swarmMaxMessageChars,
			WaitDefaultSeconds: swarmDefaultWaitSecs,
			WaitMaxSeconds:     swarmMaxWaitSecs,
			DefaultTemperature: 0.2,
		},
	}, nil
}

// swarmMessage is one post on the shared peer coordination board.
type swarmMessage struct {
	ID        int              `json:"id"`
	Author    string           `json:"author"`
	Kind      SwarmMessageKind `json:"kind"`
	ClaimID   int              `json:"claim_id,omitempty"`
	Path      string           `json:"path,omitempty"`
	Line      int              `json:"line,omitempty"`
	Content   string           `json:"content"`
	CreatedAt time.Time        `json:"created_at"`
}

type swarmPostInput struct {
	Kind    SwarmMessageKind
	ClaimID int
	Path    string
	Line    int
	Content string
}

// swarmBoard is an asynchronous, thread-safe message board shared across all
// peers reviewing a pull request. It tracks per-peer unread cursors and a
// live claim verification/refutation ledger so peers immediately see open,
// corroborated, and refuted claims without an orchestrator.
type swarmBoard struct {
	mu            sync.Mutex
	notify        chan struct{}
	messages      []swarmMessage
	cursors       map[string]int
	postCounts    map[string]int
	lastPost      map[string]time.Time
	minPostGap    time.Duration
	maxPerPeer    int
	maxMsgChars   int
	loggedUpTo    int
	activePeers   atomic.Int32
	activeWorkers atomic.Int32
}

func newSwarmBoard(minPostGap time.Duration) *swarmBoard {
	return &swarmBoard{
		notify:      make(chan struct{}),
		cursors:     map[string]int{},
		postCounts:  map[string]int{},
		lastPost:    map[string]time.Time{},
		minPostGap:  minPostGap,
		maxPerPeer:  swarmMaxPostsPerPeer,
		maxMsgChars: swarmMaxMessageChars,
	}
}

func (b *swarmBoard) addPeers(n int) {
	b.activePeers.Add(int32(n))
}

func (b *swarmBoard) addWorkers(n int) {
	b.activeWorkers.Add(int32(n))
}

func (b *swarmBoard) workerDone() {
	b.activeWorkers.Add(-1)
	b.mu.Lock()
	b.broadcastLocked()
	b.mu.Unlock()
}

func (b *swarmBoard) broadcastLocked() {
	close(b.notify)
	b.notify = make(chan struct{})
}

func (b *swarmBoard) post(author string, in swarmPostInput) (swarmMessage, error) {
	trimmed := strings.TrimSpace(in.Content)
	if trimmed == "" {
		return swarmMessage{}, errors.New("message content must not be empty")
	}
	if len(trimmed) > b.maxMsgChars {
		trimmed = trimmed[:b.maxMsgChars] + "... [truncated]"
	}
	kind := normalizeSwarmKind(string(in.Kind))
	cleanPath := strings.TrimSpace(in.Path)

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.maxPerPeer > 0 && b.postCounts[author] >= b.maxPerPeer {
		return swarmMessage{}, fmt.Errorf("post limit reached (%d posts); read the board and call %s", b.maxPerPeer, submitFindings)
	}
	now := time.Now()
	if b.minPostGap > 0 {
		if prev, ok := b.lastPost[author]; ok && now.Sub(prev) < b.minPostGap {
			return swarmMessage{}, errors.New("posting too rapidly; inspect code or wait before posting again")
		}
	}
	claimID := in.ClaimID
	if claimID < 0 || claimID > len(b.messages) {
		claimID = 0
	}

	msg := swarmMessage{
		ID:        len(b.messages) + 1,
		Author:    author,
		Kind:      kind,
		ClaimID:   claimID,
		Path:      cleanPath,
		Line:      max(0, in.Line),
		Content:   trimmed,
		CreatedAt: now,
	}
	b.messages = append(b.messages, msg)
	b.postCounts[author]++
	b.lastPost[author] = now
	// Only advance the author's read cursor when they have already seen every
	// earlier message; otherwise an early post would hide unread peer posts.
	if b.cursors[author] == msg.ID-1 {
		b.cursors[author] = msg.ID
	}
	b.broadcastLocked()
	return msg, nil
}

// claimTargetNote explains why a verify/refute post will not update the claims
// ledger (for example, missing claim_id or self-verification) so the peer can
// correct its reference on the next turn.
func (b *swarmBoard) claimTargetNote(msg swarmMessage) string {
	if msg.Kind != SwarmKindVerify && msg.Kind != SwarmKindRefute {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if msg.ClaimID <= 0 || msg.ClaimID > len(b.messages) {
		return " (note: claim_id did not match an existing claim; call read_board to inspect open claim IDs)"
	}
	target := b.messages[msg.ClaimID-1]
	if target.Kind != SwarmKindClaim {
		return fmt.Sprintf(" (note: message #%d is %s, not a claim; call read_board to inspect open claim IDs)", msg.ClaimID, target.Kind)
	}
	if msg.Kind == SwarmKindVerify && target.Author == msg.Author {
		return " (note: self-verification is recorded as a post but does not count as independent peer corroboration)"
	}
	return ""
}

func (b *swarmBoard) read(reader string, unreadOnly bool, since int) ([]swarmMessage, string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	startID := since
	if unreadOnly && startID <= 0 {
		startID = b.cursors[reader]
	}
	var out []swarmMessage
	for _, m := range b.messages {
		if m.ID > startID {
			out = append(out, m)
		}
	}
	if len(b.messages) > 0 {
		b.cursors[reader] = b.messages[len(b.messages)-1].ID
	}
	return out, b.claimsLedgerLocked()
}

func (b *swarmBoard) unreadCountFromOthers(reader string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	cursor := b.cursors[reader]
	n := 0
	for _, m := range b.messages {
		if m.ID > cursor && m.Author != reader {
			n++
		}
	}
	return n
}

func (b *swarmBoard) hasUnreadFromOthersLocked(reader string) bool {
	cursor := b.cursors[reader]
	for _, m := range b.messages {
		if m.ID > cursor && m.Author != reader {
			return true
		}
	}
	return false
}

// claimsLedgerLocked renders a concise status table for every structured claim
// on the board so peers immediately see which claims are unverified and which
// have been verified or refuted.
func (b *swarmBoard) claimsLedgerLocked() string {
	type status struct {
		msg       swarmMessage
		verified  []string
		refuted   []string
		seenVerif map[string]bool
		seenRefut map[string]bool
	}
	var order []int
	claims := map[int]*status{}
	for _, m := range b.messages {
		switch m.Kind {
		case SwarmKindClaim:
			order = append(order, m.ID)
			claims[m.ID] = &status{msg: m, seenVerif: map[string]bool{}, seenRefut: map[string]bool{}}
		case SwarmKindVerify:
			if st, ok := claims[m.ClaimID]; ok && m.Author != st.msg.Author && !st.seenVerif[m.Author] {
				st.seenVerif[m.Author] = true
				st.verified = append(st.verified, m.Author)
			}
		case SwarmKindRefute:
			if st, ok := claims[m.ClaimID]; ok && !st.seenRefut[m.Author] {
				st.seenRefut[m.Author] = true
				st.refuted = append(st.refuted, m.Author)
			}
		}
	}
	if len(order) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("[Claims ledger]\n")
	for _, id := range order {
		st := claims[id]
		loc := ""
		if st.msg.Path != "" {
			loc = st.msg.Path
			if st.msg.Line > 0 {
				loc = fmt.Sprintf("%s:%d", loc, st.msg.Line)
			}
			loc = " (" + loc + ")"
		}
		state := "OPEN"
		switch {
		case len(st.refuted) > 0 && len(st.verified) == 0:
			state = "REFUTED"
		case len(st.refuted) > 0 && len(st.verified) > 0:
			state = "CONTESTED"
		case len(st.verified) > 0:
			state = "VERIFIED"
		}
		fmt.Fprintf(&sb, "- #%d [%s]%s by %s | verified=%d%s refuted=%d%s — %s\n",
			id, state, loc, st.msg.Author,
			len(st.verified), formatPeerList(st.verified),
			len(st.refuted), formatPeerList(st.refuted),
			clip(oneLine(st.msg.Content), 160))
	}
	return strings.TrimRight(sb.String(), "\n")
}

func formatPeerList(peers []string) string {
	if len(peers) == 0 {
		return ""
	}
	return " (" + strings.Join(peers, ",") + ")"
}

// evidenceDigest renders a bounded, defanged summary of peer-verified notes,
// verifications, and refutations for deepCritique so cross-file facts and
// disproofs gathered by the swarm are available during grading.
func (b *swarmBoard) evidenceDigest(maxChars int) string {
	if b == nil || maxChars <= 0 {
		return ""
	}
	b.mu.Lock()
	msgs := slices.Clone(b.messages)
	ledger := b.claimsLedgerLocked()
	b.mu.Unlock()

	var sb strings.Builder
	if ledger != "" {
		sb.WriteString(defang(ledger))
		sb.WriteString("\n\n")
	}
	// Prioritize overseer posts and refutations/verifications before general
	// notes and raw claims so bounded digests always retain authoritative
	// oversight and adversarial falsification signal.
	priorities := []SwarmMessageKind{SwarmKindRefute, SwarmKindVerify, SwarmKindNote, SwarmKindClaim}
	entries := 0
	for _, overseerOnly := range []bool{true, false} {
		for _, kind := range priorities {
			for _, m := range msgs {
				if m.Kind != kind || (m.Author == swarmOverseerName) != overseerOnly {
					continue
				}
				line := defang(formatBoardMessageLine(m))
				if sb.Len()+len(line)+1 > maxChars {
					continue
				}
				sb.WriteString(line)
				sb.WriteString("\n")
				entries++
			}
		}
	}
	if entries == 0 && ledger == "" {
		return ""
	}
	return strings.TrimSpace(sb.String())
}

// wait blocks until another peer posts an unread message, timeout elapses, the
// context cancels, or no other peers remain active.
func (b *swarmBoard) wait(ctx context.Context, reader string, timeout time.Duration) ([]swarmMessage, string, string) {
	if timeout <= 0 {
		timeout = swarmDefaultWaitSecs * time.Second
	}
	if timeout > swarmMaxWaitSecs*time.Second {
		timeout = swarmMaxWaitSecs * time.Second
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	for {
		b.mu.Lock()
		if b.hasUnreadFromOthersLocked(reader) {
			b.mu.Unlock()
			msgs, ledger := b.read(reader, true, 0)
			return msgs, ledger, "new messages arrived"
		}
		if reader == swarmOverseerName && b.activeWorkers.Load() <= 0 {
			b.mu.Unlock()
			msgs, ledger := b.read(reader, true, 0)
			return msgs, ledger, "all worker peers have finished; complete any final verification and call submit_findings now"
		}
		if b.activePeers.Load() <= 1 {
			b.mu.Unlock()
			msgs, ledger := b.read(reader, true, 0)
			return msgs, ledger, "all other peers have already finished; submit your findings now"
		}
		ch := b.notify
		b.mu.Unlock()

		select {
		case <-ch:
		case <-deadline.C:
			msgs, ledger := b.read(reader, true, 0)
			return msgs, ledger, "wait timed out with no new peer messages"
		case <-ctx.Done():
			return nil, "", "wait cancelled"
		}
	}
}

func (b *swarmBoard) peerDone() {
	b.activePeers.Add(-1)
	b.mu.Lock()
	b.broadcastLocked()
	b.mu.Unlock()
}

// drainUnlogged returns board messages posted since the last drain so
// concurrent batches sharing one PR-wide board log each message exactly once.
func (b *swarmBoard) drainUnlogged() []swarmMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.loggedUpTo >= len(b.messages) {
		return nil
	}
	out := slices.Clone(b.messages[b.loggedUpTo:])
	b.loggedUpTo = len(b.messages)
	return out
}

func formatBoardMessageLine(m swarmMessage) string {
	tag := strings.ToUpper(string(m.Kind))
	if tag == "" {
		tag = "NOTE"
	}
	var meta []string
	if m.ClaimID > 0 {
		meta = append(meta, fmt.Sprintf("claim=#%d", m.ClaimID))
	}
	if m.Path != "" {
		if m.Line > 0 {
			meta = append(meta, fmt.Sprintf("%s:%d", m.Path, m.Line))
		} else {
			meta = append(meta, m.Path)
		}
	}
	extra := ""
	if len(meta) > 0 {
		extra = " (" + strings.Join(meta, ", ") + ")"
	}
	return fmt.Sprintf("#%d [%s %s]%s: %s", m.ID, m.Author, tag, extra, m.Content)
}

func formatBoardMessages(msgs []swarmMessage, ledger, note string) string {
	var b strings.Builder
	if note != "" {
		fmt.Fprintf(&b, "[%s]\n", note)
	}
	if ledger != "" {
		b.WriteString(ledger)
		b.WriteString("\n\n")
	}
	if len(msgs) == 0 {
		b.WriteString("(no new messages)")
		return b.String()
	}
	for _, m := range msgs {
		b.WriteString(formatBoardMessageLine(m))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func swarmBoardTools() []llms.Tool {
	return []llms.Tool{
		toolDef(swarmToolPost,
			"Post a coordination plan, candidate bug claim (kind='claim' with path and line), cross-file fact (kind='note'), or code-backed verification/refutation (kind='verify' or 'refute' with claim_id) to the shared swarm board.",
			`{"type":"object","properties":{"content":{"type":"string","description":"Concise message text to broadcast to peer reviewers."},"kind":{"type":"string","enum":["plan","claim","verify","refute","note"],"description":"Optional message category (default: note)."},"claim_id":{"type":"integer","description":"Target claim message ID when kind is verify or refute."},"path":{"type":"string","description":"Repository-relative file path for a claim or file-specific note."},"line":{"type":"integer","description":"1-based line number for a claim."}},"required":["content"]}`),
		toolDef(swarmToolRead,
			"Read messages and the live claims ledger from the shared swarm message board.",
			`{"type":"object","properties":{"unread":{"type":"boolean","description":"When true (default), return only messages posted since your last read."},"since":{"type":"integer","description":"Optional message ID to read strictly after."}}}`),
		toolDef(swarmToolWait,
			"Wait briefly for teammates to post new messages to the shared board before reading.",
			`{"type":"object","properties":{"timeout":{"type":"integer","description":"Seconds to wait (1 to 15, default 5)."}}}`),
	}
}

func swarmTools(canSearch bool, schema json.RawMessage) []llms.Tool {
	out := lookupTools(canSearch)
	out = append(out, swarmBoardTools()...)
	out = append(out, toolDef(submitFindings,
		"Finish. Submit every verified finding you can defend, or an empty list.", string(schema)))
	return out
}

func swarmPeerAddendum(peerName string, peerCount, maxTurns int, focusFiles []string, canSearch bool) string {
	repoTools := "read_file(path, start_line, end_line), grep_repo(pattern, path_glob), and list_files(path)"
	if !canSearch {
		repoTools = "read_file(path, start_line, end_line)"
	}
	var focus strings.Builder
	if len(focusFiles) > 0 {
		focus.WriteString("\nYour assigned primary focus file(s) (audit these thoroughly top-to-bottom first before checking sibling files and peer claims):\n")
		limit := min(len(focusFiles), swarmMaxFocusFilesRendered)
		for _, p := range focusFiles[:limit] {
			fmt.Fprintf(&focus, "- %s\n", defang(clip(oneLine(p), 300)))
		}
		if len(focusFiles) > limit {
			fmt.Fprintf(&focus, "- ... and %d more\n", len(focusFiles)-limit)
		}
	}
	return fmt.Sprintf(`

## Peer Identity & Turn Budget (%s of %d)

You are %s out of %d peer reviewers sharing one asynchronous message board
across this pull request. Available repository tools: %s.
Board tools: post_message(content, kind, claim_id, path, line),
read_board(unread, since), and swarm_wait(timeout).%s
You have at most %d turns. Batch independent repository lookups in one turn,
post concrete claims and verified cross-file notes early, read the board to
falsify or corroborate teammates' claims with code evidence, and finish by
calling submit_findings once.`, peerName, peerCount, peerName, peerCount, repoTools, focus.String(), maxTurns)
}

func swarmOverseerAddendum(workerCount, maxTurns int, allPaths []string, canSearch bool) string {
	repoTools := "read_file(path, start_line, end_line), grep_repo(pattern, path_glob), and list_files(path)"
	if !canSearch {
		repoTools = "read_file(path, start_line, end_line)"
	}
	var files strings.Builder
	if len(allPaths) > 0 {
		files.WriteString("\nChanged files in this batch:\n")
		limit := min(len(allPaths), swarmMaxFocusFilesRendered)
		for _, p := range allPaths[:limit] {
			fmt.Fprintf(&files, "- %s\n", defang(clip(oneLine(p), 300)))
		}
		if len(allPaths) > limit {
			fmt.Fprintf(&files, "- ... and %d more\n", len(allPaths)-limit)
		}
	}
	return fmt.Sprintf(`

## Board Overseer Role (supervising %d worker peers)

You are the senior board overseer (author name: %s) supervising %d parallel peer
reviewers (peer-1..peer-%d) sharing this asynchronous message board. Available
repository tools: %s. Board tools: post_message(content, kind, claim_id, path,
line), read_board(unread, since), and swarm_wait(timeout).%s
You have at most %d turns. Your authority and priorities:
1. **Monitor and adjudicate claims:** Use read_board and swarm_wait to track
   incoming worker claims, then verify each claim independently in the repository
   (read_file / grep_repo) before posting authoritative kind='verify' or
   kind='refute' messages with the exact claim_id and cited code evidence.
2. **Kill false positives early and direct coverage:** Refute speculative,
   misread, or contradicted worker claims immediately so peers drop them before
   submission. When high-risk changed files, cross-file contracts, security
   sinks, or refactor regressions are overlooked by workers, post concise
   kind='note' or kind='claim' guidance directing peers to inspect them.
3. **Submit all independently verified defects:** Call submit_findings once with
   every concrete defect you verified in code — including confirmed worker
   claims (providing independent corroboration) and any real defects workers
   missed. Never submit unverified or refuted claims.`,
		workerCount, swarmOverseerName, workerCount, workerCount, repoTools, files.String(), maxTurns)
}

// swarmOverseerClient returns the dedicated validator client that acts as an
// active swarm board overseer when models.validate is explicitly configured,
// and nil for single-model swarms.
func (e *Engine) swarmOverseerClient() *llm.Client {
	if e == nil || e.Roles == nil || e.Roles.Validate == nil {
		return nil
	}
	if e.Config != nil && e.Config.Models.Validate != nil {
		return e.Roles.Validate
	}
	return nil
}

func (e *Engine) swarmOverseerReasoning() config.ReasoningLevel {
	if e.Config != nil && e.Config.Models.Validate != nil && e.Config.Models.Validate.Reasoning != "" {
		return e.Config.Models.Validate.Reasoning
	}
	return e.Config.Review.Deep.Reasoning
}

func (e *Engine) swarmOverseerTemperature() float64 {
	if e.Config != nil && e.Config.Models.Validate != nil && e.Config.Models.Validate.Temperature != nil {
		return *e.Config.Models.Validate.Temperature
	}
	return 0
}

// isTrivialNonCodePath identifies translation JSONs, lockfiles, and docs that
// do not warrant fanning out N peer reviewers when they appear in a batch alone.
func isTrivialNonCodePath(p string) bool {
	lower := strings.ToLower(strings.TrimPrefix(path.Clean(strings.ReplaceAll(p, "\\", "/")), "./"))
	wrapped := "/" + lower
	if strings.Contains(wrapped, "/locales/") && (strings.HasSuffix(lower, ".json") || strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml")) {
		return true
	}
	switch path.Base(lower) {
	case "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "go.sum", "cargo.lock", "poetry.lock", "pipfile.lock":
		return true
	}
	return strings.HasSuffix(lower, ".lock") || strings.HasSuffix(lower, ".md")
}

// partitionPeerFocusFiles distributes batch files deterministically across
// peers (code files first, then remaining files) so every file receives
// dedicated top-to-bottom primary coverage while all peers still share the
// whole batch and board.
func partitionPeerFocusFiles(b bundle.Batch, peers int) ([][]string, bool) {
	if peers <= 0 || len(b.Entries) == 0 {
		return nil, false
	}
	var codeFiles, otherFiles []string
	for _, entry := range b.Entries {
		if entry.File == nil || entry.File.Path == "" {
			continue
		}
		if isTrivialNonCodePath(entry.File.Path) {
			otherFiles = append(otherFiles, entry.File.Path)
		} else {
			codeFiles = append(codeFiles, entry.File.Path)
		}
	}
	trivialOnly := len(codeFiles) == 0 && len(otherFiles) > 0
	ordered := make([]string, 0, len(codeFiles)+len(otherFiles))
	ordered = append(ordered, codeFiles...)
	ordered = append(ordered, otherFiles...)
	out := make([][]string, peers)
	for i, p := range ordered {
		out[i%peers] = append(out[i%peers], p)
	}
	return out, trivialOnly
}

// swarmReviewBatch runs e.SwarmPeers independent peers concurrently over one
// shared PR-wide asynchronous message board, giving each peer primary focus
// files for guaranteed coverage while sharing claims, cross-file notes, and
// refutations before deepSelect corroboration and critique.
func (e *Engine) swarmReviewBatch(ctx context.Context, client *llm.Client, msgs []llms.Message, b bundle.Batch, classes []string) (Result, deepOutcome) {
	tools := e.repositoryTools(vcs.Ref{})
	if !tools.canRead() {
		e.log().Warn("swarm-review needs a git checkout to search; reviewing from the diff alone")
		e.deepNotes.ranWithoutTools("no git checkout to search")
		return Result{}, deepOutcome{degraded: true}
	}
	at := slices.IndexFunc(msgs, func(m llms.Message) bool { return m.Role == llms.RoleSystem })
	if at < 0 {
		e.log().Warn("swarm-review found no system prompt to extend; reviewing from the diff alone")
		e.deepNotes.ranWithoutTools("no system prompt")
		return Result{}, deepOutcome{degraded: true}
	}

	peers := e.SwarmPeers
	if peers <= 0 {
		peers = swarmDefaultPeers
	}
	if peers > swarmMaxPeers {
		peers = swarmMaxPeers
	}
	focusByPeer, trivialOnly := partitionPeerFocusFiles(b, peers)
	if trivialOnly {
		peers = 1
		focusByPeer, _ = partitionPeerFocusFiles(b, peers)
	}
	maxTurns := e.Config.Review.Deep.MaxTurns
	if maxTurns <= 0 {
		maxTurns = 10
	}

	swarmBase, err := prompt.SwarmReview()
	if err != nil {
		e.log().Warn("swarm-review prompt unavailable; extending default system prompt", "error", err)
		swarmBase = msgs[at].Content
	} else if built, buildErr := e.reviewPromptWith(client, swarmBase, prompt.Persona(e.Config.Persona)); buildErr == nil {
		swarmBase = built
	}

	board := e.swarmBoard
	if board == nil {
		board = newSwarmBoard(swarmMinPostGap)
	}
	overseerClient := e.swarmOverseerClient()
	hasOverseer := overseerClient != nil
	totalParticipants := peers
	if hasOverseer {
		totalParticipants++
	}
	board.addPeers(totalParticipants)
	board.addWorkers(peers)

	workerReasoning := e.Config.Review.Deep.Reasoning
	workerTemp := e.Config.Review.Deep.Temperature
	// Slight non-zero temperature encourages peer diversity across identical
	// instances when the caller left temperature at 0.
	if workerTemp == 0 {
		workerTemp = 0.2
	}

	var overseerBase string
	if hasOverseer {
		overseerBase = swarmBase
		if rawPrompt, pErr := prompt.SwarmReview(); pErr == nil {
			if built, bErr := e.reviewPromptWith(overseerClient, rawPrompt, prompt.Persona(e.Config.Persona)); bErr == nil {
				overseerBase = built
			}
		}
		e.log().Info("starting swarm-review with board overseer",
			"workers", peers, "worker_model", client.String(), "overseer_model", overseerClient.String())
	}

	results := make([]Result, peers)
	errs := make([]error, peers)
	var overseerResult Result
	var overseerErr error
	var wg sync.WaitGroup
	runPeer := func(idx int) {
		defer wg.Done()
		defer board.workerDone()
		defer board.peerDone()
		peerName := fmt.Sprintf("peer-%d", idx+1)
		var focus []string
		if idx < len(focusByPeer) {
			focus = focusByPeer[idx]
		}
		convo := slices.Clone(msgs)
		convo[at].Content = swarmBase + swarmPeerAddendum(peerName, peers, maxTurns, focus, tools.canSearch())
		results[idx], errs[idx] = e.runSwarmPeer(ctx, client, peerName, convo, classes, tools, board, maxTurns, workerReasoning, workerTemp)
	}
	runOverseer := func() {
		defer wg.Done()
		defer board.peerDone()
		convo := slices.Clone(msgs)
		convo[at].Content = overseerBase + swarmOverseerAddendum(peers, maxTurns, b.Paths(), tools.canSearch())
		overseerResult, overseerErr = e.runSwarmPeer(ctx, overseerClient, swarmOverseerName, convo, classes, tools, board, maxTurns, e.swarmOverseerReasoning(), e.swarmOverseerTemperature())
	}
	for i := range peers {
		wg.Add(1)
		go runPeer(i)
	}
	if hasOverseer {
		wg.Add(1)
		go runOverseer()
	}
	wg.Wait()

	var retryPeers []int
	for i := range peers {
		if shouldRetryAgentFailure(ctx, errs[i]) {
			e.log().Warn("a swarm-review peer failed; retrying once before degrading",
				"peer", fmt.Sprintf("peer-%d", i+1), "error", errs[i])
			retryPeers = append(retryPeers, i)
		}
	}
	retryOverseer := hasOverseer && shouldRetryAgentFailure(ctx, overseerErr)
	if retryOverseer {
		e.log().Warn("swarm-review overseer failed; retrying once before degrading", "error", overseerErr)
	}
	if len(retryPeers) > 0 || retryOverseer {
		addN := len(retryPeers)
		if retryOverseer {
			addN++
		}
		board.addPeers(addN)
		if len(retryPeers) > 0 {
			board.addWorkers(len(retryPeers))
		}
		for _, i := range retryPeers {
			wg.Add(1)
			go runPeer(i)
		}
		if retryOverseer {
			wg.Add(1)
			go runOverseer()
		}
		wg.Wait()
	}

	for _, m := range board.drainUnlogged() {
		e.log().Info("swarm-board message", "id", m.ID, "author", m.Author, "kind", m.Kind, "claim_id", m.ClaimID, "path", m.Path, "line", m.Line, "content", m.Content)
	}

	var merged Result
	var budgetErr error
	degraded := false
	finished := 0
	for i := range peers {
		peerName := fmt.Sprintf("peer-%d", i+1)
		if errs[i] != nil {
			e.log().Warn("a swarm-review peer failed; keeping the other peers' findings", "peer", peerName, "error", errs[i])
			e.deepNotes.agentFailed(peerName, errs[i])
			if budgetErr == nil {
				if r, ok := llm.AsBudgetRefusal(errs[i]); ok {
					budgetErr = r
				} else if q, ok := llm.AsProviderBudgetError(errs[i]); ok {
					budgetErr = q
				}
			}
			degraded = true
			continue
		}
		finished++
		for j := range results[i].Findings {
			results[i].Findings[j].deepAgents = union(results[i].Findings[j].deepAgents, []string{peerName})
		}
		merged.Findings = append(merged.Findings, results[i].Findings...)
	}
	if hasOverseer {
		if overseerErr != nil {
			e.log().Warn("swarm-review overseer failed; keeping peer findings", "error", overseerErr)
			e.deepNotes.agentFailed(swarmOverseerName, overseerErr)
			if budgetErr == nil {
				if r, ok := llm.AsBudgetRefusal(overseerErr); ok {
					budgetErr = r
				} else if q, ok := llm.AsProviderBudgetError(overseerErr); ok {
					budgetErr = q
				}
			}
			degraded = true
		} else {
			finished++
			for j := range overseerResult.Findings {
				overseerResult.Findings[j].deepAgents = union(overseerResult.Findings[j].deepAgents, []string{swarmOverseerName})
			}
			merged.Findings = append(merged.Findings, overseerResult.Findings...)
		}
	}
	if finished == 0 {
		if budgetErr != nil {
			e.log().Error("every swarm-review peer was refused for budget; skipping diff-only fallback", "peers", totalParticipants, "error", budgetErr)
			return Result{}, deepOutcome{degraded: true, fatal: budgetErr}
		}
		e.log().Warn("every swarm-review peer failed; reviewing the batch from the diff alone", "peers", totalParticipants)
		e.deepNotes.ranWithoutTools("every peer failed")
		return Result{}, deepOutcome{degraded: true}
	}
	return merged, deepOutcome{reviewed: true, degraded: degraded}
}

func (e *Engine) runSwarmPeer(
	ctx context.Context,
	client *llm.Client,
	name string,
	msgs []llms.Message,
	classes []string,
	tools *repoTools,
	board *swarmBoard,
	maxTurns int,
	reasoning config.ReasoningLevel,
	temperature float64,
) (Result, error) {
	ctx = llm.WithCallRole(ctx, "deep_agent")
	allowed := publishableClasses(classes, e.Config.Persona.Nitpick, e.Config.Review.Slop)
	schema, err := findingsSchemaFor(allowed, e.Config.Review.MinSeverity)
	if err != nil {
		return Result{}, err
	}
	deep := e.Config.Review.Deep
	offered := llms.WithTools(swarmTools(tools.canSearch(), schema))
	opts := client.CallOptionsWith(&temperature, reasoning)
	if deep.MaxTokens > 0 && name != swarmOverseerName {
		opts = append(opts, llms.WithMaxTokens(deep.MaxTokens))
	}
	opts = append(opts, offered, llms.WithToolChoiceAuto())
	submit := llms.WithToolChoiceTool(submitFindings)
	maxTok := deep.MaxTokens
	if name == swarmOverseerName {
		maxTok = 0
		if e.Config != nil && e.Config.Models.Validate != nil {
			maxTok = e.Config.Models.Validate.MaxTokens
		}
	}
	ladder := forcedSubmissionLadder(client, temperature, reasoning, offered, submit, maxTok, e.CompactDeep)

	var run agentRun
	boardPosts, boardReads, boardWaits := 0, 0, 0
	finish := func(r Result) (Result, error) {
		e.log().Info("swarm-review peer finished", "peer", name, "turns", run.turns, "lookups", run.lookups,
			"posts", boardPosts, "reads", boardReads, "waits", boardWaits,
			"forced", run.forced, "findings", len(r.Findings),
			"prompt_tokens", run.usage.PromptTokens, "completion_tokens", run.usage.CompletionTokens,
			"reasoning_tokens", run.usage.ReasoningTokens)
		return r, nil
	}

	started := time.Now()
	for run.turns < maxTurns {
		if run.turns > 0 && deep.Timeout > 0 && time.Since(started) >= deep.Timeout {
			e.log().Warn("a swarm-review peer used its time budget; asking it to submit what it has",
				"peer", name, "budget", deep.Timeout, "turns", run.turns)
			break
		}
		run.turns++
		resp, err := e.generateDeep(ctx, client, msgs, opts, deepCallTimeout)
		if err != nil {
			if run.turns == 1 {
				return Result{}, err
			}
			e.log().Warn("a swarm-review turn failed; asking the peer to submit what it has", "peer", name, "error", err)
			break
		}
		run.add(resp.Usage)
		if len(resp.ToolCalls) == 0 {
			if strings.TrimSpace(resp.Content) != "" {
				msgs = append(msgs, llms.Message{Role: llms.RoleAssistant, Content: resp.Content, Reasoning: resp.Reasoning})
			}
			break
		}
		msgs = append(msgs, llms.Message{Role: llms.RoleAssistant, Content: resp.Content, ToolCalls: resp.ToolCalls, Reasoning: resp.Reasoning})

		// Run independent repository lookup calls in parallel just like deep.go,
		// while executing board mutations/reads sequentially in call order.
		answers := lookupTurn(ctx, tools, resp.ToolCalls, len(resp.ToolCalls))
		for i, call := range resp.ToolCalls {
			fn, args, raw := "", map[string]any{}, ""
			if call.Function != nil {
				fn, raw = call.Function.Name, call.Function.Arguments
				_ = json.Unmarshal([]byte(raw), &args)
			}
			if fn == submitFindings {
				r, err := parseSubmission(raw)
				if err == nil {
					return finish(r)
				}
				e.log().Warn("a peer's findings did not parse; asking it to send them again", "peer", name, "error", err)
				msgs = append(msgs, llms.Message{Role: llms.RoleTool, ToolCallID: call.ID,
					Content: "The findings did not parse as JSON (" + err.Error() + "). Call " + submitFindings + " again with valid JSON."})
				continue
			}

			var result string
			switch fn {
			case swarmToolPost:
				boardPosts++
				in := parseSwarmPostArgs(args)
				msg, postErr := board.post(name, in)
				if postErr != nil {
					result = "post_message rejected: " + postErr.Error()
				} else {
					result = fmt.Sprintf("posted message #%d (%s) to the board%s", msg.ID, msg.Kind, board.claimTargetNote(msg))
				}
			case swarmToolRead:
				boardReads++
				unread := true
				if v, ok := args["unread"].(bool); ok {
					unread = v
				}
				since := 0
				if v, ok := args["since"].(float64); ok {
					since = int(v)
				}
				msgsGot, ledger := board.read(name, unread, since)
				result = formatBoardMessages(msgsGot, ledger, "")
			case swarmToolWait:
				boardWaits++
				secs := swarmDefaultWaitSecs
				if v, ok := args["timeout"].(float64); ok && v > 0 {
					secs = int(v)
				}
				msgsGot, ledger, note := board.wait(ctx, name, time.Duration(secs)*time.Second)
				result = formatBoardMessages(msgsGot, ledger, note)
			default:
				run.lookups++
				switch {
				case run.bytes >= deepToolBytes:
					result = "the lookup budget is spent: call " + submitFindings + " now"
				case i < len(answers) && answers[i] != "":
					result = answers[i]
				default:
					if out, ok := runLookup(ctx, tools, fn, args); ok {
						result = out
					} else {
						result = "unknown tool " + fn
					}
				}
			}

			shown := bound(result)
			run.bytes += len(shown)
			if i == len(resp.ToolCalls)-1 {
				if nudge := swarmTurnNudge(run.turns, maxTurns, boardPosts, run.lookups, board.unreadCountFromOthers(name)); nudge != "" {
					shown += "\n" + nudge
				}
			}
			msgs = append(msgs, llms.Message{Role: llms.RoleTool, ToolCallID: call.ID, Content: shown})
		}
	}

	run.forced = true
	r, err := e.forceSubmission(ctx, client, msgs, ladder, run.turns >= maxTurns, &run)
	if err != nil {
		return Result{}, err
	}
	return finish(r)
}

func parseSwarmPostArgs(args map[string]any) swarmPostInput {
	content, _ := args["content"].(string)
	kindRaw, _ := args["kind"].(string)
	pathStr, _ := args["path"].(string)
	claimID := 0
	if v, ok := args["claim_id"].(float64); ok {
		claimID = int(v)
	}
	line := 0
	if v, ok := args["line"].(float64); ok {
		line = int(v)
	}
	return swarmPostInput{
		Kind:    normalizeSwarmKind(kindRaw),
		ClaimID: claimID,
		Path:    pathStr,
		Line:    line,
		Content: content,
	}
}

func swarmTurnNudge(turn, maxTurns, posts, lookups, unread int) string {
	switch {
	case maxTurns >= 3 && turn == maxTurns-1:
		return "[Swarm note: 1 turn remains. Drop any refuted claims and call " + submitFindings + " on your next turn with every verified defect you can defend.]"
	case maxTurns >= 4 && turn == maxTurns-2:
		if unread > 0 {
			return fmt.Sprintf("[Swarm note: 2 turns remain and %d unread teammate message(s) are on the board. Call read_board, cross-check open claims in code, and prepare to call %s.]", unread, submitFindings)
		}
		return "[Swarm note: 2 turns remain. Call read_board to cross-check teammates' findings, then prepare to call " + submitFindings + ".]"
	case maxTurns >= 6 && turn >= maxTurns/2 && unread > 0:
		return fmt.Sprintf("[Swarm note: %d unread teammate message(s) are on the board. Call read_board and verify or refute at least one teammate claim in code.]", unread)
	case turn == 2 && posts == 0 && lookups > 0:
		return "[Swarm note: post a brief plan, claim, or cross-file note with post_message so teammates can coordinate and verify your leads.]"
	default:
		return ""
	}
}

// isSwarmMode reports whether this engine runs peers over a shared board.
func (e *Engine) isSwarmMode() bool {
	return e != nil && e.SwarmPeers > 0
}
