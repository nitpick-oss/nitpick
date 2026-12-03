package signals

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/vcs"
)

type fakeSource struct {
	facts      *vcs.ThreadFacts
	readErr    error
	levels     map[string]string
	permErr    map[string]error
	permLookup map[string]int
}

func (f *fakeSource) MergedThreadFacts(context.Context, string, string, int) (*vcs.ThreadFacts, error) {
	return f.facts, f.readErr
}

func (f *fakeSource) Permission(_ context.Context, _ vcs.Ref, login string) (string, error) {
	if f.permLookup == nil {
		f.permLookup = map[string]int{}
	}
	f.permLookup[strings.ToLower(login)]++
	if err := f.permErr[strings.ToLower(login)]; err != nil {
		return "", err
	}
	return f.levels[strings.ToLower(login)], nil
}

// ours is a resolved thread of this reviewer's that a person closed with no change to the line.
func ours(pr int, by string) vcs.ThreadFact {
	return vcs.ThreadFact{PullRequest: pr, PRAuthor: "zelda", Path: "a.go", Class: "style",
		Resolved: true, ResolvedBy: by, Ours: true, Fingerprint: "f"}
}

func collect(t *testing.T, src *fakeSource, facts ...vcs.ThreadFact) *Report {
	t.Helper()
	src.facts = &vcs.ThreadFacts{Facts: facts, PullRequests: 1}
	if src.levels == nil {
		src.levels = map[string]string{"maria": "write", "ken": "admin", "lee": "maintain", "sam": "read"}
	}
	r, err := Collect(t.Context(), src, "o", "r", "nitpick[bot]", 50)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAResolutionByThreeWritersOnThreePullRequestsIsOneCellWithThreePeople(t *testing.T) {
	r := collect(t, &fakeSource{}, ours(1, "maria"), ours(2, "ken"), ours(3, "lee"), ours(3, "maria"))

	if len(r.Cells) != 1 {
		t.Fatalf("cells = %+v, want one", r.Cells)
	}
	c := r.Cells[0]
	if c.Signals != 4 || c.People != 3 || c.PullRequests != 3 || r.Qualifying != 4 {
		t.Errorf("cell = %+v qualifying=%d, want 4 signals from 3 people on 3 pull requests", c, r.Qualifying)
	}
}

// Every way a thread can fail to count is its own number and its own words, and an empty result
// names the cause that emptied it, so zero is never one reading for several reasons.
func TestEveryWayAThreadFailsToCountIsCountedAndNamedOnItsOwn(t *testing.T) {
	notOurs := ours(1, "maria")
	notOurs.Ours = false
	unresolved := ours(1, "")
	unresolved.Resolved = false
	noResolver := ours(1, "")
	changed := ours(1, "maria")
	changed.Outdated = true
	byAuthor := ours(1, "Zelda")
	byBot := ours(1, "nitpick")
	lowPerm := ours(1, "sam")
	unknown := ours(1, "pat")

	cases := []struct {
		name   string
		fact   vcs.ThreadFact
		field  func(*Report) int
		reason string
	}{
		{"not ours", notOurs, func(r *Report) int { return r.NotOurs }, "1 not opened by this reviewer"},
		{"unresolved", unresolved, func(r *Report) int { return r.Unresolved }, "1 unresolved"},
		{"no resolver", noResolver, func(r *Report) int { return r.NoResolver }, "1 resolved with no resolver named"},
		{"line changed", changed, func(r *Report) int { return r.ChangedAfter }, "1 followed by a change to the line"},
		{"by the author", byAuthor, func(r *Report) int { return r.ByAuthorOrBot }, "1 resolved by the pull request's author or by the reviewer"},
		{"by the reviewer", byBot, func(r *Report) int { return r.ByAuthorOrBot }, "1 resolved by the pull request's author or by the reviewer"},
		{"without write", lowPerm, func(r *Report) int { return r.LowPermission }, "1 resolved by someone without write permission"},
		{"permission unreadable", unknown, func(r *Report) int { return r.PermissionUnknown }, "1 resolved by someone whose permission could not be read"},
	}
	for _, tc := range cases {
		src := &fakeSource{permErr: map[string]error{"pat": errors.New("403 from the forge")}}
		r := collect(t, src, tc.fact)

		if r.Qualifying != 0 || len(r.Cells) > 1 || tc.field(r) != 1 {
			t.Errorf("%s: qualifying=%d counted=%d cells=%d, want it excluded and counted once", tc.name, r.Qualifying, tc.field(r), len(r.Cells))
		}
		if !strings.Contains(r.Reason, "0 of 1 threads qualify") || !strings.Contains(r.Reason, tc.reason) {
			t.Errorf("%s: reason %q lacks %q", tc.name, r.Reason, tc.reason)
		}
		for _, other := range cases {
			if other.reason != tc.reason && strings.Contains(r.Reason, other.reason) {
				t.Errorf("%s: reason %q also names %q", tc.name, r.Reason, other.reason)
			}
		}
	}
}

func TestAChangedLineIsEvidenceAgainstTheCellAndNeverForIt(t *testing.T) {
	changed := ours(1, "maria")
	changed.Outdated = true

	r := collect(t, &fakeSource{}, ours(2, "maria"), changed)

	if len(r.Cells) != 1 || r.Cells[0].Signals != 1 || r.Cells[0].Fixed != 1 {
		t.Errorf("cells = %+v, want one signal and one fixed beside it", r.Cells)
	}
}

func TestEachResolverIsLookedUpOnceWhateverTheCase(t *testing.T) {
	src := &fakeSource{}

	collect(t, src, ours(1, "Maria"), ours(2, "maria"), ours(3, "MARIA"))

	if got := src.permLookup["maria"]; got != 1 {
		t.Errorf("permission looked up %d times, want once", got)
	}
}

func TestAResolverWhosePermissionCannotBeReadIsNotAskedAgainAndNamesItsError(t *testing.T) {
	src := &fakeSource{permErr: map[string]error{"pat": errors.New("the forge said no")}}

	r := collect(t, src, ours(1, "pat"), ours(2, "pat"))

	if src.permLookup["pat"] != 1 || r.PermissionUnknown != 2 || !strings.Contains(r.Reason, "the forge said no") {
		t.Errorf("lookups=%d unreadable=%d reason=%q, want one lookup, two threads, the error named", src.permLookup["pat"], r.PermissionUnknown, r.Reason)
	}
}

func TestAReadThatFailedSaysWhyInsteadOfReportingNoSignals(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{vcs.ErrRateLimited, "rate limiting"},
		{vcs.ErrReadRefused, "refused this credential a read"},
		{errors.New("connection reset"), "connection reset"},
	}
	for _, tc := range cases {
		r, err := Collect(t.Context(), &fakeSource{readErr: tc.err}, "o", "r", "nitpick", 50)

		if err == nil || !strings.Contains(r.Reason, "nothing was read") || !strings.Contains(r.Reason, tc.want) || len(r.Cells) != 0 {
			t.Errorf("%v: err=%v reason=%q, want a failure that names %q", tc.err, err, r.Reason, tc.want)
		}
	}
}

