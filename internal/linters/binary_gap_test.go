package linters

import (
	"context"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/review"
)

// readingRunner is a scripted analyzer that reads files with one extension.
type readingRunner struct {
	fakeRunner
	ext string
}

func (r *readingRunner) Reads(file string) bool { return strings.HasSuffix(file, r.ext) }

func binaryChange(file string) string {
	return "diff --git a/" + file + " b/" + file + "\nindex 1111111..2222222 100644\nBinary files a/" + file + " and b/" + file + " differ\n"
}

func runBinary(t *testing.T, cfg *config.Config, runner Runner, change string) []review.LinterUncovered {
	t.Helper()

	set := New(".", cfg, nil)
	set.runners = []Runner{runner}
	if _, err := set.Run(context.Background(), parse(t, change)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return uncoveredFor(set.Uncovered(), review.UncoveredBinary)
}

func TestALintableFileGitMarksBinaryIsNamedAsUncovered(t *testing.T) {
	runner := &readingRunner{fakeRunner: fakeRunner{name: "fake", detected: true}, ext: ".go"}
	gaps := runBinary(t, baseConfig(), runner, binaryChange("gen/table.go"))
	if len(gaps) != 1 || gaps[0].Path != "gen/table.go" || gaps[0].Linter != "fake" {
		t.Fatalf("uncovered = %+v, want gen/table.go named for the analyzer that reads .go", gaps)
	}
	if runner.ran {
		t.Fatal("the analyzer ran over a change with nothing but a binary file")
	}
}

func TestABinaryFileNoAnalyzerReadsAndNoIgnoreListNamesIsNotAGap(t *testing.T) {
	runner := &readingRunner{fakeRunner: fakeRunner{name: "fake", detected: true}, ext: ".go"}
	if gaps := runBinary(t, baseConfig(), runner, binaryChange("data.bin")); len(gaps) != 0 {
		t.Fatalf("uncovered = %+v, want none: a data file is read by no analyzer", gaps)
	}
}

func TestABinaryLintableFileIsNotAGapWhenTheAnalyzerCouldNotHaveRunAnyway(t *testing.T) {
	runner := &readingRunner{fakeRunner: fakeRunner{name: "fake", detected: false}, ext: ".go"}
	if gaps := runBinary(t, baseConfig(), runner, binaryChange("gen/table.go")); len(gaps) != 0 {
		t.Fatalf("uncovered = %+v, want none: the roster already gives this analyzer's own reason", gaps)
	}
}

func TestABinaryLintableFileTheIgnoreListNamesIsNotAGap(t *testing.T) {
	runner := &readingRunner{fakeRunner: fakeRunner{name: "fake", detected: true}, ext: ".go"}
	cfg := baseConfig()
	cfg.Review.Ignore = []string{"gen/**"}
	if gaps := runBinary(t, cfg, runner, binaryChange("gen/table.go")); len(gaps) != 0 {
		t.Fatalf("uncovered = %+v, want none: review.ignore is the stated way to accept it", gaps)
	}
}

func TestADeletedBinaryLintableFileIsNotAGap(t *testing.T) {
	runner := &readingRunner{fakeRunner: fakeRunner{name: "fake", detected: true}, ext: ".go"}
	change := "diff --git a/gen/table.go b/gen/table.go\ndeleted file mode 100644\nindex 1111111..0000000\nBinary files a/gen/table.go and /dev/null differ\n"
	if gaps := runBinary(t, baseConfig(), runner, change); len(gaps) != 0 {
		t.Fatalf("uncovered = %+v, want none: nothing remains to lint", gaps)
	}
}

func TestEveryBuiltInAnalyzerSaysWhichFilesItReads(t *testing.T) {
	cfg := baseConfig()
	reads := map[string][]string{"golangci-lint": {"a.go"}, "ruff": {"a.py", "a.pyi"}, "eslint": {"a.ts", "a.mjs"}}
	for _, r := range builtins(".", cfg) {
		files, ok := reads[r.Name()]
		if !ok {
			continue
		}
		pr, isReader := r.(pathReader)
		if !isReader {
			t.Fatalf("%s does not implement pathReader", r.Name())
		}
		for _, f := range files {
			if !pr.Reads(f) {
				t.Errorf("%s does not read %s", r.Name(), f)
			}
		}
		if pr.Reads("data.bin") {
			t.Errorf("%s reads a data file", r.Name())
		}
	}
}
