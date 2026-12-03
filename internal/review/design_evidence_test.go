package review

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestDesignEvidenceOutsideDiffPublishesOnlyInSummary(t *testing.T) {
	finding := Finding{Path: "caller.go", Line: 2, Title: "Caller violates the new contract", Rationale: "The caller retains the old argument convention.", Class: "correctness", Severity: "warning", TaskContext: &TaskContext{ID: "package:api", Text: "full source", Lines: map[string]int{"caller.go": 3}}}
	kept, discarded, unpublished := (&Engine{Config: config.Defaults()}).filterTaskAnchors([]Finding{finding}, nil)
	if len(kept) != 1 || !kept[0].SummaryOnly || kept[0].Line != 2 || len(discarded) != 0 || len(unpublished) != 0 {
		t.Fatalf("valid task source lost or moved: kept=%+v dropped=%+v unpublished=%+v", kept, discarded, unpublished)
	}
	report := &Report{Findings: kept, Counts: counts(kept), PullRequest: &vcs.PullRequest{SourceBaseURL: "https://forge.example/fork/repo/blob/head-sha"}}
	rendered := Render(report, nil, config.Defaults())
	if len(rendered.Comments) != 0 || !strings.Contains(rendered.Summary, "caller.go:2") || !strings.Contains(rendered.Summary, finding.Title) || !strings.Contains(rendered.Summary, `href="https://forge.example/fork/repo/blob/head-sha/caller.go#L2"`) {
		t.Fatalf("summary evidence became an inline anchor or disappeared: %+v", rendered)
	}
}

func TestUnsupportedTaskLocationRetainsUnpublishedClaim(t *testing.T) {
	finding := Finding{Path: "missing.go", Line: 9, Title: "Unsupported claim", Class: "correctness", Severity: "warning", TaskContext: &TaskContext{ID: "package:api", Lines: map[string]int{"caller.go": 3}}}
	kept, _, unpublished := (&Engine{Config: config.Defaults()}).filterTaskAnchors([]Finding{finding}, nil)
	if len(kept) != 0 || len(unpublished) != 1 || unpublished[0].Unresolved == "" {
		t.Fatalf("unsupported evidence silently disappeared: kept=%+v unpublished=%+v", kept, unpublished)
	}
	rendered := Render(&Report{UnpublishedModelFindings: unpublished}, nil, config.Defaults())
	if len(rendered.Comments) != 0 || !strings.Contains(rendered.Summary, "Unsupported claim") || !strings.Contains(rendered.Summary, "unsupported source locations") {
		t.Fatalf("raw evidence was lost or invented an inline location: %+v", rendered)
	}
}

func TestDesignEvidenceLinksEscapePathsAndRejectUnsafeMetadata(t *testing.T) {
	finding := Finding{Path: "src/a #?.go", Line: 7}
	report := &Report{PullRequest: &vcs.PullRequest{SourceBaseURL: "https://forge.example/fork/repo/blob/revision"}}
	location := designEvidenceLocation(report, finding)
	if !strings.Contains(location, `href="https://forge.example/fork/repo/blob/revision/src/a%20%23%3F.go#L7"`) {
		t.Fatalf("source link corrupted path: %s", location)
	}
	for _, base := range []string{"", "javascript:alert(1)", "https://user:secret@forge.example/repo"} {
		report.PullRequest.SourceBaseURL = base
		if location := designEvidenceLocation(report, finding); strings.Contains(location, "href=") || !strings.Contains(location, "src/a #?.go:7") {
			t.Fatalf("unsafe metadata produced a link or hid location: %s", location)
		}
	}
}

func TestDesignReceiptCountsOnlySuccessfulChangedSources(t *testing.T) {
	file := &diff.File{Path: "a.go"}
	report := &Report{Files: diff.Files{file}, DesignExecution: &DesignExecution{}, Plan: &bundle.Plan{Batches: []bundle.Batch{{DesignTask: "a", Entries: []bundle.Entry{{File: file}, {File: &diff.File{Path: "caller.go"}, SourceOnly: true}}}}}}
	if text := receipt(report); !strings.Contains(text, "Read 0 of 1 changed file") {
		t.Fatalf("planned task counted as read: %s", text)
	}
	report.AssessedDesignTasks = []string{"a"}
	if text := receipt(report); !strings.Contains(text, "Read 1 changed file.") {
		t.Fatalf("successful task scope was miscounted: %s", text)
	}
}

