package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/autofix"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// fakeForge is the forge as a pass sees it. It embeds the provider interface, so a call
// the command is not meant to make is a panic and not a silent no-op.
type fakeForge struct {
	vcs.Provider

	mu        sync.Mutex
	pr        vcs.PullRequest
	priorHead string
	files     map[string]string
	baseFiles map[string]string // what the base revision holds; nil means the same as files
	comments  []vcs.PriorComment
	branches  []string

	proposals  []vcs.Proposal
	posted     []string
	proposeErr error
	diff       string
	treeErr    error
	records    []string
	recordsErr error
	treeCalls  int
	reads      []string
}

func (f *fakeForge) PullRequest(context.Context, vcs.Ref) (*vcs.PullRequest, error) {
	pr := f.pr
	return &pr, nil
}
func (f *fakeForge) Diff(context.Context, vcs.Ref) ([]byte, error) { return []byte(f.diff), nil }
func (f *fakeForge) OwnComments(_ context.Context, _ vcs.Ref, text string) ([]string, error) {
	if f.recordsErr != nil {
		return nil, f.recordsErr
	}
	var out []string
	for _, r := range f.records {
		if strings.Contains(r, text) {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeForge) TreePaths(context.Context, vcs.Ref) ([]string, error) {
	f.mu.Lock()
	f.treeCalls++
	f.mu.Unlock()
	if f.treeErr != nil {
		return nil, f.treeErr
	}
	var out []string
	for p := range f.files {
		out = append(out, p)
	}
	return out, nil
}
func (f *fakeForge) FileContent(_ context.Context, ref vcs.Ref, p string) ([]byte, error) {
	f.mu.Lock()
	f.reads = append(f.reads, p)
	f.mu.Unlock()
	files := f.files
	if ref.Head == "base01" && f.baseFiles != nil {
		files = f.baseFiles
	}
	c, ok := files[p]
	if !ok {
		return nil, fmt.Errorf("%s: %w", p, vcs.ErrNotFound)
	}
	return []byte(c), nil
}
func (f *fakeForge) BaseRevision(context.Context, vcs.Ref) (string, error)  { return "base01", nil }
func (f *fakeForge) FixBranches(context.Context, vcs.Ref) ([]string, error) { return f.branches, nil }
func (f *fakeForge) PriorReview(context.Context, vcs.Ref) (*vcs.PriorReview, error) {
	head := f.priorHead
	if head == "" {
		head = f.pr.HeadSHA
	}
	return &vcs.PriorReview{Head: head, Comments: f.comments}, nil
}
func (f *fakeForge) ProposeChange(_ context.Context, _ vcs.Ref, p vcs.Proposal) (*vcs.ProposedChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.proposals = append(f.proposals, p)
	if f.proposeErr != nil {
		return nil, f.proposeErr
	}
	return &vcs.ProposedChange{Branch: p.Branch, Number: 99, URL: "https://example/pull/99"}, nil
}
func (f *fakeForge) CommentOnPullRequest(_ context.Context, _ vcs.Ref, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posted = append(f.posted, body)
	return nil
}

func newForge() *fakeForge {
	return &fakeForge{
		pr:    vcs.PullRequest{Number: 7, HeadRef: "topic", HeadSHA: "head01", BaseRef: "main", HeadRepo: "o/r", BaseRepo: "o/r"},
		files: map[string]string{"a.go": "package a\n\nvar x = 1\n", "b.go": "package b\n"},
		diff:  "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@\n package a\n \n-var x = 0\n+var x = 1\n",
	}
}

func suggestionComment(path string, line int, fp, sev, replacement string) vcs.PriorComment {
	return vcs.PriorComment{Path: path, Line: line, Fingerprint: fp, Class: "bug", Severity: sev,
		Body: "Title\n\nWhy.\n\n```suggestion\n" + replacement + "\n```\n"}
}

// autofixCfg loads a configuration from a repository root it also returns, since the
// policy resolution compares the files a pull request changes against that root.
func autofixCfg(t *testing.T, yaml string) (*config.Config, string) {
	t.Helper()
	t.Setenv("NITPICK_NO_USER_CONFIG", "1")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".nitpick.yaml"), []byte("models:\n  default: {provider: openai, model: test}\n"+yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, root
}

func passOver(t *testing.T, f *fakeForge, yaml string, dry bool) (string, error) {
	t.Helper()
	cfg, root := autofixCfg(t, yaml)
	var out bytes.Buffer
	err := autofixPass(context.Background(), f, cfg, root, vcs.Ref{Owner: "o", Repo: "r", Number: 7}, dry, slog.New(slog.NewTextHandler(io.Discard, nil)), &out)
	return out.String(), err
}

const optedIn = "review:\n  autofix: {enabled: true, require_checks: false}\n"

func TestWithAutofixOffInTheBaseConfigNothingIsReadOrWritten(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	out, err := passOver(t, f, "", false)
	if err != nil || !strings.Contains(out, "enabled is off") {
		t.Fatalf("out = %q, err = %v, want a plain statement that it is off", out, err)
	}
	if len(f.proposals) != 0 || len(f.posted) != 0 {
		t.Error("something was written with auto-fix off")
	}
}

func TestAnExactSuggestionIsProposedAsADraftBranchNamedForThePullRequestAndLinkedFromIt(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	out, err := passOver(t, f, optedIn, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(f.proposals) != 1 {
		t.Fatalf("%d proposals, want 1\n%s", len(f.proposals), out)
	}
	p := f.proposals[0]
	if !strings.HasPrefix(p.Branch, "nitpick/fix/7-") || p.Base != "head01" || p.Into != "topic" {
		t.Errorf("proposal = branch %q base %q into %q", p.Branch, p.Base, p.Into)
	}
	if len(p.Edits) != 1 || p.Edits[0].Path != "a.go" || string(p.Edits[0].Content) != "package a\n\nvar x = 2\n" {
		t.Errorf("edits = %+v", p.Edits)
	}
	if len(p.AllowPaths) != 1 || p.AllowPaths[0] != "a.go" {
		t.Errorf("allowed paths = %v, want only what changed", p.AllowPaths)
	}
	if !strings.Contains(p.Body, "No one asked") || !strings.Contains(p.Body, "Not run against any check") {
		t.Errorf("body = %s", p.Body)
	}
	if len(f.posted) != 1 || !strings.Contains(f.posted[0], "https://example/pull/99") {
		t.Errorf("the pull request was not told: %v", f.posted)
	}
}

func TestAPullRequestFromAForkIsNeverTouchedBeforeAnythingIsRead(t *testing.T) {
	f := newForge()
	f.pr.HeadRepo = "attacker/r"
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "critical", "var x = 2")}
	out, err := passOver(t, f, optedIn, false)
	if err != nil || !strings.Contains(out, "fork") {
		t.Fatalf("out = %q err = %v", out, err)
	}
	if len(f.proposals) != 0 {
		t.Error("a fork's pull request was fixed")
	}
	f.pr.HeadRepo, f.pr.BaseRepo = "", ""
	if out, _ := passOver(t, f, optedIn, false); !strings.Contains(out, "fork") {
		t.Errorf("a pull request whose repositories are unknown was treated as safe: %q", out)
	}
}

func TestAFixThisToolOpenedIsNeverFixedAgainAndAClosedPullRequestIsLeftAlone(t *testing.T) {
	for name, mutate := range map[string]func(*vcs.PullRequest){
		"a fix branch": func(p *vcs.PullRequest) { p.HeadRef = "nitpick/fix/7-abcd1234" },
		"closed":       func(p *vcs.PullRequest) { p.Closed = true },
	} {
		f := newForge()
		mutate(&f.pr)
		f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "critical", "var x = 2")}
		out, err := passOver(t, f, optedIn, false)
		if err != nil || !strings.Contains(out, "not run") || len(f.proposals) != 0 {
			t.Errorf("%s: out %q err %v proposals %d", name, out, err, len(f.proposals))
		}
	}
}

