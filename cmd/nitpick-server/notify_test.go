package main

import (
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/insights"
	"github.com/nitpick-oss/nitpick/internal/server/notify"
)

func TestReviewNotificationEventsClassifiesRiskIncompleteAndCriticalVuln(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

	clean := insights.Review{ID: "r0", Repo: "acme/api", At: now, Complete: true}
	if got := reviewNotificationEvents("https://hub.example.com", clean); len(got) != 0 {
		t.Fatalf("clean review emitted %+v, want none", got)
	}

	// Incomplete review with a critical security finding emits all three event kinds.
	risky := insights.Review{
		ID:       "r1",
		Repo:     "acme/api",
		At:       now,
		Complete: false,
		Findings: []insights.Finding{
			{Path: "auth.go", Line: 10, Severity: "critical", Class: "security", Title: "SQL injection"},
		},
	}
	events := reviewNotificationEvents("https://hub.example.com/", risky)
	want := map[string]bool{
		notify.EventReviewIncomplete:   true,
		notify.EventReviewCriticalVuln: true,
		notify.EventReviewHighRisk:     true,
	}
	if len(events) != len(want) {
		t.Fatalf("got %d events (%+v), want 3", len(events), events)
	}
	for _, ev := range events {
		if !want[ev.Type] {
			t.Errorf("unexpected event type %q", ev.Type)
		}
		if ev.URL != "https://hub.example.com/ui/insights/reviews/r1" {
			t.Errorf("ev.URL = %q", ev.URL)
		}
	}
}
