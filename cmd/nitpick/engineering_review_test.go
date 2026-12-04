package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/review"
	"github.com/nitpick-oss/nitpick/internal/standards"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestEngineeringReviewHonorsTheAcceptedSkipMarkers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		explicit bool
		markers  []string
		body     string
		wantSkip bool
	}{
		{"configured profile", false, []string{"[skip nitpick]"}, "Already reviewed. [skip nitpick]", true},
		{"explicit profile", true, []string{"[skip custom]"}, "Already reviewed. [skip custom]", true},
		{"markers disabled", false, nil, "[skip nitpick]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Review.SkipMarkers = tc.markers
			if !tc.explicit {
				cfg.Practices.Profile = "engineering"
			}
			policy := &engineeringReviewPolicy{source: fixedPolicy{cfg: cfg}, explicit: tc.explicit}
			accepted, _, err := policy.ResolvePolicy(t.Context(), vcs.Ref{}, nil, []string{config.FileName})
			if err != nil || accepted == nil {
				t.Fatalf("accepted policy: %v, %v", accepted, err)
			}
			if got := skipReason(&vcs.PullRequest{Body: tc.body}, false, accepted.Review.SkipMarkers); (got != "") != tc.wantSkip {
				t.Fatalf("skip reason = %q, want skip %v: the engineering profile must preserve the accepted operator policy", got, tc.wantSkip)
			}
		})
	}
}

func TestUnknownSelectedAnalyzerCannotProveNoApplicablePaths(t *testing.T) {
	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"golangci-lnit"}
	check := reviewAnalyzerCheck([]standards.File{{Path: "app.go", Src: []byte("package app\n")}}, &review.Report{}, cfg)
	if check.State != practices.Unavailable {
		t.Fatalf("unknown analyzer was treated as completed or inapplicable: %+v", check)
	}
	cfg.Linters.Enabled = []string{"ruff"}
	check = reviewAnalyzerCheck([]standards.File{{Path: "app.go", Src: []byte("package app\n")}}, &review.Report{}, cfg)
	if check.State != practices.NotApplicable {
		t.Fatalf("known Python analyzer over Go paths should be inapplicable: %+v", check)
	}
}

// A dependency bump edits go.mod and go.sum and nothing else. Treating its
// go.mod as a boundary change left the required design-boundaries check
// unavailable, which failed #188 with "the review did not complete" on a pull
// request that contained no Go.
func TestADependencyBumpIsNotAGoBoundaryChange(t *testing.T) {
	line := func(kind diff.LineKind, s string) diff.Line { return diff.Line{Kind: kind, Content: s} }
	manifest := func(path string, lines ...diff.Line) *diff.File {
		return &diff.File{Path: path, Kind: diff.ChangeModified, Hunks: []diff.Hunk{{Lines: lines}}}
	}
	bump := manifest("go.mod", line(diff.LineRemoved, "\tgolang.org/x/mod v0.41.0"), line(diff.LineAdded, "\tgolang.org/x/mod v0.42.0"))
	sums := manifest("go.sum", line(diff.LineAdded, "golang.org/x/mod v0.42.0 h1:abc="))

	for _, tc := range []struct {
		name  string
		files diff.Files
		want  bool
	}{
		{"bump and checksums", diff.Files{bump, sums}, false},
		{"module renamed", diff.Files{manifest("go.mod", line(diff.LineAdded, "module example.com/new"))}, true},
		{"replace added", diff.Files{manifest("go.mod", line(diff.LineAdded, "replace a => ../a"))}, true},
		{"go source", diff.Files{bump, &diff.File{Path: "app.go", Kind: diff.ChangeModified}}, true},
		{"manifest renamed away", diff.Files{{Path: "x.txt", OldPath: "sub/go.mod", Kind: diff.ChangeRenamed}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := goBoundaryChange(tc.files); got != tc.want {
				t.Fatalf("goBoundaryChange = %v, want %v", got, tc.want)
			}
		})
	}
}

