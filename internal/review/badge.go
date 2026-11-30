package review

import (
	"fmt"
	"html"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// badgeFiles names the image for each severity. Every name is checked against
// the published set by TestEveryBadgeNamesAnImageInTheSet, so a rename there
// cannot leave a comment pointing at a file that is gone.
var badgeFiles = map[config.Severity]string{
	config.SeverityCritical: "severity-critical",
	config.SeverityError:    "severity-error",
	config.SeverityWarning:  "severity-warning",
	config.SeverityInfo:     "severity-info",
	config.SeverityNit:      "severity-nit",
}

// badge is the severity as an image. The alt text is the severity's name, so a
// reader whose client blocks images, or a screen reader, gets the word the emoji
// chip would have carried.
func badge(s config.Severity, base string) string {
	file, ok := badgeFiles[s]
	if !ok {
		return ""
	}
	name := severityChip(s, false)
	return fmt.Sprintf(`<img src="%s/%s.svg" alt="%s" height="20">`,
		html.EscapeString(base), file, html.EscapeString(name))
}

// withBadge replaces the severity chip a comment opens with by its image. It
// matches the exact prefix composeComment writes and nothing else, so a body
// that does not open that way, or a severity with no image, comes back as it
// was rather than with a second marker pasted in.
func withBadge(body string, s config.Severity, emoji bool, base string) string {
	img := badge(s, base)
	if img == "" {
		return body
	}
	chip := "**" + severityChip(s, emoji) + "**"
	rest, ok := strings.CutPrefix(body, chip)
	if !ok {
		return body
	}
	return img + rest
}
