package autofix

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/fix"
)

// Verdict is what the checks said about a candidate change.
type Verdict struct {
	// Ran is false when no check could be run, which is not a pass.
	Ran bool
	// Passed is true when every check ran and passed.
	Passed bool
	// Detail is what the checks printed, for a retry. It is untrusted text.
	Detail string
}

// Deps are what a pass needs from outside.
type Deps struct {
	// Read returns a file as it is at the revision the fix will be parented on.
	Read func(ctx context.Context, path string) (string, error)
	// Model rewrites files for findings. Nil means no model is available.
	Model func(ctx context.Context, r fix.Request) (fix.Result, error)
	// Agent is Model with the repository to read. It is tried once, for what Model could
	// not fix, when Policy.Agentic is set. Nil means no agent is available.
	Agent func(ctx context.Context, r fix.Request) (fix.Result, error)
	// Verify runs the checks against the candidate edits (path to new content). Nil means
	// no checks are configured.
	Verify func(ctx context.Context, edits map[string]string) (Verdict, error)
	Guards Guards
}

// Outcome says what a pass came to. Every pass has one, so that "nothing was fixed" is
// never the same output as "nothing ran".
type Outcome string

// The outcomes.
const (
	// NoneSelected: the policy chose no finding.
	NoneSelected Outcome = "none selected"
	// NothingFixable: findings were chosen and none could be fixed.
	NothingFixable Outcome = "nothing fixable"
	// Rejected: a change was made and the guards or the checks refused it.
	Rejected Outcome = "rejected"
	// Proposed: the change passed and may be written.
	Proposed Outcome = "proposed"
)

// key names a candidate within a pass.
func (c Candidate) key() string {
	return fmt.Sprintf("%s:%d:%s", c.Finding.Path, c.Finding.Line, c.Finding.Fingerprint)
}

// Item is a finding and what became of it.
type Item struct {
	Candidate Candidate
	// By is "suggestion" or "model" for a fixed finding.
	By string
	// Reason is why a finding was not fixed.
	Reason string
}

// Report is the whole account of a pass.
type Report struct {
	Outcome Outcome
	Edits   map[string]string
	// Before holds the files in Edits as they were, so what is about to be written can be
	// checked again against the guards.
	Before   map[string]string
	Fixed    []Item
	Unfixed  []Item
	Skipped  []Skip
	Attempts int
	// Checked is true when the checks ran and passed on the change in Edits.
	Checked bool
	// Why is the reason for a Rejected or NothingFixable outcome.
	Why string
}

