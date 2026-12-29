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
	"github.com/nitpick-oss/nitpick/internal/grounding"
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
	swarmCritiqueDigestChars   = 6000
	swarmMinDigestShare        = 400
	swarmMinRefutationChars    = 40
	swarmLivePushMaxChars      = 2400
	swarmMaxFocusFilesRendered = 20
	swarmCorroborateLineGap    = 5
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
const SwarmContractVersion = "v2"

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
		PeerAddendumExample: strings.TrimPrefix(swarmPeerAddendum("peer-1", 0, swarmDefaultPeers, 10, [][]string{{"src/auth.ts", "src/session.ts"}, {"src/handler.ts"}}, canSearch), "\n\n"),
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
// peers reviewing one batch. It tracks per-peer unread cursors and a
// live claim verification/refutation ledger so peers immediately see open,
// corroborated, and refuted claims without an orchestrator.
type swarmBoard struct {
	mu            sync.Mutex
	notify        chan struct{}
	messages      []swarmMessage
	cursors       map[string]int
	postCounts    map[string]int
	label         string
	maxPerPeer    int
	maxMsgChars   int
	loggedUpTo    int
	activePeers   atomic.Int32
	activeWorkers atomic.Int32
}

func newSwarmBoard() *swarmBoard {
	return &swarmBoard{
		notify:      make(chan struct{}),
		cursors:     map[string]int{},
		postCounts:  map[string]int{},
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
		trimmed = strings.ToValidUTF8(trimmed[:b.maxMsgChars], "") + "... [truncated]"
	}
	kind := normalizeSwarmKind(string(in.Kind))
	cleanPath := strings.TrimSpace(in.Path)

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.maxPerPeer > 0 && b.postCounts[author] >= b.maxPerPeer {
		return swarmMessage{}, fmt.Errorf("post limit reached (%d posts); read the board and call %s", b.maxPerPeer, submitFindings)
	}
	now := time.Now()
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
	// Only advance the author's read cursor when they have already seen every
	// earlier message; otherwise an early post would hide unread peer posts.
	if b.cursors[author] == msg.ID-1 {
		b.cursors[author] = msg.ID
	}
	b.broadcastLocked()
	return msg, nil
}

// resetPeer clears a peer's cursor and post count before a retry attempt so
// the fresh conversation can read all board history and post claims again.
func (b *swarmBoard) resetPeer(name string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.cursors, name)
	delete(b.postCounts, name)
}

func (b *swarmBoard) snapshotMessages() []swarmMessage {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.messages)
}

// claimTargetNote explains why a post will not update or corroborate the
// claims ledger (for example, a claim missing path/line, a missing claim_id,
// or self-verification) so the peer can correct it on the next turn.
func (b *swarmBoard) claimTargetNote(msg swarmMessage) string {
	if msg.Kind == SwarmKindClaim {
		if msg.Path == "" || msg.Line <= 0 {
			return " (note: include path and line on claim posts so peer verifications can corroborate submitted findings)"
		}
		return ""
	}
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
	if len(b.messages) > 0 && startID <= b.cursors[reader] {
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
		if m.ID > cursor && m.Author != reader && m.Kind != SwarmKindPlan {
			n++
		}
	}
	return n
}