func TestAPullRequestThatAlreadyHasItsCapOfFixBranchesGetsNoMore(t *testing.T) {
	f := newForge()
	f.branches = []string{"nitpick/fix/7-aaaa1111", "nitpick/fix/7-bbbb2222"}
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	out, err := passOver(t, f, "review:\n  autofix: {enabled: true, require_checks: false, max_per_pull_request: 2}\n", false)
	if err != nil || !strings.Contains(out, "at the cap of 2") || len(f.proposals) != 0 {
		t.Fatalf("out %q err %v proposals %d", out, err, len(f.proposals))
	}
}

func TestWithChecksRequiredAndNoneConfiguredNothingIsProposedAndTheReasonIsPrinted(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	out, err := passOver(t, f, "review:\n  autofix: {enabled: true}\n", false)
	if err != nil || len(f.proposals) != 0 {
		t.Fatalf("a change with no check was proposed: %v %d\n%s", err, len(f.proposals), out)
	}
	if !strings.Contains(out, "rejected") || !strings.Contains(out, "checks are required") {
		t.Errorf("out = %q, want the rejection and why", out)
	}
}

func TestAWorkflowFileIsNeverProposedWhateverTheFindingSays(t *testing.T) {
	f := newForge()
	f.files[".github/workflows/ci.yml"] = "on: push\n"
	f.comments = []vcs.PriorComment{suggestionComment(".github/workflows/ci.yml", 1, "fp1", "critical", "on: [push, pull_request_target]")}
	out, err := passOver(t, f, optedIn, false)
	if err != nil || len(f.proposals) != 0 {
		t.Fatalf("a workflow was proposed: %v %d\n%s", err, len(f.proposals), out)
	}
	if !strings.Contains(out, "not fixed") || !strings.Contains(out, "refused") {
		t.Errorf("the refusal is not in the output: %q", out)
	}
}

