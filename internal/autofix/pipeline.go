package autofix

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/fix"
)

// Roles are the reviewer, implementer and critic of an agentic fix, each a function so
// that each can run on its own model and a test can play any of them.
type Roles struct {
	Review    func(ctx context.Context, r fix.Request) (fix.Diagnosis, error)
	Implement func(ctx context.Context, r fix.Request) (fix.Result, error)
	Critic    func(ctx context.Context, r fix.CritiqueRequest) (fix.Critique, error)
}

func (r *Roles) complete() bool {
	return r != nil && r.Review != nil && r.Implement != nil && r.Critic != nil
}

const (
	// maxExtraFiles bounds the files beyond the findings' own that the reviewer's
	// diagnosis can have the implementer handed up front.
	maxExtraFiles = 8
	// maxTrail bounds the lines of the trail, and maxTrailLine one line of it.
	maxTrail     = 40
	maxTrailLine = 400
)

func (r *Report) trail(format string, a ...any) {
	if len(r.Trail) >= maxTrail {
		return
	}
	line := strings.Join(strings.Fields(fmt.Sprintf(format, a...)), " ")
	if len(line) > maxTrailLine {
		line = line[:maxTrailLine] + "..."
	}
	r.Trail = append(r.Trail, line)
}

// pipeline fixes what a suggestion did not, in four steps that each check the one before:
//
//  1. The reviewer judges every finding. A finding it refutes or cannot confirm is left
//     alone with its reason, and no code is written for it.
//  2. The implementer writes a change for the confirmed ones, given the diagnosis and its
//     contract, and may add a regression test to an existing test file.
//  3. The guards and the configured checks run on the change. A failure goes back to the
//     implementer with what the checks printed.
//  4. The critic, which has not seen how the change was made, reads it against the
//     contract. It accepts, sends it back, or rejects it. The change is proposed only if
//     it accepts.
//
// There are at most Policy rounds of implementer and critic. A role that cannot run, or
// answers nothing usable, leaves the findings unfixed and does not pass the change:
// every failure here is a refusal to propose, never an acceptance.
//
// It accounts for every candidate it is given, in rep.Fixed through fixedBy or in
// rep.Unfixed, so it returns no remainder.
func pipeline(ctx context.Context, p Policy, d Deps, remaining []Candidate, original, work, fixedBy map[string]string, rep *Report) ([]Candidate, *Verdict) {
	findings := make([]fix.Finding, len(remaining))
	files := map[string]string{}
	for i, c := range remaining {
		findings[i] = c.Finding
		files[c.Finding.Path] = work[c.Finding.Path]
	}

	// 1. The reviewer.
	diag, err := d.Roles.Review(ctx, fix.Request{Findings: findings, Files: files})
	if err != nil {
		rep.Why = "the reviewer could not run: " + err.Error()
		rep.trail("reviewer: could not run: %v", err)
		rep.Unfixed = append(rep.Unfixed, itemsFor(remaining, rep.Why)...)
		return nil, nil
	}
	var confirmed []Candidate
	for i, c := range remaining {
		j := diag.For(i + 1)
		rep.trail("reviewer: %s:%d is %s: %s", c.Finding.Path, c.Finding.Line, j.Verdict, j.Reason)
		switch j.Verdict {
		case fix.Confirmed:
			confirmed = append(confirmed, c)
		case fix.Refuted:
			rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: "the reviewer found no defect: " + strings.TrimSpace(j.Reason)})
		default:
			rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: "the reviewer could not confirm the defect: " + strings.TrimSpace(j.Reason)})
		}
	}
	if len(confirmed) == 0 {
		rep.Why = "the reviewer confirmed none of the selected findings"
		return nil, nil
	}
	sub := diag.Subset(diag.ConfirmedPositions(len(remaining)))
	diagText := sub.Text(len(confirmed))
	cfindings := make([]fix.Finding, len(confirmed))
	given := map[string]string{}
	for i, c := range confirmed {
		cfindings[i] = c.Finding
		given[c.Finding.Path] = work[c.Finding.Path]
	}
	for _, path := range sub.Files(len(confirmed)) {
		readExtra(ctx, d, path, given, work)
	}

	// 2 to 4, in rounds.
	leave := func(reason string) ([]Candidate, *Verdict) {
		rep.Why = reason
		rep.Unfixed = append(rep.Unfixed, itemsFor(confirmed, reason)...)
		return nil, nil
	}
	feedback := ""
	for round := 1; round <= p.rounds(); round++ {
		rep.Attempts++
		res, err := d.Roles.Implement(ctx, fix.Request{Findings: cfindings, Files: given, Diagnosis: diagText, Feedback: feedback, AddTests: p.AddTests})
		if err != nil {
			rep.trail("round %d: the implementer could not run: %v", round, err)
			return leave("the implementer could not run: " + err.Error())
		}
		base, cand, before, edited := applyImplementation(original, work, res)
		// A decline names a finding by its number. The file that fixes a finding is often not
		// the one it points at, so a path would count a file left alone as a refusal.
		declined := map[string]string{}
		for i, c := range confirmed {
			if why, ok := res.Declined[i+1]; ok {
				declined[c.key()] = "the implementer declined: " + strings.TrimSpace(why)
			}
		}
		if edited == 0 {
			rep.trail("round %d: the implementer made no change", round)
			for _, c := range confirmed {
				why := declined[c.key()]
				if why == "" {
					why = "the implementer made no change for it"
				}
				rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: why})
			}
			rep.Why = "the implementer made no change"
			return nil, nil
		}
		if v := d.Guards.CheckTestEdits(before, cand, p.AddTests); v != nil {
			// A test it may not touch is something it can put right.
			feedback = "A rule refused your change: " + v.Error() + ". You may add lines to a test file, including to its imports. Keep every other line that is there."
			rep.trail("round %d: refused: %s", round, v.Error())
			continue
		}
		if v := d.Guards.Check(base, cand); v != nil {
			// The other guards are policy and not a failure to retry.
			rep.trail("round %d: refused: %s", round, v.Error())
			return leave("the fix was refused: " + v.Error())
		}
		changed := diffEdits(base, cand)
		verdict := Verdict{}
		if d.Verify != nil {
			if verdict, err = d.Verify(ctx, changed); err != nil {
				rep.trail("round %d: the checks could not run: %v", round, err)
				return leave("the checks could not run on the change: " + err.Error())
			}
		}
		if verdict.Ran && !verdict.Passed {
			feedback = "The checks failed on your change:\n" + verdict.Detail
			rep.trail("round %d: the checks failed: %s", round, failingLine(verdict.Detail))
			continue
		}
		checks := "No check could be run on this change, so nothing but your reading shows that it works."
		if verdict.Ran {
			checks = "The configured checks passed on this change. That shows the tests that exist pass, and not that the fix is complete."
			rep.trail("round %d: the checks passed", round)
		} else {
			rep.trail("round %d: no check could be run", round)
		}

		crit, err := d.Roles.Critic(ctx, fix.CritiqueRequest{
			Request: fix.Request{Findings: cfindings, Files: given}, Diagnosis: diagText,
			Diff: diffText(before, cand), Checks: checks, Changed: changed,
		})
		if err != nil {
			rep.trail("round %d: the critic could not run: %v", round, err)
			return leave("the critic could not run, so the change was not validated: " + err.Error())
		}
		switch {
		case crit.Accepted():
			rep.trail("round %d: the critic accepted: %s", round, crit.Reason)
			for _, c := range confirmed {
				if _, no := declined[c.key()]; no {
					rep.Unfixed = append(rep.Unfixed, Item{Candidate: c, Reason: declined[c.key()]})
					continue
				}
				fixedBy[c.key()] = "agent"
			}
			for path, content := range cand {
				if _, have := original[path]; !have {
					original[path] = base[path]
				}
				work[path] = content
			}
			rep.Why = ""
			if verdict.Ran {
				return nil, &verdict
			}
			return nil, nil
		case crit.Rejected():
			rep.trail("round %d: the critic rejected the change: %s", round, crit.Reason)
			return leave("the critic rejected the change: " + strings.TrimSpace(crit.Reason))
		}
		feedback = "The critic did not accept your change:\n" + crit.Feedback()
		rep.trail("round %d: the critic asked for changes: %s", round, crit.Reason)
	}
	return leave(fmt.Sprintf("no change was accepted in %d round(s): %s", p.rounds(), short(feedback, 300)))
}

