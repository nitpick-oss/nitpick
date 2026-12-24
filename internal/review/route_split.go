package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/llm"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// minSplitHunkLines is the smallest half a single oversized hunk (such as a
// large newly-added file) may be split into when halving a batch.
const minSplitHunkLines = 40

// maxSplitDepth bounds recursive halving so a persistently failing batch cannot
// fan out into an exponential tree of requests.
const maxSplitDepth = 4

// maxSplitTokenRatioPct is the largest share of the parent batch's tokens a
// single-file split child may retain before its surrounding file context is
// narrowed further.
const maxSplitTokenRatioPct = 85

// minSplitContextLines matches bundle's narrowest useful surrounding window.
const minSplitContextLines = 4

type splitDecision struct {
	Split       bool `json:"split"`
	NoReasoning bool `json:"no_reasoning,omitempty"`
}

// splittable reports whether a batch can be reviewed as two smaller ones.
// A design batch is one indivisible assessment. A lone file is divisible along
// its hunks, or inside a single large hunk once it exceeds 2*minSplitHunkLines.
func splittable(b bundle.Batch) bool {
	if b.DesignTask != "" {
		return false
	}
	switch len(b.Entries) {
	case 0:
		return false
	case 1:
		return hunkSplittable(b.Entries[0])
	}
	return true
}

// hunkSplittable reports whether an entry's diff can be divided into two
// smaller diff pieces: either between multiple hunks or within one large hunk.
// Supporting source carries no diff of its own, so there is nothing to cut.
func hunkSplittable(e bundle.Entry) bool {
	if e.SourceOnly || len(e.SourceSpans) > 0 || e.File == nil {
		return false
	}
	if len(e.File.Hunks) > 1 {
		return true
	}
	return len(e.File.Hunks) == 1 && len(e.File.Hunks[0].Lines) >= 2*minSplitHunkLines
}

// halves cuts a batch where its estimated tokens cross the midpoint, keeping
// both sides non-empty. A one-file batch is cut between its hunks instead.
func halves(b bundle.Batch) (bundle.Batch, bundle.Batch) {
	if len(b.Entries) == 1 && hunkSplittable(b.Entries[0]) {
		return halveHunks(b)
	}
	cut, sum := 0, 0
	for i, e := range b.Entries {
		if i > 0 && sum+e.Tokens > b.Tokens/2 {
			break
		}
		sum += e.Tokens
		cut = i + 1
	}
	if cut >= len(b.Entries) {
		cut = len(b.Entries) - 1
	}
	side := func(entries []bundle.Entry) bundle.Batch {
		n := bundle.Batch{Assessment: b.Assessment, Entries: entries}
		for _, e := range entries {
			n.Tokens += e.Tokens
		}
		return n
	}
	return side(b.Entries[:cut:cut]), side(b.Entries[cut:])
}

// halveHunks splits the diff of a lone file at the middle of its changed
// lines and trims each half's surrounding file context to the hunks in that
// half. If either half still exceeds maxSplitTokenRatioPct of the parent's
// tokens, surrounding context is narrowed progressively (and dropped to
// diff-only if needed) so recursive splits meaningfully shrink each request.
func halveHunks(b bundle.Batch) (bundle.Batch, bundle.Batch) {
	e := b.Entries[0]
	hunks := e.File.Hunks

	estimator := llms.DefaultTokenEstimator()
	buildSide := func(part []diff.Hunk, contextLines int, dropContent bool) bundle.Batch {
		file := *e.File
		file.Hunks = part
		entry := e
		entry.File = &file
		if dropContent {
			entry.Content = ""
			entry.Truncated = false
			entry.ContextLines = 0
		} else {
			bundle.NarrowEntry(&entry, contextLines)
		}
		entry.Tokens = estimator.EstimateTokens(bundle.Render(entry))
		return bundle.Batch{Assessment: b.Assessment, Entries: []bundle.Entry{entry}, Tokens: entry.Tokens}
	}

	var leftHunks, rightHunks []diff.Hunk
	if len(hunks) == 1 {
		l, r := splitSingleHunk(hunks[0])
		leftHunks, rightHunks = []diff.Hunk{l}, []diff.Hunk{r}
	} else {
		total := 0
		for _, h := range hunks {
			total += max(1, len(h.Lines))
		}
		cut, sum := 0, 0
		for i, h := range hunks {
			w := max(1, len(h.Lines))
			if i > 0 && sum+w > total/2 {
				break
			}
			sum += w
			cut = i + 1
		}
		if cut >= len(hunks) {
			cut = len(hunks) - 1
		}
		leftHunks, rightHunks = hunks[:cut:cut], hunks[cut:]
	}

	left := buildSide(leftHunks, 0, false)
	right := buildSide(rightHunks, 0, false)
	if b.Tokens <= 0 || max(left.Tokens, right.Tokens)*100 <= b.Tokens*maxSplitTokenRatioPct {
		return left, right
	}

	if e.HasContent() {
		width := max(left.Entries[0].ContextLines, right.Entries[0].ContextLines)
		if width <= 0 {
			width = 64
		}
		for width > minSplitContextLines && max(left.Tokens, right.Tokens)*100 > b.Tokens*maxSplitTokenRatioPct {
			width = max(minSplitContextLines, width/2)
			left = buildSide(leftHunks, width, false)
			right = buildSide(rightHunks, width, false)
		}
		if max(left.Tokens, right.Tokens)*100 > b.Tokens*maxSplitTokenRatioPct {
			left = buildSide(leftHunks, 0, true)
			right = buildSide(rightHunks, 0, true)
		}
	}
	return left, right
}

