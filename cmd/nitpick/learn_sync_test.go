package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/signals"
)

func TestLearnSyncPostsEvaluatedEntriesAndRetractionsToServer(t *testing.T) {
	sigPath := filepath.Join(t.TempDir(), "signals.json")
	rep := signals.Report{
		Cells: []signals.Cell{
			{Path: "auth.go", Class: "security", Signals: 8, People: 4, PullRequests: 4},
			{Path: "gen.go", Class: "style", Signals: 4, People: 2, PullRequests: 2},
			{Path: "api.go", Class: "correctness", Signals: 3, People: 2, PullRequests: 2, Fixed: 1},
		},
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sigPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var gotAuth string
	var gotBody struct {
		Repo        string                     `json:"repo"`
		Entries     []learnings.AutoEntry      `json:"entries"`
		Retractions []learnings.AutoRetraction `json:"retractions"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/insights/auto-learnings" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[],"retracted":1}`))
	}))
	defer srv.Close()

	var out bytes.Buffer
	err = runLearnings(t.Context(), []string{
		"sync",
		"-repository", "o/r",
		"-signals", sigPath,
		"-insights", srv.URL,
		"-insights-token", "tok-123",
	}, &out)
	if err != nil {
		t.Fatalf("learn sync: %v", err)
	}
	if gotAuth != "Bearer tok-123" {
		t.Errorf("Authorization = %q, want Bearer tok-123", gotAuth)
	}
	if gotBody.Repo != "o/r" || len(gotBody.Entries) != 1 || gotBody.Entries[0].Path != "gen.go" {
		t.Fatalf("entries = %+v, want only gen.go (security excluded)", gotBody.Entries)
	}
	if len(gotBody.Retractions) != 1 || gotBody.Retractions[0].Path != "api.go" {
		t.Fatalf("retractions = %+v, want api.go", gotBody.Retractions)
	}
	if !strings.Contains(out.String(), `"retracted":1`) {
		t.Errorf("output = %q", out.String())
	}
}