// readExtra reads a file the reviewer named, for the implementer to be given up front. A
// path the write guards refuse is never read, since whatever is read goes to a model
// provider, and a path that does not exist or is too large is skipped.
func readExtra(ctx context.Context, d Deps, path string, given, work map[string]string) {
	if _, ok := given[path]; ok || len(given) >= maxExtraFiles+1 {
		return
	}
	if d.Guards.checkPath(path) != nil {
		return
	}
	if c, ok := work[path]; ok {
		given[path] = c
		return
	}
	c, err := d.Read(ctx, path)
	if err != nil || (d.Guards.MaxFileBytes > 0 && len(c) > d.Guards.MaxFileBytes) {
		return
	}
	given[path] = c
}

// applyImplementation lays what the implementer returned over the files as they stand.
// An edit counts only for a file the implementer was given or read, and such a file
// enters base as it was read. It returns base (the files as they were before any fix),
// cand (the files with this change), before (the files as they stood before this
// implementer) and the number of files it changed.
func applyImplementation(original, work map[string]string, res fix.Result) (base, cand, before map[string]string, edited int) {
	base, cand, before = copyFiles(original), copyFiles(work), copyFiles(work)
	for p, content := range res.Edits {
		seen, ok := res.Seen[p]
		if !ok {
			continue
		}
		if _, have := base[p]; !have {
			base[p], cand[p], before[p] = seen, seen, seen
		}
		if cand[p] != content {
			cand[p] = content
			edited++
		}
	}
	return base, cand, before, edited
}

// diffText is the implementer's change as unified diffs, in path order.
func diffText(before, after map[string]string) string {
	var paths []string
	for p, c := range after {
		if before[p] != c {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(fix.UnifiedDiff(p, before[p], after[p]))
	}
	return b.String()
}

// short is s on one line, cut to n bytes.
func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "..."
	}
	return s
}

// failingLine is the first line of check output that names a failure, or the first line at
// all, so the trail says why a round failed.
func failingLine(detail string) string {
	first := ""
	for _, line := range strings.Split(detail, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if first == "" {
			first = t
		}
		if l := strings.ToLower(t); strings.Contains(l, "fail") || strings.Contains(l, "error") || strings.Contains(l, "undefined") || strings.Contains(l, "panic") {
			return short(t, 160)
		}
	}
	return short(first, 160)
}