// splitSingleHunk divides one large hunk near its midpoint, preferring a blank
// or context line boundary so statements stay intact, while keeping every
// line's original line numbers and valid @@ hunk headers.
func splitSingleHunk(h diff.Hunk) (diff.Hunk, diff.Hunk) {
	mid := len(h.Lines) / 2
	cut := mid
	lo := max(minSplitHunkLines, mid-10)
	hi := min(len(h.Lines)-minSplitHunkLines, mid+10)
	for delta := 0; delta <= 10; delta++ {
		for _, idx := range []int{mid - delta, mid + delta} {
			if idx < lo || idx > hi {
				continue
			}
			prev := h.Lines[idx-1]
			if strings.TrimSpace(prev.Content) == "" || prev.Kind == diff.LineContext {
				cut = idx
				goto picked
			}
		}
	}
picked:
	left := subHunk(h, h.OldStart, h.NewStart, h.Lines[:cut:cut])
	rightOldStart := h.OldStart
	if h.OldLines > 0 {
		rightOldStart = h.OldStart + left.OldLines
	}
	rightNewStart := h.NewStart
	if h.NewLines > 0 {
		rightNewStart = h.NewStart + left.NewLines
	}
	right := subHunk(h, rightOldStart, rightNewStart, h.Lines[cut:])
	return left, right
}

func subHunk(base diff.Hunk, oldStart, newStart int, lines []diff.Line) diff.Hunk {
	var oldLines, newLines int
	for _, l := range lines {
		switch l.Kind {
		case diff.LineContext:
			oldLines++
			newLines++
		case diff.LineAdded:
			newLines++
		case diff.LineRemoved:
			oldLines++
		}
	}
	return diff.Hunk{
		OldStart: oldStart,
		OldLines: oldLines,
		NewStart: newStart,
		NewLines: newLines,
		Header:   base.Header,
		Lines:    lines,
	}
}

func (e *Engine) splitDecisionKey(c *llm.Client, base, prContext string, b bundle.Batch) string {
	if c == nil || (e.progress == nil && e.notarySess == nil) {
		return ""
	}
	if e.standingOnly != nil {
		for _, p := range b.Paths() {
			if e.standingOnly[p] {
				return ""
			}
		}
	}
	payload := prContext + "\x00" + bundle.RenderBatch(b)
	if e.progress != nil {
		return e.progress.stageKey("batch-split", c, base, payload)
	}
	data, err := json.Marshal([]any{stageProgressVersion, c.Spec, base, payload})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (e *Engine) loadSplitDecision(c *llm.Client, base, prContext string, b bundle.Batch) (splitDecision, bool) {
	key := e.splitDecisionKey(c, base, prContext, b)
	if dec, ok := loadStage[splitDecision](e.progress, key, rankAnalysis); ok {
		return dec, true
	}
	return e.notarySess.lookupSplit(key)
}

func (e *Engine) saveSplitDecision(ctx context.Context, c *llm.Client, base, prContext string, b bundle.Batch, dec splitDecision) {
	key := e.splitDecisionKey(c, base, prContext, b)
	saveStage(e.progress, key, rankAnalysis, dec)
	e.notarySess.recordSplit(ctx, key, dec)
}

// reviewHalves reviews a batch the model could not answer as two smaller
// requests, splitting again where a half fails the same way up to
// maxSplitDepth. Split children disable reasoning upfront so a parent that
// exhausted its completion budget on thinking does not repeat that waste on
// every child. Either half failing fails the batch.
func (e *Engine) reviewHalves(ctx context.Context, c *llm.Client, prContext string, b bundle.Batch) ([]Finding, error) {
	base, err := e.reviewPromptFor(c)
	if err != nil {
		return nil, err
	}
	return e.reviewHalvesDepth(ctx, c, base, prContext, b, 0, true)
}

func (e *Engine) reviewHalvesDepth(ctx context.Context, c *llm.Client, base, prContext string, b bundle.Batch, depth int, noReasoning bool) ([]Finding, error) {
	e.saveSplitDecision(ctx, c, base, prContext, b, splitDecision{Split: true, NoReasoning: noReasoning})
	left, right := halves(b)
	e.log().Warn("batch could not be answered whole; reviewing it in halves",
		"model", c.String(), "files", b.Paths(), "depth", depth+1, "tokens", b.Tokens,
		"left_tokens", left.Tokens, "right_tokens", right.Tokens)

	var all []Finding
	for _, half := range []bundle.Batch{left, right} {
		var (
			out []Finding
			err error
		)
		if dec, ok := e.loadSplitDecision(c, base, prContext, half); ok && dec.Split && depth+1 < maxSplitDepth && splittable(half) {
			e.log().Info("reusing prior split decision for half batch", "files", half.Paths(), "depth", depth+1)
			out, err = e.reviewHalvesDepth(ctx, c, base, prContext, half, depth+1, noReasoning || dec.NoReasoning)
		} else {
			// A half that is split again is described by its own halves, which
			// write to ctx's notes, and not by the attempt they replaced.
			notes := newDeepNotes()
			out, err = e.analyzeBatchWithOptions(context.WithValue(ctx, deepNotesKey{}, notes), c, base, prContext, half, false, noReasoning)
			if err != nil && llm.ShouldEscalate(err) && splittable(half) {
				if depth+1 >= maxSplitDepth {
					e.log().Warn("batch split depth limit reached; stopping recursion",
						"model", c.String(), "files", half.Paths(), "depth", depth+1, "tokens", half.Tokens)
				} else {
					notes = nil
					out, err = e.reviewHalvesDepth(ctx, c, base, prContext, half, depth+1, true)
				}
			}
			e.notes(ctx).add(notes)
		}
		if err != nil {
			return nil, err
		}
		all = append(all, out...)
	}
	return all, nil
}