func TestDesignEvidenceRejectsUnseenRangesAfterContextMerge(t *testing.T) {
	first := Finding{Path: "caller.go", Line: 2, TaskContext: &TaskContext{ID: "a", Text: "a", Spans: map[string][]bundle.SourceSpan{"caller.go": {{Start: 2, End: 3}}}}}
	second := Finding{TaskContext: &TaskContext{ID: "b", Text: "b", Spans: map[string][]bundle.SourceSpan{"caller.go": {{Start: 5, End: 6}}}}}
	absorb(&first, second)
	engine := &Engine{Config: config.Defaults()}
	for _, test := range []struct {
		start, end int
		want       bool
	}{{2, 3, true}, {5, 6, true}, {4, 4, false}, {3, 5, false}, {1, 1, false}, {6, 7, false}} {
		first.Line, first.EndLine = test.start, test.end
		kept, _, unpublished := engine.filterTaskAnchors([]Finding{first}, nil)
		if (len(kept) == 1) != test.want || (len(unpublished) == 1) == test.want {
			t.Fatalf("range %+v: kept=%v unpublished=%v", test, kept, unpublished)
		}
	}
	if len(second.TaskContext.Spans["caller.go"]) != 1 {
		t.Fatal("merge mutated shared context")
	}
	absorb(&first, Finding{TaskContext: &TaskContext{ID: "whole", Text: "whole", Lines: map[string]int{"caller.go": 8}}})
	first.Line, first.EndLine = 3, 5
	kept, _, _ := engine.filterTaskAnchors([]Finding{first}, nil)
	if len(kept) != 1 {
		t.Fatal("whole-file evidence lost during merge")
	}
}

func TestDesignEvidenceValidatesEveryLineOfWholeFileRanges(t *testing.T) {
	engine := &Engine{Config: config.Defaults()}
	for _, test := range []struct {
		start, end int
		want       bool
	}{{1, 2, true}, {3, 0, true}, {1, 4, false}, {3, 2, false}, {0, 2, false}} {
		finding := Finding{Path: "caller.go", Line: test.start, EndLine: test.end, TaskContext: &TaskContext{ID: "whole", Lines: map[string]int{"caller.go": 3}}}
		kept, _, unpublished := engine.filterTaskAnchors([]Finding{finding}, nil)
		if (len(kept) == 1) != test.want || (len(unpublished) == 1) == test.want {
			t.Fatalf("range %+v: kept=%v unpublished=%v", test, kept, unpublished)
		}
	}
}

func TestAnUnpublishedClaimSaysWhetherAnEarlierReviewMadeIt(t *testing.T) {
	claim := func(reused bool) Finding {
		return Finding{Path: "missing.go", Line: 9, Title: "Unsupported claim", Unresolved: "outside the source", TaskContext: &TaskContext{ID: "package:api", Reused: reused}}
	}
	fresh := Render(&Report{UnpublishedModelFindings: []Finding{claim(false)}}, nil, config.Defaults()).Summary
	stored := Render(&Report{UnpublishedModelFindings: []Finding{claim(true)}}, nil, config.Defaults()).Summary
	if !strings.Contains(fresh, "made in this run") || strings.Contains(fresh, "stored answer") {
		t.Fatalf("a claim made in this run was not labelled so: %s", fresh)
	}
	if !strings.Contains(stored, "from an earlier review's stored answer") || strings.Contains(stored, "made in this run") {
		t.Fatalf("a claim served from stored progress was not labelled so: %s", stored)
	}
	replayed := Render(&Report{UnpublishedModelFindings: []Finding{claim(false)}, Notary: NotaryStatus{Mode: NotaryResumed, Replayed: 2, Live: 1}}, nil, config.Defaults()).Summary
	if !strings.Contains(replayed, "(made in this run or replayed from the notary record)") || strings.Contains(replayed, "(made in this run)") || strings.Contains(replayed, "stored answer") {
		t.Fatalf("a run that replayed notary answers claimed its claims were made now: %s", replayed)
	}
	storedInReplay := Render(&Report{UnpublishedModelFindings: []Finding{claim(true)}, Notary: NotaryStatus{Mode: NotaryResumed, Replayed: 2, Live: 1}}, nil, config.Defaults()).Summary
	if !strings.Contains(storedInReplay, "(from an earlier review's stored answer)") || strings.Contains(storedInReplay, "notary record") || strings.Contains(storedInReplay, "made in this run") {
		t.Fatalf("a stored claim in a run that also replayed notary answers lost its stored label: %s", storedInReplay)
	}
	live := Render(&Report{UnpublishedModelFindings: []Finding{claim(false)}, Notary: NotaryStatus{Mode: NotaryLive, Live: 3, Recorded: 3}}, nil, config.Defaults()).Summary
	if !strings.Contains(live, "made in this run") || strings.Contains(live, "notary record") {
		t.Fatalf("a live notary run was not labelled as made now: %s", live)
	}
}