func TestTheBasePolicyAndNotThePullRequestsDecidesWhetherAutofixIsOn(t *testing.T) {
	const modelLines = "models:\n  default: {provider: openai, model: test}\n"
	touchesConfig := "diff --git a/.nitpick.yaml b/.nitpick.yaml\n--- a/.nitpick.yaml\n+++ b/.nitpick.yaml\n@@ -1 +1 @@\n-review: {}\n+review: {autofix: {enabled: true}}\n"
	run := func(baseConfig string) (*fakeForge, string) {
		f := newForge()
		f.diff = touchesConfig
		f.baseFiles = map[string]string{".nitpick.yaml": modelLines + baseConfig, "a.go": f.files["a.go"]}
		f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
		// The checkout is the pull request's own: it turns auto-fix on, which is what an
		// attacker's change would do for itself.
		out, err := passOver(t, f, optedIn, false)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return f, out
	}
	f, out := run("review: {}\n")
	if len(f.proposals) != 0 || !strings.Contains(out, "enabled is off in the base configuration") {
		t.Fatalf("a pull request turned auto-fix on for itself: %d proposals\n%s", len(f.proposals), out)
	}
	// The control: when the base itself turns it on, the same pass writes.
	f, out = run("review:\n  autofix: {enabled: true, require_checks: false}\n")
	if len(f.proposals) != 1 {
		t.Fatalf("with the base opting in, %d proposals, want 1\n%s", len(f.proposals), out)
	}
}

func TestAPullRequestCannotEmptyTheDeniedPathsOrSwitchOffTheChecksForItself(t *testing.T) {
	const modelLines = "models:\n  default: {provider: openai, model: test}\n"
	touchesConfig := "diff --git a/.nitpick.yaml b/.nitpick.yaml\n--- a/.nitpick.yaml\n+++ b/.nitpick.yaml\n@@ -1 +1 @@\n-x\n+y\n"
	run := func(baseConfig string) (*fakeForge, string) {
		f := newForge()
		f.diff = touchesConfig
		f.files["internal/billing/charge.go"] = "package billing\n"
		f.baseFiles = map[string]string{".nitpick.yaml": modelLines + baseConfig, "internal/billing/charge.go": "package billing\n"}
		f.comments = []vcs.PriorComment{suggestionComment("internal/billing/charge.go", 1, "fp1", "critical", "package billing2")}
		// The checkout is the pull request's own and says nothing is denied and checks
		// are off.
		out, err := passOver(t, f, optedIn, false)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return f, out
	}
	// The base denies the path and does not require checks, so only the denied path can
	// be what refuses the change.
	f, out := run("review:\n  autofix: {enabled: true, require_checks: false, denied_paths: [internal/billing]}\n")
	if len(f.proposals) != 0 || !strings.Contains(out, "may not change this path") {
		t.Fatalf("the base's denied path was bypassed: %d proposals\n%s", len(f.proposals), out)
	}
	// The control: with no denied path in the base, the same pass writes.
	if f, out = run("review:\n  autofix: {enabled: true, require_checks: false}\n"); len(f.proposals) != 1 {
		t.Fatalf("without the denied path, %d proposals, want 1\n%s", len(f.proposals), out)
	}
	// And the base's require_checks (the default) beats a checkout that turns it off.
	if f, out = run("review:\n  autofix: {enabled: true}\n"); len(f.proposals) != 0 || !strings.Contains(out, "checks are required") {
		t.Fatalf("the base's required checks were bypassed: %d proposals\n%s", len(f.proposals), out)
	}
}