// A push that moves nothing narrows the re-read set to zero files. The required
// design-boundaries check then saw an empty change, stayed unavailable, and
// failed the review of a release pull request that holds only a changelog and
// a manifest, on every run after the first.
func TestAnIncrementalRunWithNoReReadFilesStillJudgesTheWholeChange(t *testing.T) {
	unavailable := func() practices.Check {
		return practices.Check{ID: "design-boundaries", State: practices.Unavailable, Reason: "configured Go boundary rules have no Go source to inspect", Required: true}
	}
	doc := &diff.File{Path: "CHANGELOG.md", Kind: diff.ChangeModified}
	goSrc := &diff.File{Path: "app.go", Kind: diff.ChangeModified}

	for _, tc := range []struct {
		name   string
		change diff.Files
		want   practices.State
	}{
		{"whole change holds no Go", diff.Files{doc}, practices.NotApplicable},
		{"whole change holds Go", diff.Files{doc, goSrc}, practices.Unavailable},
		{"no diff was read at all", nil, practices.Unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := unavailable()
			relaxBoundaries(&check, tc.change)
			if check.State != tc.want {
				t.Fatalf("state = %s, want %s", check.State, tc.want)
			}
		})
	}
}

// The analyzer check asks bundle.Skip.Ordinary like the other readers of the planner's skips, so a
// generated, binary or no-anchor skip no longer marks linters partial (#417). The check already
// accounts for every changed file on its own, and the linters skip a binary or no-added-line file
// for the reason the planner did. Every reason is pinned, so moving one is a decision about
// practices evidence. A partial row must say which skip made it partial, and a complete row must
// be complete and not merely not partial, so silence here is the check saying it finished.
func TestAnalyzerCoverageGoesPartialOnlyForASkipThatLeftAChangeUnread(t *testing.T) {
	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"golangci-lint"}
	files := []standards.File{{Path: "app.go", Src: []byte("package app\n")}}
	for _, tc := range []struct {
		reason  string
		partial bool
	}{
		{bundle.ReasonIgnored, false}, {bundle.ReasonDeleted, false},
		{bundle.ReasonGenerated, false}, {bundle.ReasonBinary, false}, {bundle.ReasonNoChanges, false},
		{bundle.ReasonFileLimit, true}, {bundle.ReasonUnavailable, true}, {bundle.ReasonTooLarge, true},
		{bundle.ReasonOverBudget, true}, {bundle.ReasonNotText, true},
	} {
		ran := []review.LinterStatus{{Linter: "golangci-lint", Outcome: review.LinterRan}}
		report := &review.Report{Linters: ran, Plan: &bundle.Plan{Skipped: []bundle.Skip{{Path: "x", Reason: tc.reason}}}}
		base := reviewAnalyzerCheck(files, &review.Report{Linters: ran}, cfg)
		if base.State == practices.Partial {
			t.Fatalf("setup: the check is already partial without a skip: %+v", base)
		}
		got := reviewAnalyzerCheck(files, report, cfg)
		switch {
		case tc.partial && (got.State != practices.Partial || got.Reason != tc.reason):
			t.Errorf("a skip for %q: state %v reason %q, want partial because of that skip", tc.reason, got.State, got.Reason)
		case !tc.partial && got.State != practices.Completed:
			t.Errorf("a skip for %q: state %v, want completed", tc.reason, got.State)
		}
	}
}

// The design profile packs its own plan, and a packing limit there is not a linter gap. The guard is
// pinned beside the rule it limits, with the one reason that would otherwise make the check partial.
func TestAnalyzerCoverageIgnoresThePlanUnderTheDesignProfile(t *testing.T) {
	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"golangci-lint"}
	files := []standards.File{{Path: "app.go", Src: []byte("package app\n")}}
	report := &review.Report{
		Linters:         []review.LinterStatus{{Linter: "golangci-lint", Outcome: review.LinterRan}},
		Plan:            &bundle.Plan{Skipped: []bundle.Skip{{Path: "x", Reason: bundle.ReasonFileLimit}}},
		DesignExecution: &review.DesignExecution{},
	}
	if got := reviewAnalyzerCheck(files, report, cfg); got.State != practices.Completed {
		t.Fatalf("a design-profile packing limit marked linters %v: %+v", got.State, got)
	}
}

