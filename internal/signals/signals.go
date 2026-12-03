// Package signals counts what people did on the reviewer's findings after merge: who resolved a
// thread, and whether the code under it then changed. It reads the forge and writes nothing, and
// what it returns is counts, never a login or a comment.
package signals

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// Source is the part of a forge the collector reads.
type Source interface {
	MergedThreadFacts(ctx context.Context, owner, repo string, last int) (*vcs.ThreadFacts, error)
	Permission(ctx context.Context, ref vcs.Ref, login string) (string, error)
}

// Cell is the evidence about one class of finding in one file.
type Cell struct {
	Path  string `json:"path"`
	Class string `json:"class"`
	// Signals is the qualifying resolutions. People and PullRequests are how many distinct
	// resolvers and pull requests they came from, which is what a floor is set on.
	Signals      int `json:"signals"`
	People       int `json:"people"`
	PullRequests int `json:"pull_requests"`
	// Fixed counts threads whose line changed after the finding. Each is evidence against ever
	// suppressing this cell.
	Fixed int `json:"fixed"`
}

// Report is the result of one read. Reason is always set, so an empty Cells says why.
type Report struct {
	PullRequests int `json:"pull_requests"`
	Threads      int `json:"threads"`

	// Each excluded thread is counted once, under the first rule that excludes it.
	NotOurs           int `json:"not_ours"`
	Unresolved        int `json:"unresolved"`
	NoResolver        int `json:"no_resolver"`
	ChangedAfter      int `json:"line_changed_after"`
	ByAuthorOrBot     int `json:"resolved_by_author_or_reviewer"`
	PermissionUnknown int `json:"permission_unreadable"`
	LowPermission     int `json:"resolver_without_write"`
	Qualifying        int `json:"qualifying"`

	// ForkThreads and ForkResolverKnown say whether the forge named a resolver on a fork's
	// threads, which a floor on distinct people depends on.
	ForkThreads       int `json:"fork_threads"`
	ForkResolverKnown int `json:"fork_resolver_known"`
	// Truncated is pull requests with more threads than one page.
	Truncated int `json:"pull_requests_truncated"`

	Cells  []Cell `json:"cells"`
	Reason string `json:"reason"`
}

// writers are the permission levels that count as a person who may judge a finding.
var writers = []string{"write", "maintain", "admin"}

// Collect reads the last pull requests merged in owner/repo and counts the qualifying signals. It
// always returns a Report, and the error is set when the read itself failed, in which case Reason
// names why nothing was counted.
func Collect(ctx context.Context, src Source, owner, repo, bot string, last int) (*Report, error) {
	facts, err := src.MergedThreadFacts(ctx, owner, repo, last)
	if err != nil {
		return &Report{Reason: readFailure(err)}, err
	}
	r := &Report{PullRequests: facts.PullRequests, Truncated: facts.Truncated}
	type key struct{ path, class string }
	type tally struct {
		cell    Cell
		people  map[string]bool
		pullReq map[int]bool
	}
	cells := map[key]*tally{}
	cell := func(f vcs.ThreadFact) *tally {
		k := key{f.Path, f.Class}
		if cells[k] == nil {
			cells[k] = &tally{cell: Cell{Path: f.Path, Class: f.Class}, people: map[string]bool{}, pullReq: map[int]bool{}}
		}
		return cells[k]
	}
	permission := map[string]string{}
	permissionErr := map[string]bool{}
	var firstPermissionErr error

	for _, f := range facts.Facts {
		r.Threads++
		if f.Fork {
			r.ForkThreads++
			if f.Resolved && f.ResolvedBy != "" {
				r.ForkResolverKnown++
			}
		}
		switch {
		case !f.Ours:
			r.NotOurs++
			continue
		case !f.Resolved:
			r.Unresolved++
			continue
		case f.ResolvedBy == "":
			r.NoResolver++
			continue
		case f.Outdated:
			r.ChangedAfter++
			cell(f).cell.Fixed++
			continue
		case vcs.SameAccount(f.ResolvedBy, f.PRAuthor) || vcs.SameAccount(f.ResolvedBy, bot):
			r.ByAuthorOrBot++
			continue
		}
		login := strings.ToLower(f.ResolvedBy)
		level, known := permission[login]
		if !known && !permissionErr[login] {
			level, err = src.Permission(ctx, vcs.Ref{Owner: owner, Repo: repo}, f.ResolvedBy)
			if err != nil {
				permissionErr[login] = true
				if firstPermissionErr == nil {
					firstPermissionErr = err
				}
			} else {
				permission[login] = level
			}
		}
		switch {
		case permissionErr[login]:
			r.PermissionUnknown++
		case !slices.Contains(writers, level):
			r.LowPermission++
		default:
			r.Qualifying++
			t := cell(f)
			t.cell.Signals++
			t.people[login] = true
			t.pullReq[f.PullRequest] = true
		}
	}

	for _, t := range cells {
		t.cell.People, t.cell.PullRequests = len(t.people), len(t.pullReq)
		r.Cells = append(r.Cells, t.cell)
	}
	slices.SortFunc(r.Cells, func(a, b Cell) int {
		return strings.Compare(a.Path+"\x00"+a.Class, b.Path+"\x00"+b.Class)
	})
	r.Reason = r.explain(firstPermissionErr)
	return r, nil
}

// explain says what happened to every thread. It is never empty, so a count of zero qualifying
// signals is told apart from nothing having been read.
func (r *Report) explain(permissionErr error) string {
	if r.PullRequests == 0 {
		return "no merged pull requests were read"
	}
	if r.Threads == 0 {
		return fmt.Sprintf("%d merged pull requests were read and none has a review thread", r.PullRequests)
	}
	parts := []string{}
	add := func(n int, what string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, what))
		}
	}
	add(r.NotOurs, "not opened by this reviewer")
	add(r.Unresolved, "unresolved")
	add(r.NoResolver, "resolved with no resolver named")
	add(r.ChangedAfter, "followed by a change to the line (counted as fixed)")
	add(r.ByAuthorOrBot, "resolved by the pull request's author or by the reviewer")
	add(r.PermissionUnknown, "resolved by someone whose permission could not be read")
	add(r.LowPermission, "resolved by someone without write permission")
	text := fmt.Sprintf("%d of %d threads qualify", r.Qualifying, r.Threads)
	if len(parts) > 0 {
		text += "; the rest: " + strings.Join(parts, ", ")
	}
	if permissionErr != nil {
		text += fmt.Sprintf("; first permission error: %v", permissionErr)
	}
	if r.Truncated > 0 {
		text += fmt.Sprintf("; %d pull requests have more threads than were read", r.Truncated)
	}
	return text
}

func readFailure(err error) string {
	switch {
	case errors.Is(err, vcs.ErrRateLimited):
		return "nothing was read: the forge is rate limiting this credential"
	case errors.Is(err, vcs.ErrReadRefused):
		return "nothing was read: the forge refused this credential a read"
	}
	return "nothing was read: " + err.Error()
}