func TestADesignClaimIsMarkedReusedOnlyWhenItsAnswerCameFromStoredProgress(t *testing.T) {
	answer := `{"findings":[{"path":"app.go","line":1,"severity":"warning","class":"correctness","title":"contract failure","rationale":"caller mismatch"}]}`
	model := &scriptedLLM{fallback: answer}
	provider := &incrementalProvider{stubProvider: stubProvider{diff: incrementalDiff}, head: "abcdef"}
	e := resumeEngine(t, model, provider)
	batch := bundle.Batch{DesignTask: "package:fixture", Assessment: "task fixture", Entries: []bundle.Entry{{File: &diff.File{Path: "app.go", Kind: diff.ChangeModified}, Content: "package app\n"}}}

	e.startProgress(&vcs.PullRequest{HeadSHA: "abcdef"}, nil)
	first, err := e.analyzeBatch(t.Context(), "Review source", "", batch, false)
	if err != nil || len(first) != 1 || first[0].TaskContext == nil {
		t.Fatalf("setup: no design claim: %v %v", first, err)
	}
	if first[0].TaskContext.Reused {
		t.Fatal("a claim the model made in this run was marked as reused")
	}

	snapshot, reusedFirst := e.progress.snapshot("abcdef")
	if len(snapshot) == 0 || reusedFirst != 0 {
		t.Fatalf("setup: the first run stored nothing to reuse, or reused something itself: %d bytes, reused %d", len(snapshot), reusedFirst)
	}
	e.startProgress(&vcs.PullRequest{HeadSHA: "abcdef"}, &vcs.PriorReview{Progress: snapshot})
	before := model.callCount()
	second, err := e.analyzeBatch(t.Context(), "Review source", "", batch, false)
	if err != nil || len(second) != 1 || second[0].TaskContext == nil {
		t.Fatalf("resumed run lost the claim: %v %v", second, err)
	}
	if !second[0].TaskContext.Reused || model.callCount() != before {
		t.Fatalf("a claim served from stored progress was not marked reused: reused=%v new calls=%d", second[0].TaskContext.Reused, model.callCount()-before)
	}

	// The same prior review, a batch whose text changed: nothing stored matches it, so the model
	// answers again and the claim is this run's, not the earlier review's.
	changed := batch
	changed.Entries = []bundle.Entry{{File: &diff.File{Path: "app.go", Kind: diff.ChangeModified}, Content: "package app\n\nvar changed = true\n"}}
	before = model.callCount()
	third, err := e.analyzeBatch(t.Context(), "Review source", "", changed, false)
	if err != nil || len(third) != 1 || third[0].TaskContext == nil {
		t.Fatalf("a changed batch lost its claim: %v %v", third, err)
	}
	if third[0].TaskContext.Reused || model.callCount() != before+1 {
		t.Fatalf("a claim the model made again was marked as reused: reused=%v new calls=%d", third[0].TaskContext.Reused, model.callCount()-before)
	}
}
