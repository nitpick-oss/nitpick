package main

import (
	"fmt"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/insights"
	"github.com/nitpick-oss/nitpick/internal/server/notify"
)

func reviewNotificationEvents(publicURL string, rev insights.Review) []notify.Event {
	reviewURL := ""
	if base := strings.TrimRight(strings.TrimSpace(publicURL), "/"); base != "" && rev.ID != "" {
		reviewURL = base + "/ui/insights/reviews/" + rev.ID
	}
	var (
		critCount     int
		errCount      int
		critVulnCount int
	)
	for _, f := range rev.Findings {
		switch strings.ToLower(f.Severity) {
		case "critical":
			critCount++
			cls := strings.ToLower(f.Class)
			cat := strings.ToLower(f.Category)
			if cls == "security" || cat == "security" || cat == "vulnerability" {
				critVulnCount++
			}
		case "error":
			errCount++
		}
	}

	var events []notify.Event
	if !rev.Complete {
		events = append(events, notify.Event{
			Type:       notify.EventReviewIncomplete,
			OccurredAt: rev.At,
			Repo:       rev.Repo,
			Title:      "Incomplete review reported",
			Summary:    fmt.Sprintf("Review %s for %s completed with gaps (%d finding(s)).", rev.ID, rev.Repo, len(rev.Findings)),
			URL:        reviewURL,
			Details:    map[string]any{"review_id": rev.ID, "ref": rev.Ref, "commit": rev.Commit, "findings": len(rev.Findings)},
		})
	}
	if critVulnCount > 0 {
		events = append(events, notify.Event{
			Type:       notify.EventReviewCriticalVuln,
			OccurredAt: rev.At,
			Repo:       rev.Repo,
			Title:      "Critical security vulnerability detected",
			Summary:    fmt.Sprintf("Review %s reported %d critical security finding(s) in %s.", rev.ID, critVulnCount, rev.Repo),
			URL:        reviewURL,
			Details:    map[string]any{"review_id": rev.ID, "critical_security": critVulnCount, "ref": rev.Ref},
		})
	}
	if critCount > 0 || errCount >= 3 {
		events = append(events, notify.Event{
			Type:       notify.EventReviewHighRisk,
			OccurredAt: rev.At,
			Repo:       rev.Repo,
			Title:      "High-risk pull request review",
			Summary:    fmt.Sprintf("Review %s flagged %d critical and %d error finding(s) in %s.", rev.ID, critCount, errCount, rev.Repo),
			URL:        reviewURL,
			Details:    map[string]any{"review_id": rev.ID, "critical": critCount, "errors": errCount, "ref": rev.Ref},
		})
	}
	return events
}

func emitReviewNotifications(disp *notify.Dispatcher, publicURL string, rev insights.Review) {
	if disp == nil {
		return
	}
	for _, ev := range reviewNotificationEvents(publicURL, rev) {
		disp.Emit(ev)
	}
}