// Run fixes the candidates it can. It makes no write: Edits is what a proposal would
// carry, and it is empty unless the Outcome is Proposed.
func Run(ctx context.Context, p Policy, cands []Candidate, skipped []Skip, d Deps) (Report, error) {
	rep := Report{Skipped: skipped, Edits: map[string]string{}}
	if err := p.Validate(); err != nil {
		return rep, err
	}
	if len(cands) == 0 {
		rep.Outcome, rep.Why = NoneSelected, "the policy selected no finding"
		return rep, nil
	}
	if d.Read == nil {
		return rep, errors.New("autofix: no way to read files")
	}

	original, pending := readFiles(ctx, d, cands, &rep)
	work := copyFiles(original)
	fixedBy := map[string]string{} // a candidate's key to what fixed it

	// First, what needs no model: the exact replacement a finding carries. The guards then
	// look at every candidate, since a change they refuse is one a suggestion made.
	considered := pending
	pending = applySuggestions(pending, work, fixedBy, &rep)
	enforce(d.Guards, original, work, fixedBy, considered, &rep)

	// Then the model, for what is left, with the checks and a bounded number of tries.
	var passed *Verdict // set when the retry loop already verified the whole change
	remaining := unfixed(pending, fixedBy)
	if len(remaining) > 0 && p.UseModel && d.Model != nil {
		var err error
		if remaining, passed, err = tryModel(ctx, p, d, remaining, original, work, fixedBy, &rep); err != nil {
			return rep, err
		}
	}
	for _, c := range remaining {
		rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: whyLeft(p, d, rep.Why)})
	}

	edits := diffEdits(original, work)
	for _, c := range cands {
		if by, ok := fixedBy[c.key()]; ok && len(edits) > 0 {
			rep.Fixed = append(rep.Fixed, Item{Candidate: c, By: by})
		}
	}
	if len(rep.Fixed) == 0 {
		rep.Outcome = NothingFixable
		if rep.Why == "" {
			rep.Why = "no selected finding could be fixed"
		}
		return rep, nil
	}

	// A change made by suggestions alone has not met the checks, and one the model made
	// has only when the retry loop ran them on the whole change.
	verdict := Verdict{}
	switch {
	case passed != nil:
		verdict = *passed
	case d.Verify != nil:
		var err error
		if verdict, err = d.Verify(ctx, edits); err != nil {
			return rep, err
		}
	}
	checked := verdict.Ran && verdict.Passed
	switch {
	case verdict.Ran && !verdict.Passed:
		return reject(rep, fmt.Sprintf("the checks failed on the change as a whole after %d model attempt(s)", rep.Attempts)), nil
	case p.ChecksRequired() && !checked:
		return reject(rep, "checks are required for an automatic fix and none could be run"), nil
	}
	rep.Outcome, rep.Edits, rep.Checked, rep.Why = Proposed, edits, checked, ""
	rep.Before = map[string]string{}
	for p := range edits {
		rep.Before[p] = original[p]
	}
	return rep, nil
}

func whyLeft(p Policy, d Deps, tried string) string {
	switch {
	case tried != "":
		return tried
	case !p.UseModel:
		return "it carries no suggestion to apply, and the model is not enabled"
	case d.Model == nil:
		return "it carries no suggestion to apply, and no fix model is configured"
	}
	return "the model produced no change for it"
}

// readFiles reads every file the candidates name. A candidate whose file cannot be read
// is unfixed here, and the rest are returned as pending.
func readFiles(ctx context.Context, d Deps, cands []Candidate, rep *Report) (map[string]string, []Candidate) {
	original := map[string]string{}
	unread := map[string]string{}
	for _, c := range cands {
		path := c.Finding.Path
		if _, ok := original[path]; ok {
			continue
		}
		if _, bad := unread[path]; bad {
			continue
		}
		content, err := d.Read(ctx, path)
		switch {
		case err != nil:
			unread[path] = fmt.Sprintf("the file could not be read: %v", err)
			continue
		case d.Guards.MaxFileBytes > 0 && len(content) > d.Guards.MaxFileBytes:
			unread[path] = fmt.Sprintf("the file is %d bytes, more than the %d an automatic fix reads", len(content), d.Guards.MaxFileBytes)
			continue
		}
		original[path] = content
	}
	var pending []Candidate
	for _, c := range cands {
		if why, bad := unread[c.Finding.Path]; bad {
			rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: why})
			continue
		}
		pending = append(pending, c)
	}
	return original, pending
}

