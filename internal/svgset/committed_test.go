package svgset

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// committedDir is where the published set lives, relative to this package.
var committedDir = filepath.Join("..", "..", "website", "assets", "review", Version)

// Whatever is published under the set's directory passes the validator and is
// named in Specs. A file dropped in by hand skips the generator, and with it
// the only check that stands between a model's drawing and the Pages origin.
//
// With nothing committed the test skips, loudly, rather than pass: a green run
// over zero files says the opposite of what it checked.
func TestEverythingPublishedPassesTheValidatorAndIsInTheSet(t *testing.T) {
	entries, err := os.ReadDir(committedDir)
	if os.IsNotExist(err) || (err == nil && len(entries) == 0) {
		t.Skipf("no images are committed under %s yet", committedDir)
	}
	if err != nil {
		t.Fatal(err)
	}

	named := map[string]bool{}
	for _, s := range Specs {
		named[s.Name+".svg"] = true
	}
	for _, e := range entries {
		if !named[e.Name()] {
			t.Errorf("%s is published but is not in Specs", e.Name())
			continue
		}
		raw, err := os.ReadFile(filepath.Join(committedDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate([]byte(strings.TrimSpace(string(raw)))); err != nil {
			t.Errorf("%s: %v", e.Name(), err)
		}
	}
}