func binarySkipReport(file string) *review.Report {
	return &review.Report{
		Linters: []review.LinterStatus{{Linter: "golangci-lint", Outcome: review.LinterRan}},
		Plan:    &bundle.Plan{Skipped: []bundle.Skip{{Path: file, Reason: bundle.ReasonBinary}}},
	}
}

func binaryCoverageConfig() *config.Config {
	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"golangci-lint"}
	return cfg
}

// A file git marks binary (a .gitattributes "binary" or "-diff", or a NUL byte) that an analyzer
// reads by extension was never offered to one. It is a gap, and the row names the file (#428).
func TestALintableFileGitMarksBinaryIsReportedAsAGapInTheAnalyzerCheck(t *testing.T) {
	files := []standards.File{{Path: "app.go", Src: []byte("package app\n")}}
	got := reviewAnalyzerCheck(files, binarySkipReport("gen/table.go"), binaryCoverageConfig())

	if got.State != practices.Partial {
		t.Fatalf("state %v, want partial: %+v", got.State, got)
	}
	want := practices.Target{Kind: practices.FileTarget, ID: "gen/table.go"}
	if !slices.ContainsFunc(got.Omitted, func(o practices.Omission) bool { return o.Target == want }) {
		t.Fatalf("the binary file is not among the omissions: %+v", got.Omitted)
	}
	if !slices.Contains(got.Planned, want) {
		t.Fatalf("the binary file is not among the planned targets: %+v", got.Planned)
	}
}

// The case #423 fixed stays fixed: a picture is binary and no analyzer reads it, so it is no gap.
func TestABinaryFileNoAnalyzerReadsIsNotAGapInTheAnalyzerCheck(t *testing.T) {
	files := []standards.File{{Path: "app.go", Src: []byte("package app\n")}}
	got := reviewAnalyzerCheck(files, binarySkipReport("docs/logo.png"), binaryCoverageConfig())
	if got.State != practices.Completed || len(got.Omitted) != 0 {
		t.Fatalf("a picture made the check %v with omissions %+v", got.State, got.Omitted)
	}
}