// readUnreadSubstantive returns unread non-plan messages from other peers plus
// the current claims ledger, advancing reader's cursor so live updates can be
// pushed inline onto tool results without spending an extra read_board turn.
func (b *swarmBoard) readUnreadSubstantive(reader string, maxChars int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	cursor := b.cursors[reader]
	var fresh []swarmMessage
	for _, m := range b.messages {
		if m.ID > cursor && m.Author != reader && m.Kind != SwarmKindPlan {
			fresh = append(fresh, m)
		}
	}
	if len(fresh) == 0 {
		return ""
	}
	ledger := b.claimsLedgerLocked()
	var sb strings.Builder
	sb.WriteString("[Live board update]\n")
	delivered := 0
	lastDeliveredID := cursor
	for _, m := range fresh {
		line := formatBoardMessageLine(m) + "\n"
		if maxChars > 0 && delivered > 0 && sb.Len()+len(line) > maxChars {
			break
		}
		sb.WriteString(line)
		delivered++
		lastDeliveredID = m.ID
	}
	if delivered == len(fresh) {
		b.cursors[reader] = b.messages[len(b.messages)-1].ID
	} else {
		b.cursors[reader] = lastDeliveredID
	}
	if ledger != "" && (maxChars <= 0 || sb.Len()+len(ledger)+2 <= maxChars) {
		sb.WriteString("\n")
		sb.WriteString(ledger)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// swarmBoardSet holds one board per batch of a swarm-review run. Peers are
// named peer-1..N inside every batch, so a board shared across concurrent
// batches would let one batch's peer-1 spend another's post cap, count as a
// "different peer" verifying its namesake, and wake on the other batch's
// finish counters. Separate boards keep each batch's participants distinct,
// while the set still hands critique every batch's evidence.
type swarmBoardSet struct {
	mu     sync.Mutex
	boards []*swarmBoard
}

func newSwarmBoardSet() *swarmBoardSet { return &swarmBoardSet{} }

// open registers and returns a fresh board for one batch. The label names the
// batch by its files, which are the same on every run, so the critique digest
// does not depend on which batch's goroutine happened to register first.
func (s *swarmBoardSet) open(label string) *swarmBoard {
	b := newSwarmBoard()
	b.label = label
	s.add(b)
	return b
}

// add registers or replaces a board for b.label so superseded attempts for
// the same batch do not leave stale boards in the critique digest.
func (s *swarmBoardSet) add(b *swarmBoard) {
	if s == nil || b == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.boards {
		if existing.label == b.label && b.label != "" {
			s.boards[i] = b
			return
		}
	}
	s.boards = append(s.boards, b)
}

// swarmBatchLabel names a batch by up to three of its paths.
func swarmBatchLabel(paths []string) string {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	if len(sorted) > 3 {
		sorted = append(sorted[:3], "...")
	}
	return defang(clip(oneLine(strings.Join(sorted, ", ")), 200))
}

func (s *swarmBoardSet) snapshot() []*swarmBoard {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	boards := slices.Clone(s.boards)
	s.mu.Unlock()
	slices.SortStableFunc(boards, func(a, b *swarmBoard) int { return strings.Compare(a.label, b.label) })
	return boards
}

// clipBytes cuts s to at most n bytes, marker included, on a rune boundary.
func clipBytes(s string, n int) string {
	const marker = "..."
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:max(0, n-len(marker))], "") + marker
}

// evidenceDigest joins every batch's digest under the batch's label, because
// message and claim numbers restart at 1 on each board.
func (s *swarmBoardSet) evidenceDigest(maxChars int) string {
	boards := s.snapshot()
	switch len(boards) {
	case 0:
		return ""
	case 1:
		return boards[0].evidenceDigest(maxChars)
	}
	// Split the budget by how much each board holds, so a quiet batch does not
	// starve a busy one of room for its refutations.
	weights := make([]int, len(boards))
	total := 0
	for i, b := range boards {
		b.mu.Lock()
		weights[i] = len(b.messages)
		b.mu.Unlock()
		total += weights[i]
	}
	if total == 0 {
		return ""
	}
	// Every board gets an equal floor and the rest is split by activity, so the
	// shares add up to the budget however many boards there are.
	floor := min(swarmMinDigestShare, maxChars/len(boards))
	spare := maxChars - floor*len(boards)
	var parts []string
	for i, b := range boards {
		if weights[i] == 0 {
			continue
		}
		header := fmt.Sprintf("[Board for %s]\n", clipBytes(b.label, floor/3))
		share := floor + spare*weights[i]/total - len(header) - len("\n\n")
		if d := b.evidenceDigest(share); d != "" {
			parts = append(parts, header+d)
		}
	}
	return strings.Join(parts, "\n\n")
}

type swarmVerifiedClaim struct {
	Path      string
	Line      int
	Author    string
	Verifiers []string
}

// claimState is one claim with the distinct peers whose latest stance verified
// or refuted it. A verify counts only from a peer other than the claim's author.
type claimState struct {
	msg      swarmMessage
	verified []string
	refuted  []string
	latest   map[string]SwarmMessageKind
	authors  []string
}