// tryModel asks the model for the remaining candidates, up to the policy's number of
// attempts. A candidate that fails the checks is retried with what they printed. It
// returns what is still unfixed, and the verdict when the change as it now stands
// passed the checks.
func tryModel(ctx context.Context, p Policy, d Deps, remaining []Candidate, original, work, fixedBy map[string]string, rep *Report) ([]Candidate, *Verdict, error) {
	var feedback string
	for attempt := 1; attempt <= p.maxAttempts(); attempt++ {
		rep.Attempts = attempt
		cand, by, reasons, err := modelPass(ctx, d, remaining, work, feedback)
		if err != nil {
			return remaining, nil, err
		}
		if v := d.Guards.Check(original, cand); v != nil {
			// A guard is policy and not a failure to retry.
			rep.Unfixed = append(rep.Unfixed, itemsFor(remaining, "the fix was refused: "+v.Error())...)
			return nil, nil, nil
		}
		verdict := Verdict{}
		if d.Verify != nil {
			if verdict, err = d.Verify(ctx, diffEdits(original, cand)); err != nil {
				return remaining, nil, err
			}
		}
		if verdict.Ran && !verdict.Passed {
			feedback = verdict.Detail
			continue
		}
		for k, who := range by {
			fixedBy[k] = who
		}
		for path, content := range cand {
			work[path] = content
		}
		var passed *Verdict
		if verdict.Ran {
			passed = &verdict
		}
		left := unfixed(remaining, fixedBy)
		if len(left) > 0 && p.Agentic && d.Agent != nil {
			rest, v := agentPass(ctx, d, left, original, work, fixedBy, joinReasons(reasons), rep)
			if v != nil {
				passed = v
			}
			rep.Unfixed = append(rep.Unfixed, withReasons(rest, reasons, nil)...)
			return nil, passed, nil
		}
		rep.Unfixed = append(rep.Unfixed, withReasons(remaining, reasons, by)...)
		return nil, passed, nil
	}
	rep.Why = fmt.Sprintf("the checks failed after %d attempt(s)", p.maxAttempts())
	if p.Agentic && d.Agent != nil {
		rest, v := agentPass(ctx, d, remaining, original, work, fixedBy, feedback, rep)
		if len(rest) == 0 {
			rep.Why = ""
		}
		return rest, v, nil
	}
	return remaining, nil, nil
}