// A binary file the check had already counted as examined is moved to the omissions, and it is
// planned once, so the row does not both claim and disclaim it.
func TestABinaryLintableFileCountedAsExaminedMovesToTheOmissionsAndIsPlannedOnce(t *testing.T) {
	files := []standards.File{{Path: "gen/table.go", Src: []byte("package gen\n")}}
	got := reviewAnalyzerCheck(files, binarySkipReport("gen/table.go"), binaryCoverageConfig())

	target := practices.Target{Kind: practices.FileTarget, ID: "gen/table.go"}
	if slices.Contains(got.Examined, target) {
		t.Errorf("the binary file is still counted as examined: %+v", got.Examined)
	}
	n := 0
	for _, p := range got.Planned {
		if p == target {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the file is planned %d times, want once: %+v", n, got.Planned)
	}
	if len(got.Omitted) != 1 {
		t.Errorf("%d omissions, want one: %+v", len(got.Omitted), got.Omitted)
	}
}

// Under the design profile the plan is a packing plan, so its skips say nothing about the linters.
func TestABinarySkipUnderTheDesignProfileIsNotAnAnalyzerGap(t *testing.T) {
	files := []standards.File{{Path: "app.go", Src: []byte("package app\n")}}
	report := binarySkipReport("gen/table.go")
	report.DesignExecution = &review.DesignExecution{}
	if got := reviewAnalyzerCheck(files, report, binaryCoverageConfig()); got.State != practices.Completed {
		t.Fatalf("a design-profile binary skip marked linters %v: %+v", got.State, got)
	}
}

// Only binary is a gap for a lintable path. An ignored, deleted, generated or no-change file is
// skipped by the linters for the reason the planner skipped it, so it stays no gap.
func TestOnlyABinarySkipMakesALintablePathAGapInTheAnalyzerCheck(t *testing.T) {
	files := []standards.File{{Path: "app.go", Src: []byte("package app\n")}}
	for _, reason := range []string{bundle.ReasonIgnored, bundle.ReasonDeleted, bundle.ReasonGenerated, bundle.ReasonNoChanges} {
		report := binarySkipReport("gen/table.go")
		report.Plan.Skipped[0].Reason = reason
		if got := reviewAnalyzerCheck(files, report, binaryCoverageConfig()); got.State != practices.Completed || len(got.Omitted) != 0 {
			t.Errorf("a %q skip of a .go file made the check %v with omissions %+v", reason, got.State, got.Omitted)
		}
	}
}

// A row for analyzers that were off, not selected or unknown makes no coverage claim, so a binary
// file does not turn it into a gap: its own reason is the answer, and a required check must not fail
// for analyzers the repository switched off.
func TestABinaryLintableFileDoesNotOverrideAnAnalyzerRowThatMakesNoCoverageClaim(t *testing.T) {
	files := []standards.File{{Path: "app.go", Src: []byte("package app\n")}}
	for name, tc := range map[string]struct {
		configure func(*config.Config)
		want      practices.State
	}{
		"analyzers off": {func(c *config.Config) { c.Linters.Mode = config.LinterOff }, practices.NotSelected},
		"none enabled":  {func(c *config.Config) { c.Linters.Enabled = nil }, practices.NotSelected},
		"unknown analyzer": {func(c *config.Config) {
			c.Linters.Enabled = []string{"nonesuch"}
		}, practices.Unavailable},
	} {
		cfg := binaryCoverageConfig()
		tc.configure(cfg)
		report := binarySkipReport("gen/table.go")
		if name == "none enabled" {
			report.Linters = nil
		}
		got := reviewAnalyzerCheck(files, report, cfg)
		if got.State != tc.want {
			t.Errorf("%s: state %v (%q), want %v", name, got.State, got.Reason, tc.want)
		}
		if len(got.Omitted) != 0 {
			t.Errorf("%s: the row disclaims a file it never claimed to cover: %+v", name, got.Omitted)
		}
	}
}

// With nothing else for an analyzer to read, the row said not applicable; a binary file an
// analyzer would have read makes it a gap, because the claim "nothing here is readable" is false.
func TestABinaryLintableFileMakesANotApplicableRowAGap(t *testing.T) {
	files := []standards.File{{Path: "README.md", Src: []byte("# x\n")}}
	if base := reviewAnalyzerCheck(files, &review.Report{Linters: []review.LinterStatus{{Linter: "golangci-lint", Outcome: review.LinterRan}}}, binaryCoverageConfig()); base.State != practices.NotApplicable {
		t.Fatalf("setup: the row is %v, want not applicable", base.State)
	}
	if got := reviewAnalyzerCheck(files, binarySkipReport("gen/table.go"), binaryCoverageConfig()); got.State != practices.Partial {
		t.Fatalf("state %v, want partial: %+v", got.State, got)
	}
}

func TestTheBinaryGapSaysHowToAcceptItBecauseAnExceptionCannotClearAnOmission(t *testing.T) {
	files := []standards.File{{Path: "app.go", Src: []byte("package app\n")}}
	got := reviewAnalyzerCheck(files, binarySkipReport("gen/table.go"), binaryCoverageConfig())
	if len(got.Omitted) != 1 || !strings.Contains(got.Omitted[0].Reason, "review.ignore") {
		t.Fatalf("the omission does not name review.ignore: %+v", got.Omitted)
	}
}
