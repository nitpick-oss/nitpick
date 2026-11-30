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
	// absmiddle lines the image up with the text beside it, and GitHub keeps
	// the attribute where it strips style.
	return fmt.Sprintf(`<img src="%s/%s.svg" alt="%s" height="20" align="absmiddle">`,
		html.EscapeString(base), file, html.EscapeString(name))
}

// categorySeparator is what composeComment writes between the chip and the
// category.
const categorySeparator = " &nbsp;·&nbsp; "

// withBadge replaces the severity chip a comment opens with by its image. It
// matches the exact prefix composeComment writes and nothing else, so a body
// that does not open that way, or a severity with no image, comes back as it
// was rather than with a second marker pasted in.
//
// The image gets a line to itself. Beside text it sits on the baseline, which
// leaves the category hanging at the pill's foot and a separator dot at a third
// height. The category moves to the title line as a code chip, which aligns
// with the words around it.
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

	category := ""
	if after, found := strings.CutPrefix(rest, categorySeparator); found {
		end := strings.Index(after, "\n\n")
		if end < 0 {
			return img + "\n\n" + after
		}
		category, rest = after[:end], after[end:]
	}

	if category = strings.TrimSpace(strings.ReplaceAll(category, "`", "")); category != "" {
		// rest is "\n\n**Title**\n...": the title is one line, flattened by
		// composeComment, so the first newline after the blank line ends it.
		if title := strings.TrimPrefix(rest, "\n\n"); title != rest {
			if end := strings.Index(title, "\n"); end >= 0 {
				rest = "\n\n" + title[:end] + " `" + category + "`" + title[end:]
			} else {
				rest = "\n\n" + title + " `" + category + "`"
			}
		}
	}
	return img + rest
}

// severityMark is the severity as the summary's list shows it: the badge image
// when images are on, the chip otherwise.
func severityMark(s config.Severity, emoji bool, imagesBase string) string {
	if imagesBase != "" {
		if img := badge(s, imagesBase); img != "" {
			return img
		}
	}
	return severityChip(s, emoji)
}

// header opens a summary: the banner image when images are on, a plain heading
// otherwise. Empty for a summary with nothing in it, so a review that says
// nothing still says nothing.
func header(report *Report, cfg *config.Config) string {
	if cfg != nil && cfg.Review.Images {
		return fmt.Sprintf(`<div align="center"><img src="%s/banner.svg" alt="nitpick" width="480"></div>`+"\n\n",
			html.EscapeString(cfg.Review.EffectiveImagesURL()))
	}
	return `<h3 align="center">nitpick</h3>` + "\n\n"
}