// joinReasons is why the model declined, as a hint for the agent that tries next.
func joinReasons(reasons map[string]string) string {
	var parts []string
	for _, why := range reasons {
		parts = append(parts, why)
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// agentPass gives what the fast pass left to an agent that reads the repository. It
// returns what is still unfixed and, when the change it made passed the checks, the
// verdict that covers the whole change.
//
// An edit to a file the agent read but the candidates did not name is accepted, since a
// defect's cause is often in another file. That file enters original and work only when
// the change is kept. The same guards and the same checks apply as to any fix, and the
// agent gets one attempt: a second would be a second chance to guess.
//
// A fix that touches other files cannot be tied to one finding, so every finding the
// agent was given and did not decline counts as fixed by it.
func agentPass(ctx context.Context, d Deps, left []Candidate, original, work, fixedBy map[string]string, feedback string, rep *Report) ([]Candidate, *Verdict) {
	files := map[string]string{}
	findings := make([]fix.Finding, 0, len(left))
	for _, c := range left {
		files[c.Finding.Path] = work[c.Finding.Path]
		findings = append(findings, c.Finding)
	}
	rep.Attempts++
	res, err := d.Agent(ctx, fix.Request{Findings: findings, Files: files, Feedback: feedback})
	if err != nil {
		rep.Why = "the investigation failed: " + err.Error()
		return left, nil
	}
	base := copyFiles(original)
	cand := copyFiles(work)
	edited := 0
	for p, content := range res.Edits {
		seen, ok := res.Seen[p]
		if !ok {
			continue
		}
		if _, have := base[p]; !have {
			base[p], cand[p] = seen, seen
		}
		if cand[p] != content {
			cand[p] = content
			edited++
		}
	}
	declined := map[string]string{}
	for _, c := range left {
		if why, ok := res.Skipped[c.Finding.Path]; ok {
			declined[c.key()] = "the agent declined: " + strings.TrimSpace(why)
		}
	}
	if edited == 0 {
		rep.Why = "the agent made no change"
		return left, nil
	}
	if v := d.Guards.Check(base, cand); v != nil {
		rep.Unfixed = append(rep.Unfixed, itemsFor(left, "the fix was refused: "+v.Error())...)
		return nil, nil
	}
	verdict := Verdict{}
	if d.Verify != nil {
		if verdict, err = d.Verify(ctx, diffEdits(base, cand)); err != nil {
			rep.Why = "the checks could not run on the agent's change: " + err.Error()
			return left, nil
		}
	}
	if verdict.Ran && !verdict.Passed {
		rep.Why = "the checks failed on the agent's change"
		return left, nil
	}
	var rest []Candidate
	for _, c := range left {
		if _, no := declined[c.key()]; no {
			rest = append(rest, c)
			continue
		}
		fixedBy[c.key()] = "agent"
	}
	for p, c := range cand {
		if _, have := original[p]; !have {
			original[p] = base[p]
		}
		work[p] = c
	}
	rep.Why = ""
	if verdict.Ran {
		return rest, &verdict
	}
	return rest, nil
}

// reject moves everything that was fixed to unfixed, with the reason, and empties Edits.
func reject(rep Report, why string) Report {
	for _, it := range rep.Fixed {
		rep.Unfixed = append(rep.Unfixed, Item{Candidate: it.Candidate, Reason: why})
	}
	rep.Fixed, rep.Edits, rep.Before, rep.Checked = nil, map[string]string{}, nil, false
	rep.Outcome, rep.Why = Rejected, why
	return rep
}

func copyFiles(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// diffEdits is the files in after that differ from before.
func diffEdits(before, after map[string]string) map[string]string {
	out := map[string]string{}
	for p, c := range after {
		if old, ok := before[p]; !ok || old != c {
			out[p] = c
		}
	}
	return out
}

func unfixed(cands []Candidate, fixedBy map[string]string) []Candidate {
	var out []Candidate
	for _, c := range cands {
		if _, ok := fixedBy[c.key()]; !ok {
			out = append(out, c)
		}
	}
	return out
}

func itemsFor(cands []Candidate, reason string) []Item {
	out := make([]Item, 0, len(cands))
	for _, c := range cands {
		out = append(out, Item{Candidate: c, Reason: reason})
	}
	return out
}

// applySuggestions applies each candidate's suggestion block to work, bottom of each file
// first so that a replacement that changes the line count does not move the lines of
// the ones above it. It returns the candidates it did not fix.
func applySuggestions(cands []Candidate, work, fixedBy map[string]string, rep *Report) []Candidate {
	byPath := map[string][]Candidate{}
	for _, c := range cands {
		byPath[c.Finding.Path] = append(byPath[c.Finding.Path], c)
	}
	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var rest []Candidate
	for _, path := range paths {
		list := byPath[path]
		sort.SliceStable(list, func(i, j int) bool { return list[i].Finding.Line > list[j].Finding.Line })
		lowest := int(^uint(0) >> 1) // the first line of the lowest span applied so far
		for _, c := range list {
			text, ok := Suggestion(c.Finding.Body)
			if !ok {
				rest = append(rest, c)
				continue
			}
			start, end := c.Finding.Line, c.Finding.Line
			if c.StartLine > 0 && c.StartLine < c.Finding.Line {
				start = c.StartLine
			}
			if end >= lowest {
				rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: ErrOverlap.Error() + ": another suggestion in this pass replaces the same lines"})
				continue
			}
			next, err := Splice(work[path], start, end, text)
			if err != nil {
				rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: "the suggestion does not fit the file: " + err.Error()})
				continue
			}
			work[path] = next
			lowest = start
			fixedBy[c.key()] = "suggestion"
		}
	}
	return rest
}

