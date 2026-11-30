package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/svgset"
)

const testBase = "https://img.example/v1"

// Off is the default, and off means the comment is byte-for-byte what it was.
func TestImagesAreOffUnlessAskedFor(t *testing.T) {
	report, files, cfg := threadFixture(t)

	off := Render(report, files, &cfg).Comments[0].Body
	if strings.Contains(off, "<img") {
		t.Fatalf("the default rendered an image:\n%s", off)
	}
	if !strings.HasPrefix(off, "**🟡 Warning**") {
		t.Errorf("the default chip changed:\n%s", off)
	}
}

func TestAnInlineCommentOpensWithTheSeverityImageWhenAskedFor(t *testing.T) {
	report, files, cfg := threadFixture(t)
	cfg.Review.Images = true
	cfg.Review.ImagesURL = testBase + "/"

	body := Render(report, files, &cfg).Comments[0].Body
	want := `<img src="https://img.example/v1/severity-warning.svg" alt="Warning" height="20">`
	if !strings.HasPrefix(body, want) {
		t.Errorf("body does not open with the badge:\n%s", body)
	}
	if strings.Contains(body, "🟡") {
		t.Errorf("the emoji chip is still there beside the image:\n%s", body)
	}
	if !strings.Contains(body, "Two is wrong") {
		t.Errorf("the rest of the comment was lost:\n%s", body)
	}
}

// With no override the published set is used, and it is the set of this
// version's path, which is what keeps an old comment's picture unchanged.
func TestTheDefaultImageAddressIsThePublishedVersionedSet(t *testing.T) {
	var r config.Review
	if got, want := r.EffectiveImagesURL(), "https://nitpick-oss.github.io/nitpick/assets/review/"+svgset.Version; got != want {
		t.Errorf("EffectiveImagesURL() = %q, want %q", got, want)
	}
}

// A body that does not open with the chip, or a severity with no image, is
// returned as it came: a second marker would double the severity.
func TestAnythingThatIsNotTheChipItReplacesIsLeftAlone(t *testing.T) {
	if got := withBadge("no chip here", config.SeverityError, true, testBase); got != "no chip here" {
		t.Errorf("a body with no chip was changed: %q", got)
	}
	chip := "**" + severityChip("mystery", true) + "**\n\nbody"
	if got := withBadge(chip, "mystery", true, testBase); got != chip {
		t.Errorf("a severity with no image was changed: %q", got)
	}
}

// A base address comes from the repository's own configuration file. It must
// not be able to close the attribute and add markup of its own.
func TestTheImageAddressCannotBreakOutOfItsAttribute(t *testing.T) {
	got := badge(config.SeverityError, `https://x.example/"><script>alert(1)</script>`)
	// Three attributes, two quotes each. A sixth-plus quote is the address
	// closing its own attribute, and a second "<" is markup it added.
	if strings.Count(got, `"`) != 6 || strings.Count(got, "<") != 1 {
		t.Errorf("the address escaped the attribute: %s", got)
	}
}

// Every severity the tool can publish has an image, and every image it names is
// a file in the set, so no comment links to a picture that does not exist.
func TestEveryBadgeNamesAnImageInTheSet(t *testing.T) {
	inSet := map[string]bool{}
	for _, s := range svgset.Specs {
		inSet[s.Name] = true
	}
	for _, sev := range []config.Severity{config.SeverityCritical, config.SeverityError, config.SeverityWarning, config.SeverityInfo, config.SeverityNit} {
		name, ok := badgeFiles[sev]
		if !ok {
			t.Errorf("severity %q has no badge", sev)
			continue
		}
		if !inSet[name] {
			t.Errorf("severity %q names %q, which is not in svgset.Specs", sev, name)
		}
		path := filepath.Join("..", "..", "website", "assets", "review", svgset.Version, name+".svg")
		if _, err := os.Stat(path); err != nil {
			t.Errorf("severity %q: %v", sev, err)
		}
	}
}