// claimStatesLocked folds the board into per-claim state, in claim order,
// keeping each author's latest stance so a retracted verify does not persist.
func (b *swarmBoard) claimStatesLocked() []*claimState {
	var order []*claimState
	claims := map[int]*claimState{}
	for _, m := range b.messages {
		switch m.Kind {
		case SwarmKindClaim:
			st := &claimState{msg: m, latest: map[string]SwarmMessageKind{}}
			claims[m.ID] = st
			order = append(order, st)
		case SwarmKindVerify, SwarmKindRefute:
			st, ok := claims[m.ClaimID]
			if !ok {
				continue
			}
			if m.Kind == SwarmKindVerify && m.Author == st.msg.Author {
				continue
			}
			if _, seen := st.latest[m.Author]; !seen {
				st.authors = append(st.authors, m.Author)
			}
			st.latest[m.Author] = m.Kind
		}
	}
	for _, st := range order {
		for _, author := range st.authors {
			switch st.latest[author] {
			case SwarmKindVerify:
				st.verified = append(st.verified, author)
			case SwarmKindRefute:
				st.refuted = append(st.refuted, author)
			}
		}
	}
	return order
}

// verifiedClaims returns claims that received at least one independent peer
// verification and were not refuted without overseer confirmation.
func (b *swarmBoard) verifiedClaims() []swarmVerifiedClaim {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []swarmVerifiedClaim
	for _, st := range b.claimStatesLocked() {
		if len(st.verified) == 0 || st.msg.Path == "" || st.msg.Line <= 0 {
			continue
		}
		if len(st.refuted) > 0 && !slices.Contains(st.verified, swarmOverseerName) {
			continue
		}
		out = append(out, swarmVerifiedClaim{
			Path:      st.msg.Path,
			Line:      st.msg.Line,
			Author:    st.msg.Author,
			Verifiers: slices.Clone(st.verified),
		})
	}
	return out
}