func TestNothingToReadIsToldApartFromThreadsThatDidNotQualify(t *testing.T) {
	none := &fakeSource{facts: &vcs.ThreadFacts{}}
	noThreads := &fakeSource{facts: &vcs.ThreadFacts{PullRequests: 4}}

	a, _ := Collect(t.Context(), none, "o", "r", "nitpick", 50)
	b, _ := Collect(t.Context(), noThreads, "o", "r", "nitpick", 50)

	if !strings.Contains(a.Reason, "no merged pull requests were read") {
		t.Errorf("reason %q, want no pull requests", a.Reason)
	}
	if !strings.Contains(b.Reason, "4 merged pull requests were read and none has a review thread") {
		t.Errorf("reason %q, want pull requests with no threads", b.Reason)
	}
}

func TestAForkThreadReportsWhetherTheForgeNamedItsResolver(t *testing.T) {
	named := ours(1, "maria")
	named.Fork = true
	hidden := ours(2, "")
	hidden.Fork = true

	r := collect(t, &fakeSource{}, named, hidden)

	if r.ForkThreads != 2 || r.ForkResolverKnown != 1 {
		t.Errorf("fork threads=%d resolver known=%d, want 2 and 1", r.ForkThreads, r.ForkResolverKnown)
	}
}

func TestTruncatedPullRequestsAreCountedAndNamed(t *testing.T) {
	src := &fakeSource{facts: &vcs.ThreadFacts{PullRequests: 2, Truncated: 1, Facts: []vcs.ThreadFact{ours(1, "maria")}},
		levels: map[string]string{"maria": "write"}}

	r, err := Collect(t.Context(), src, "o", "r", "nitpick", 50)

	if err != nil || r.Truncated != 1 || !strings.Contains(r.Reason, "1 pull requests have more threads than were read") {
		t.Errorf("err=%v truncated=%d reason=%q", err, r.Truncated, r.Reason)
	}
}

func TestTheReportCarriesNoLoginAndNoCommentText(t *testing.T) {
	r := collect(t, &fakeSource{}, ours(1, "maria"), ours(2, "ken"))

	raw := strings.ToLower(fmtJSON(t, r))
	for _, leaked := range []string{"maria", "ken\"", "zelda"} {
		if strings.Contains(raw, leaked) {
			t.Errorf("the report contains %q: %s", leaked, raw)
		}
	}
}

func TestCellsComeOutInPathThenClassOrderWhateverTheOrderTheyWereRead(t *testing.T) {
	a := ours(1, "maria")
	a.Path, a.Class = "b.go", "style"
	b := ours(1, "maria")
	b.Path, b.Class = "a.go", "style"
	c := ours(1, "maria")
	c.Path, c.Class = "a.go", "correctness"

	r := collect(t, &fakeSource{}, a, b, c)

	var got []string
	for _, cell := range r.Cells {
		got = append(got, cell.Path+":"+cell.Class)
	}
	if strings.Join(got, ",") != "a.go:correctness,a.go:style,b.go:style" {
		t.Errorf("cells = %v, want path then class order", got)
	}
}