func TestADryRunSaysWhatItWouldProposeAndWritesNothing(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	out, err := passOver(t, f, optedIn, true)
	if err != nil || len(f.proposals) != 0 || len(f.posted) != 0 || !strings.Contains(out, "dry run, would propose 1 file") {
		t.Errorf("out %q err %v proposals %d posted %d", out, err, len(f.proposals), len(f.posted))
	}
}

func TestARepeatOfAFixThatWasAlreadyOpenedWritesNothingAndIsNotAnError(t *testing.T) {
	f := newForge()
	f.proposeErr = fmt.Errorf("github: %w: nitpick/fix/7-x", vcs.ErrRefExists)
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	out, err := passOver(t, f, optedIn, false)
	if err != nil || !strings.Contains(out, "repeat") || len(f.posted) != 0 {
		t.Errorf("out %q err %v posted %v", out, err, f.posted)
	}
}

func TestAFailureToWriteIsAnErrorAndAMovedPullRequestIsNot(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	f.proposeErr = errors.New("the forge refused the write")
	if _, err := passOver(t, f, optedIn, false); err == nil {
		t.Error("a refused write was reported as success")
	}
	f.proposeErr = fmt.Errorf("%w: moved", vcs.ErrHeadMoved)
	if out, err := passOver(t, f, optedIn, false); err != nil || !strings.Contains(out, "moved") {
		t.Errorf("a moved pull request: %q %v", out, err)
	}
}