// enforce reverts changes until the guards accept what is left. A file the guards refuse
// on its own is reverted first. When every file is fine alone and the set is not, as with
// too many files or too many lines in all, the last file by name is reverted, and the
// check runs again, so the result is a change the guards accept as a whole.
func enforce(g Guards, original, work, fixedBy map[string]string, cands []Candidate, rep *Report) {
	for {
		v := g.Check(original, work)
		if v == nil {
			return
		}
		revert := map[string]string{}
		var changed []string
		for p, c := range work {
			if original[p] == c {
				continue
			}
			changed = append(changed, p)
			if one := g.Check(original, map[string]string{p: c}); one != nil {
				revert[p] = one.Error()
			}
		}
		if len(revert) == 0 && len(changed) > 0 {
			// The set is over a limit and no one file is. Candidates come most severe
			// first, so the file of the last one still standing is the one to give up.
			revert[leastSevereChanged(cands, changed, fixedBy)] = v.Error()
		}
		if len(revert) == 0 {
			return
		}
		for p := range revert {
			work[p] = original[p]
		}
		for _, c := range cands {
			if why, ok := revert[c.Finding.Path]; ok {
				if _, was := fixedBy[c.key()]; was {
					delete(fixedBy, c.key())
					rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: "the change was refused: " + why})
				}
			}
		}
	}
}

// modelPass asks the model to fix the remaining candidates and returns the files as they
// would be, which findings it changed a file for, and why it declined the others.
func modelPass(ctx context.Context, d Deps, cands []Candidate, work map[string]string, feedback string) (map[string]string, map[string]string, map[string]string, error) {
	files := map[string]string{}
	findings := make([]fix.Finding, 0, len(cands))
	for _, c := range cands {
		files[c.Finding.Path] = work[c.Finding.Path]
		findings = append(findings, c.Finding)
	}
	res, err := d.Model(ctx, fix.Request{Findings: findings, Files: files, Feedback: feedback})
	if err != nil {
		return nil, nil, nil, err
	}
	next := copyFiles(work)
	for p, content := range res.Edits {
		// A file the model was not given is not one it may change.
		if _, given := files[p]; given {
			next[p] = content
		}
	}
	by := map[string]string{}
	reasons := map[string]string{}
	for _, c := range cands {
		key := c.key()
		if edit, named := res.Edits[c.Finding.Path]; named && edit != work[c.Finding.Path] {
			by[key] = "model"
			continue
		}
		if why, ok := res.Skipped[c.Finding.Path]; ok {
			reasons[key] = "the model declined: " + strings.TrimSpace(why)
		}
	}
	return next, by, reasons, nil
}

// withReasons is the candidates the model did not fix, with why.
func withReasons(cands []Candidate, reasons, by map[string]string) []Item {
	var out []Item
	for _, c := range cands {
		if _, ok := by[c.key()]; ok {
			continue
		}
		why := reasons[c.key()]
		if why == "" {
			why = "the model produced no change for it"
		}
		out = append(out, Item{Candidate: c, Reason: why})
	}
	return out
}

// Summary is the report as text, a line for every finding that was considered.
func (r Report) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "autofix: %s", r.Outcome)
	if r.Why != "" {
		fmt.Fprintf(&b, " (%s)", r.Why)
	}
	b.WriteString("\n")
	for _, it := range r.Fixed {
		fmt.Fprintf(&b, "  fixed by %s: %s:%d\n", it.By, it.Candidate.Finding.Path, it.Candidate.Finding.Line)
	}
	for _, it := range r.Unfixed {
		fmt.Fprintf(&b, "  not fixed: %s:%d: %s\n", it.Candidate.Finding.Path, it.Candidate.Finding.Line, it.Reason)
	}
	for _, s := range r.Skipped {
		fmt.Fprintf(&b, "  not selected: %s:%d: %s\n", s.Path, s.Line, s.Reason)
	}
	return b.String()
}

// leastSevereChanged is the changed file to revert first: that of the last candidate, in
// severity order, that a fix is standing for. A file no candidate names is the last by
// name, so the choice never depends on map order.
func leastSevereChanged(cands []Candidate, changed []string, fixedBy map[string]string) string {
	in := map[string]bool{}
	for _, p := range changed {
		in[p] = true
	}
	for i := len(cands) - 1; i >= 0; i-- {
		if _, standing := fixedBy[cands[i].key()]; standing && in[cands[i].Finding.Path] {
			return cands[i].Finding.Path
		}
	}
	sort.Strings(changed)
	return changed[len(changed)-1]
}
