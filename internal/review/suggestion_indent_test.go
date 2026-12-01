package review

import (
	"strings"
	"testing"
)

func TestTheSuggestionFieldTellsTheModelToKeepTheReplacedLinesWhitespace(t *testing.T) {
	raw, err := findingsSchema([]string{"correctness"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "leading whitespace of the replaced lines") {
		t.Errorf("the schema the model answers to does not mention indentation: %s", raw)
	}
}