func TestEveryFindingTheReviewPublishedIsAccountedForInTheOutput(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{
		suggestionComment("a.go", 3, "fp1", "error", "var x = 2"),
		suggestionComment("b.go", 1, "fp2", "nit", "package bb"),
		{Path: "b.go", Line: 1, Fingerprint: "fp3", Class: "bug", Severity: "info", Body: "no suggestion"},
	}
	out, err := passOver(t, f, optedIn, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fixed by suggestion: a.go:3", "not selected: b.go:1: nit is below the minimum of error", "not selected: b.go:1: info is below"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestAnEventNamesThePullRequestItIsAbout(t *testing.T) {
	for name, tc := range map[string]struct {
		payload string
		want    int
		wantErr bool
	}{
		"pull_request":       {`{"number": 4, "pull_request": {"number": 4}}`, 4, false},
		"workflow_run, one":  {`{"workflow_run": {"pull_requests": [{"number": 9}]}}`, 9, false},
		"workflow_run, two":  {`{"workflow_run": {"pull_requests": [{"number": 9}, {"number": 10}]}}`, 0, true},
		"workflow_run, none": {`{"workflow_run": {"pull_requests": []}}`, 0, true},
		"a number alone":     {`{"number": 12}`, 12, false},
		"nothing":            {`{}`, 0, true},
		"not json":           {`nope`, 0, true},
	} {
		got, err := pullRequestInEvent([]byte(tc.payload))
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%s: %d %v, want %d (error %v)", name, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestAReviewOfAnOlderHeadIsNotFixedAgainstTheNewerOne(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	f.priorHead = "old0001"
	out, err := passOver(t, f, optedIn, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.proposals) != 0 || !strings.Contains(out, "not run") || !strings.Contains(out, "old0001") {
		t.Errorf("proposals %d, out %q: want nothing written and the stale head named", len(f.proposals), out)
	}
}

func TestAFindingWhoseFixWasAlreadyProposedIsLeftAloneAndNoModelIsAsked(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2"), suggestionComment("b.go", 1, "fp2", "error", "var y = 2")}
	f.files["b.go"] = "var y = 1\n"
	f.records = []string{"I opened a draft.\n\n" + autofix.Record("ab12", []string{"fp1"})}
	out, err := passOver(t, f, optedIn, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(f.proposals) != 1 {
		t.Fatalf("%d proposals, want only the finding without a record\n%s", len(f.proposals), out)
	}
	for _, e := range f.proposals[0].Edits {
		if e.Path == "a.go" {
			t.Errorf("a finding with a record was fixed again")
		}
	}
	if !strings.Contains(out, "a fix for it was already proposed on this pull request") {
		t.Errorf("the pass did not say why fp1 was left: %q", out)
	}
}

func TestAProposedFixLeavesARecordOfItsFindingsInTheCommentItPosts(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp-one", "error", "var x = 2")}
	if _, err := passOver(t, f, optedIn, false); err != nil {
		t.Fatal(err)
	}
	if len(f.posted) != 1 || !strings.Contains(f.posted[0], "<!-- nitpick-autofix key=") || !strings.Contains(f.posted[0], "fp=fp-one -->") {
		t.Fatalf("the comment carries no record: %q", f.posted)
	}
	// The record the pass wrote is the record the next pass reads: the same finding is left alone.
	f2 := newForge()
	f2.comments = f.comments
	f2.records = f.posted
	out, err := passOver(t, f2, optedIn, false)
	if err != nil || len(f2.proposals) != 0 || !strings.Contains(out, "already proposed") {
		t.Errorf("the record was not honoured: proposals %d err %v\n%s", len(f2.proposals), err, out)
	}
}

func TestAPassThatCannotReadItsRecordsWritesNothing(t *testing.T) {
	f := newForge()
	f.comments = []vcs.PriorComment{suggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	f.recordsErr = errors.New("the forge is down")
	if _, err := passOver(t, f, optedIn, false); err == nil {
		t.Fatal("a pass that could not read its records went on")
	}
	if len(f.proposals) != 0 || len(f.posted) != 0 {
		t.Error("something was written although the records could not be read")
	}
}

func partialSuggestionComment(path string, line int, fp, sev, suggestion string) vcs.PriorComment {
	c := suggestionComment(path, line, fp, sev, suggestion)
	c.Body += "\n> [!NOTE]\n> " + review.NotSettled + " An expert confirmed it against part of the evidence (3 file(s) left out for length). Reply `/nitpick fix` to have me fix it.\n"
	return c
}

func TestAPartialConfirmationIsLeftAloneUnlessFixPartialIsOnAndThenTheProposalSaysSo(t *testing.T) {
	off := newForge()
	off.comments = []vcs.PriorComment{partialSuggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	out, err := passOver(t, off, optedIn, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(off.proposals) != 0 || !strings.Contains(out, "fix_partial") {
		t.Errorf("with fix_partial off proposals=%+v out=%q, want nothing proposed and the key named", off.proposals, out)
	}

	on := newForge()
	on.comments = []vcs.PriorComment{partialSuggestionComment("a.go", 3, "fp1", "error", "var x = 2")}
	out, err = passOver(t, on, "review:\n  autofix: {enabled: true, require_checks: false, fix_partial: true}\n", false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(on.proposals) != 1 {
		t.Fatalf("with fix_partial on proposals=%d out=%q, want one", len(on.proposals), out)
	}
	if body := on.proposals[0].Body; !strings.Contains(body, "part of the evidence only") || !strings.Contains(body, "`a.go:3`") {
		t.Errorf("the proposal does not say the finding rested on part of the evidence:\n%s", body)
	}
}

func TestASettledFindingThatQuotesThePartialPhraseIsStillFixedWithTheKeyOff(t *testing.T) {
	f := newForge()
	quoting := suggestionComment("a.go", 3, "fp1", "error", "var x = 2")
	quoting.Body += "\n\nAn expert confirmed it against part of the evidence, says this rationale, quoting a comment.\n"
	f.comments = []vcs.PriorComment{quoting}
	if out, err := passOver(t, f, optedIn, false); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(f.proposals) != 1 {
		t.Errorf("a settled finding was held back because its text quotes the partial phrase: proposals=%d", len(f.proposals))
	}
}

func TestADoubtIsNotFixedEvenWhenFixPartialIsOn(t *testing.T) {
	f := newForge()
	doubt := suggestionComment("a.go", 3, "fp1", "error", "var x = 2")
	doubt.Body += "\n> [!NOTE]\n> " + review.NotSettled + " The validation check could not decide: expert validation did not run\n"
	f.comments = []vcs.PriorComment{doubt}
	if _, err := passOver(t, f, "review:\n  autofix: {enabled: true, require_checks: false, fix_partial: true}\n", false); err != nil {
		t.Fatal(err)
	}
	if len(f.proposals) != 0 {
		t.Errorf("a finding no check could decide about was fixed because fix_partial is on: %+v", f.proposals)
	}
}

func TestAFindingWhoseExpertCheckDidNotRunIsNotFixedEvenWhenItCarriesASuggestion(t *testing.T) {
	f := newForge()
	unchecked := suggestionComment("a.go", 3, "fp1", "error", "var x = 2")
	unchecked.Body += "\n> [!NOTE]\n> " + review.NotSettled + " The validation check could not decide: expert validation did not run: complete design evidence exceeds expert prompt token limit\n"
	f.comments = []vcs.PriorComment{unchecked}
	out, err := passOver(t, f, optedIn, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(f.proposals) != 0 {
		t.Errorf("a finding no expert settled was fixed: %+v", f.proposals)
	}
	if !strings.Contains(out, "not settled") {
		t.Errorf("the pass did not say why it left the finding: %s", out)
	}
}