// applyBoardCorroboration credits independent board verifiers (and the claim's
// author) onto submitted findings matching the verified claim's file and line
// span so code-backed board verifications count as multi-peer corroboration in
// deepSelect.
func applyBoardCorroboration(findings []Finding, board *swarmBoard) {
	verified := board.verifiedClaims()
	if len(verified) == 0 {
		return
	}
	for i := range findings {
		f := &findings[i]
		fPath := path.Clean(strings.ReplaceAll(f.Path, "\\", "/"))
		fEnd := lastLine(*f)
		for _, vc := range verified {
			vPath := path.Clean(strings.ReplaceAll(vc.Path, "\\", "/"))
			if fPath != vPath {
				continue
			}
			if vc.Line <= 0 || f.Line <= 0 || vc.Line < f.Line-swarmCorroborateLineGap || vc.Line > fEnd+swarmCorroborateLineGap {
				continue
			}
			f.deepAgents = union(f.deepAgents, vc.Verifiers)
			if vc.Author != "" {
				f.deepAgents = union(f.deepAgents, []string{vc.Author})
			}
		}
	}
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
	order := b.claimStatesLocked()
	if len(order) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("[Claims ledger]\n")
	for _, st := range order {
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
			st.msg.ID, state, loc, st.msg.Author,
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
		// The ledger gets at most half the budget, to leave room for the
		// refutations and verifications below it. A very small budget, from
		// roughly forty batches up, can still hold the ledger alone.
		sb.WriteString(clipBytes(defang(ledger), maxChars/2))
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
				if room := maxChars - sb.Len() - 1; len(line) > room {
					// The start of a refutation names the claim and the
					// counter-evidence; losing all of it reads as no refutation.
					if kind != SwarmKindRefute || room < swarmMinRefutationChars {
						continue
					}
					line = clipBytes(line, room)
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
// repeated drains of one batch's board log each message exactly once.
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
	return swarmToolsWithLSP(canSearch, false, schema)
}

func swarmToolsWithLSP(canSearch, canLSP bool, schema json.RawMessage) []llms.Tool {
	out := append(lookupTools(canSearch), lspNavigationTools(canLSP)...)
	out = append(out, swarmBoardTools()...)
	out = append(out, toolDef(submitFindings,
		"Finish. Submit every verified finding you can defend, or an empty list.", string(schema)))
	return out
}

func swarmPeerLens(peerIndex, peerCount int) (string, string) {
	if peerCount <= 1 {
		return "Full-PR Correctness & Security", "Audit logic, security, concurrency, error paths, and cross-file contracts across all changed files."
	}
	switch peerIndex % 4 {
	case 0:
		return "Correctness & Cross-File Contracts", "Focus on control flow, removed-line regressions, caller/callee signature contracts, return values, and silent data corruption."
	case 1:
		return "Security, Auth & Trust Boundaries", "Focus on auth/authorization bypasses, permission checks, CSRF/SSRF/XSS, injection, secrets, crypto, cache trust asymmetry, and input validation."
	case 2:
		return "Concurrency, State & Resource Lifecycles", "Focus on check-then-act/TOCTOU races, unawaited async callbacks, partial-failure state corruption, cleanup/retry loop breaks, leaks, and stale caches."
	default:
		return "Edge Cases & Adversarial Board Verifier", "Focus on boundary sentinels (nil/0/empty/-1), factual/config/tag mismatches, and aggressively cross-checking and falsifying open teammate claims on the board."
	}
}

func swarmPeerAddendum(peerName string, peerIndex, peerCount, maxTurns int, focusByPeer [][]string, canSearch bool) string {
	repoTools := "read_file(path, start_line, end_line), grep_repo(pattern, path_glob), list_files(path), goto_definition(symbol, path, line), find_references(symbol, path), and find_implementations(type_name, path)"
	if !canSearch {
		repoTools = "read_file(path, start_line, end_line) and goto_definition(symbol, path, line)"
	}
	var focusFiles []string
	if peerIndex >= 0 && peerIndex < len(focusByPeer) {
		focusFiles = focusByPeer[peerIndex]
	}
	lensName, lensDesc := swarmPeerLens(peerIndex, peerCount)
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
	if len(focusByPeer) > 1 {
		focus.WriteString("\nTeam focus map (already assigned — do NOT post a plan message):\n")
		for idx, files := range focusByPeer {
			if len(files) == 0 {
				continue
			}
			shown := files
			extra := ""
			if len(shown) > 4 {
				extra = fmt.Sprintf(" (+%d more)", len(shown)-4)
				shown = shown[:4]
			}
			clean := make([]string, len(shown))
			for j, p := range shown {
				clean[j] = defang(clip(oneLine(p), 120))
			}
			fmt.Fprintf(&focus, "- peer-%d: %s%s\n", idx+1, strings.Join(clean, ", "), extra)
		}
	}
	return fmt.Sprintf(`

## Peer Identity, Specialist Lens & Turn Budget (%s of %d)

You are %s out of %d peer reviewers sharing one asynchronous message board
for this batch of the pull request.
Specialist lens: **%s** — %s
Available repository tools: %s.
Board tools: post_message(content, kind, claim_id, path, line),
read_board(unread, since), and swarm_wait(timeout).%s
You have at most %d turns. Batch independent repository lookups AND post_message
(kind='claim' with path and line) in the same turn as soon as you spot a concrete
defect. New teammate claims and refutations appear inline as [Live board update]
blocks—inspect cited code to post kind='verify' or kind='refute' with claim_id,
and finish by calling submit_findings once.`, peerName, peerCount, peerName, peerCount, lensName, lensDesc, repoTools, focus.String(), maxTurns)
}

func swarmOverseerAddendum(workerCount, maxTurns int, allPaths []string, canSearch bool) string {
	repoTools := "read_file(path, start_line, end_line), grep_repo(pattern, path_glob), list_files(path), goto_definition(symbol, path, line), find_references(symbol, path), and find_implementations(type_name, path)"
	if !canSearch {
		repoTools = "read_file(path, start_line, end_line) and goto_definition(symbol, path, line)"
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
1. **Whole-PR high-risk sweep first (turns 1–2):** While workers begin scanning
   their assigned files, inspect the highest-risk changed production files,
   cross-file contracts, and security sinks yourself and post any concrete bugs
   you verify as kind='claim' immediately.
2. **Adjudicate incoming worker claims actively:** New worker claims appear
   inline as [Live board update] blocks. Verify each open claim in code with
   read_file / grep_repo and immediately post authoritative kind='verify' or
   kind='refute' messages with claim_id and exact file:line evidence. If workers
   are still running and no open claims have arrived yet around mid-run, use a
   short swarm_wait(timeout=8) once to catch their claims before they submit.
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

// swarmKey is the swarm's part of a batch's cache key: everything that decides
// which models answer, the overseer included, since its findings are saved too.
func (e *Engine) swarmKey(clients []*llm.Client) string {
	roster := make([]string, len(clients))
	for i, c := range clients {
		roster[i] = c.String()
	}
	overseer := ""
	if c := e.swarmOverseerClient(); c != nil {
		overseer = c.String()
	}
	return fmt.Sprintf("\x00swarm-review:%d:%s:overseer=%s", e.SwarmPeers, strings.Join(roster, ","), overseer)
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
// peers (production code files first, keeping test files out of primary focus
// when production files exist) so every production file receives dedicated
// top-to-bottom primary coverage while all peers still share the full batch.
func partitionPeerFocusFiles(b bundle.Batch, peers int) ([][]string, bool) {
	if peers <= 0 || len(b.Entries) == 0 {
		return nil, false
	}
	var prodFiles, testFiles, otherFiles []string
	for _, entry := range b.Entries {
		if entry.File == nil || entry.File.Path == "" {
			continue
		}
		p := entry.File.Path
		switch {
		case isTrivialNonCodePath(p):
			otherFiles = append(otherFiles, p)
		case isSweepExcludedPath(p):
			testFiles = append(testFiles, p)
		default:
			prodFiles = append(prodFiles, p)
		}
	}
	trivialOnly := len(prodFiles) == 0 && len(testFiles) == 0 && len(otherFiles) > 0
	var ordered []string
	switch {
	case len(prodFiles) > 0:
		ordered = prodFiles
	case len(testFiles) > 0:
		ordered = testFiles
	default:
		ordered = otherFiles
	}
	out := make([][]string, peers)
	for i, p := range ordered {
		out[i%peers] = append(out[i%peers], p)
	}
	return out, trivialOnly
}

// swarmReviewBatch runs e.SwarmPeers independent peers concurrently on one
// model over one asynchronous message board per batch.
func (e *Engine) swarmReviewBatch(ctx context.Context, client *llm.Client, msgs []llms.Message, b bundle.Batch, classes []string) (Result, deepOutcome) {
	return e.swarmReviewBatchWith(ctx, []*llm.Client{client}, msgs, b, classes)
}

// swarmReviewBatchWith runs e.SwarmPeers peers concurrently over this batch's
// own asynchronous message board, assigning peer models round-robin across
// clients so models.ensemble forms a heterogeneous multi-model swarm.
func (e *Engine) swarmReviewBatchWith(ctx context.Context, clients []*llm.Client, msgs []llms.Message, b bundle.Batch, classes []string) (Result, deepOutcome) {
	if len(clients) == 0 {
		return Result{}, deepOutcome{degraded: true}
	}
	tools := e.repositoryTools(vcs.Ref{})
	if !tools.canRead() {
		e.log().Warn("swarm-review needs a git checkout to search; reviewing from the diff alone")
		e.notes(ctx).ranWithoutTools("no git checkout to search")
		return Result{}, deepOutcome{degraded: true}
	}
	at := slices.IndexFunc(msgs, func(m llms.Message) bool { return m.Role == llms.RoleSystem })
	if at < 0 {
		e.log().Warn("swarm-review found no system prompt to extend; reviewing from the diff alone")
		e.notes(ctx).ranWithoutTools("no system prompt")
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

	rawSwarmPrompt, rawErr := prompt.SwarmReview()
	promptFor := func(c *llm.Client) string {
		if rawErr != nil {
			return msgs[at].Content
		}
		if built, err := e.reviewPromptWith(c, rawSwarmPrompt, prompt.Persona(e.Config.Persona)); err == nil {
			return built
		}
		return rawSwarmPrompt
	}
	if rawErr != nil {
		e.log().Warn("swarm-review prompt unavailable; extending default system prompt", "error", rawErr)
	}

	board := newSwarmBoard()
	board.label = swarmBatchLabel(b.Paths())
	overseerClient := e.swarmOverseerClient()
	hasOverseer := overseerClient != nil
	totalParticipants := peers
	if hasOverseer {
		totalParticipants++
	}
	board.addPeers(totalParticipants)
	board.addWorkers(peers)

	workers := deepMaxConcurrency
	if e.Config != nil && e.Config.Review.Concurrency > 0 && e.Config.Review.Concurrency < workers {
		workers = e.Config.Review.Concurrency
	}
	callCtx := withDeepCallSem(ctx, make(chan struct{}, workers))

	peerRoster := make([]string, peers)
	for i := range peers {
		peerRoster[i] = clients[i%len(clients)].String()
	}
	if hasOverseer {
		e.log().Info("starting swarm-review with board overseer",
			"workers", peers, "worker_models", peerRoster, "overseer_model", overseerClient.String())
	} else if len(clients) > 1 {
		e.log().Info("starting heterogeneous swarm-review", "workers", peers, "worker_models", peerRoster)
	}

	peerParams := func(c *llm.Client) (config.ReasoningLevel, float64, int) {
		reasoning := e.Config.Review.Deep.Reasoning
		if c.Spec.Reasoning != "" {
			reasoning = c.Spec.Reasoning
		}
		temp := e.Config.Review.Deep.Temperature
		explicitTemp := e.Config != nil && e.Config.HasExplicit("review.deep.temperature")
		if c.Spec.Temperature != nil {
			temp = *c.Spec.Temperature
			explicitTemp = true
		}
		if !explicitTemp && temp == 0 && len(clients) == 1 {
			temp = 0.2
		}
		maxTok := e.Config.Review.Deep.MaxTokens
		if c.Spec.MaxTokens > 0 {
			maxTok = c.Spec.MaxTokens
		}
		return reasoning, temp, maxTok
	}

	ge, closeGE := e.activeGrounding(tools)
	defer closeGE()
	impactText := grounding.FormatImpactBrief(e.batchImpactBrief(ctx, ge, b), nil)
	userAt := slices.IndexFunc(msgs, func(m llms.Message) bool { return m.Role == llms.RoleUser })

	results := make([]Result, peers)
	errs := make([]error, peers)
	peerClients := make([]*llm.Client, peers)
	for i := range peers {
		peerClients[i] = clients[i%len(clients)]
	}
	var overseerResult Result
	var overseerErr error
	var wg sync.WaitGroup
	runPeer := func(idx int, peerClient *llm.Client) {
		defer wg.Done()
		defer board.workerDone()
		defer board.peerDone()
		peerName := fmt.Sprintf("peer-%d", idx+1)
		reasoning, temp, maxTok := peerParams(peerClient)
		convo := slices.Clone(msgs)
		convo[at].Content = promptFor(peerClient) + swarmPeerAddendum(peerName, idx, peers, maxTurns, focusByPeer, tools.canSearch())
		if userAt >= 0 && impactText != "" {
			convo[userAt].Content += impactText
		}
		results[idx], errs[idx] = e.runSwarmPeerWith(callCtx, peerClient, peerName, convo, classes, tools, ge, board, maxTurns, reasoning, temp, maxTok)
	}
	runOverseer := func() {
		defer wg.Done()
		defer board.peerDone()
		maxTok := 0
		if e.Config != nil && e.Config.Models.Validate != nil {
			maxTok = e.Config.Models.Validate.MaxTokens
		}
		convo := slices.Clone(msgs)
		convo[at].Content = promptFor(overseerClient) + swarmOverseerAddendum(peers, maxTurns, b.Paths(), tools.canSearch())
		if userAt >= 0 && impactText != "" {
			convo[userAt].Content += impactText
		}
		overseerResult, overseerErr = e.runSwarmPeerWith(callCtx, overseerClient, swarmOverseerName, convo, classes, tools, ge, board, maxTurns, e.swarmOverseerReasoning(), e.swarmOverseerTemperature(), maxTok)
	}
	for i := range peers {
		wg.Add(1)
		go runPeer(i, peerClients[i])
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
			board.resetPeer(fmt.Sprintf("peer-%d", i+1))
			if len(clients) > 1 {
				peerClients[i] = clients[(i+1)%len(clients)]
			}
			wg.Add(1)
			go runPeer(i, peerClients[i])
		}
		if retryOverseer {
			board.resetPeer(swarmOverseerName)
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
			e.notes(ctx).agentFailed(peerName, errs[i])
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
		peerSource := peerClients[i].String()
		for j := range results[i].Findings {
			results[i].Findings[j].Source = peerSource
			results[i].Findings[j].deepAgents = union(results[i].Findings[j].deepAgents, []string{peerName})
		}
		merged.Findings = append(merged.Findings, results[i].Findings...)
	}
	if hasOverseer {
		if overseerErr != nil {
			e.log().Warn("swarm-review overseer failed; keeping peer findings", "error", overseerErr)
			e.notes(ctx).agentFailed(swarmOverseerName, overseerErr)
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
			ovSource := overseerClient.String()
			for j := range overseerResult.Findings {
				overseerResult.Findings[j].Source = ovSource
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
		e.notes(ctx).ranWithoutTools("every peer failed")
		return Result{}, deepOutcome{degraded: true}
	}
	e.notes(ctx).recordBatchAgents(finished)
	e.swarmBoards.add(board)
	applyBoardCorroboration(merged.Findings, board)
	return merged, deepOutcome{reviewed: true, degraded: degraded, board: board}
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
	maxTok int,
) (Result, error) {
	return e.runSwarmPeerWith(ctx, client, name, msgs, classes, tools, nil, board, maxTurns, reasoning, temperature, maxTok)
}

func (e *Engine) runSwarmPeerWith(
	ctx context.Context,
	client *llm.Client,
	name string,
	msgs []llms.Message,
	classes []string,
	tools *repoTools,
	ge *grounding.Verifier,
	board *swarmBoard,
	maxTurns int,
	reasoning config.ReasoningLevel,
	temperature float64,
	maxTok int,
) (Result, error) {
	ctx = llm.WithCallRole(ctx, "deep_agent")
	allowed := publishableClasses(classes, e.Config.Persona.Nitpick, e.Config.Review.Slop)
	schema, err := findingsSchemaFor(allowed, e.Config.Review.MinSeverity)
	if err != nil {
		return Result{}, err
	}
	deep := e.Config.Review.Deep
	canLSP := ge != nil && ge.Enabled() && tools.canRead()
	offered := llms.WithTools(swarmToolsWithLSP(tools.canSearch(), canLSP, schema))
	opts := client.CallOptionsWith(&temperature, reasoning)
	turnCap := deepTurnMaxTokens
	if maxTok > 0 {
		turnCap = maxTok
	}
	opts = append(opts, llms.WithMaxTokens(turnCap), offered, llms.WithToolChoiceAuto())
	submit := llms.WithToolChoiceTool(submitFindings)
	ladder := forcedSubmissionLadder(client, temperature, offered, submit, maxTok)

	var run agentRun
	boardPosts, claimPosts, boardReads, boardWaits := 0, 0, 0, 0
	finish := func(r Result) (Result, error) {
		e.log().Info("swarm-review peer finished", "peer", name, "model", client.String(), "turns", run.turns, "lookups", run.lookups,
			"posts", boardPosts, "claims", claimPosts, "reads", boardReads, "waits", boardWaits,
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
		if submitted, filed, parseErr := submittedFindings(resp.ToolCalls); filed {
			// Execute any board posts issued alongside submit_findings before
			// returning so same-turn verify/refute messages are not dropped.
			for _, call := range resp.ToolCalls {
				if call.Function == nil || call.Function.Name != swarmToolPost {
					continue
				}
				args := map[string]any{}
				if parseErr := unmarshalToolJSON(call.Function.Arguments, &args); parseErr != nil {
					e.log().Warn("same-turn board post arguments did not parse", "peer", name, "error", parseErr)
					continue
				}
				boardPosts++
				in := parseSwarmPostArgs(args)
				if in.Kind == SwarmKindClaim {
					claimPosts++
				}
				if _, postErr := board.post(name, in); postErr != nil {
					e.log().Warn("same-turn board post rejected", "peer", name, "kind", in.Kind, "error", postErr)
				}
			}
			if parseErr != nil {
				e.log().Warn("one of a peer's submit calls did not parse; keeping the others", "peer", name, "error", parseErr)
			}
			return finish(submitted)
		}
		if resp.FinishReason == llms.FinishReasonLength && hasSubmitFindingsCall(resp.ToolCalls) {
			e.log().Warn("a swarm-review peer's submission was cut off at the output cap; forcing reasoning-off submission",
				"peer", name, "turns", run.turns)
			break
		}
		msgs = append(msgs, llms.Message{Role: llms.RoleAssistant, Content: resp.Content, ToolCalls: resp.ToolCalls, Reasoning: resp.Reasoning})

		// Run independent repository lookup calls in parallel just like deep.go,
		// while executing board mutations/reads sequentially in call order.
		answers := lookupTurn(ctx, tools, resp.ToolCalls, len(resp.ToolCalls))
		readOrWaitedThisTurn := false
		for i, call := range resp.ToolCalls {
			fn, args, raw := "", map[string]any{}, ""
			if call.Function != nil {
				fn, raw = call.Function.Name, call.Function.Arguments
				_ = unmarshalToolJSON(raw, &args)
			}
			if fn == submitFindings {
				_, err := parseSubmission(raw)
				e.log().Warn("a peer's findings did not parse; asking it to send them again", "peer", name, "error", err)
				msgs = append(msgs, llms.Message{Role: llms.RoleTool, ToolCallID: call.ID,
					Content: "The findings did not parse as JSON (" + err.Error() + "). Call " + submitFindings + " again with valid JSON."})
				continue
			}

			var result string
			isLookup := false
			switch fn {
			case swarmToolPost:
				boardPosts++
				in := parseSwarmPostArgs(args)
				if in.Kind == SwarmKindClaim {
					claimPosts++
				}
				msg, postErr := board.post(name, in)
				if postErr != nil {
					result = "post_message rejected: " + postErr.Error()
				} else {
					result = fmt.Sprintf("posted message #%d (%s) to the board%s", msg.ID, msg.Kind, board.claimTargetNote(msg))
				}
			case swarmToolRead:
				boardReads++
				readOrWaitedThisTurn = true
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
				readOrWaitedThisTurn = true
				secs := swarmDefaultWaitSecs
				if v, ok := args["timeout"].(float64); ok && v > 0 {
					secs = int(v)
				}
				msgsGot, ledger, note := board.wait(ctx, name, time.Duration(secs)*time.Second)
				result = formatBoardMessages(msgsGot, ledger, note)
			default:
				isLookup = true
				run.lookups++
				switch {
				case run.bytes >= deepToolBytes:
					result = "the lookup budget is spent: call " + submitFindings + " now"
				case isGroundingTool(fn):
					if out, ok := runGroundingTool(ctx, ge, fn, args); ok {
						result = out
					} else {
						result = "unknown tool " + fn
					}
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
			if isLookup {
				run.bytes += len(shown)
			}
			if i == len(resp.ToolCalls)-1 {
				if !readOrWaitedThisTurn {
					if push := board.readUnreadSubstantive(name, swarmLivePushMaxChars); push != "" {
						shown += "\n\n" + push
					}
				}
				if nudge := swarmTurnNudge(run.turns, maxTurns, claimPosts, run.lookups, board.unreadCountFromOthers(name)); nudge != "" {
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

func swarmTurnNudge(turn, maxTurns, claims, lookups, unread int) string {
	switch {
	case maxTurns >= 3 && turn == maxTurns-1:
		return "[Swarm note: 1 turn remains. Drop any refuted claims and call " + submitFindings + " on your next turn with every verified defect you can defend.]"
	case maxTurns >= 4 && turn == maxTurns-2:
		if unread > 0 {
			return fmt.Sprintf("[Swarm note: 2 turns remain and %d unread teammate message(s) are on the board. Call read_board, cross-check open claims in code, and prepare to call %s.]", unread, submitFindings)
		}
		return "[Swarm note: 2 turns remain. Cross-check any open teammate claims in code and post verify/refute, then prepare to call " + submitFindings + ".]"
	case maxTurns >= 6 && turn >= maxTurns/2 && unread > 0:
		return fmt.Sprintf("[Swarm note: %d unread teammate message(s) are on the board. Call read_board and verify or refute at least one teammate claim in code.]", unread)
	case turn >= 2 && turn <= 4 && claims == 0 && lookups > 0:
		return "[Swarm note: if you have spotted a concrete defect, post it now with post_message(kind='claim', path, line) in the same turn as your next lookups so teammates can verify or refute it.]"
	default:
		return ""
	}
}

// isSwarmMode reports whether this engine runs peers over a shared board.
func (e *Engine) isSwarmMode() bool {
	return e != nil && e.SwarmPeers > 0
}
