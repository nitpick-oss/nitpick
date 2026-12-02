package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/learnings"
)

func writeManifest(t *testing.T, m learnings.Manifest) string {
	t.Helper()
	raw, err := m.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestListingAManifestNamesEachEntryAndWhoApprovedIt(t *testing.T) {
	e := existingEntry(t)
	p := writeManifest(t, learnings.Manifest{Version: 1, Entries: []learnings.Entry{e}})
	var out bytes.Buffer

	if err := runLearnings(t.Context(), []string{"list", "-repository", "example/project", "-manifest", p}, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{e.ID, e.Classification, "internal/other.go", "github:alice", "1 from", "trusted base"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestListingWithNoManifestSaysNothingIsLearnedAndWhy(t *testing.T) {
	var out bytes.Buffer

	err := runLearnings(t.Context(), []string{"list", "-repository", "example/project", "-manifest", filepath.Join(t.TempDir(), "none.json")}, &out)

	if err != nil || !strings.Contains(out.String(), "No learnings") || !strings.Contains(out.String(), "no accepted overlay") {
		t.Errorf("err=%v out=%q, want an empty listing that names the reason", err, out.String())
	}
}

func TestListingRefusesAManifestBoundToAnotherRepository(t *testing.T) {
	p := writeManifest(t, learnings.Manifest{Version: 1, Entries: []learnings.Entry{existingEntry(t)}})
	var out bytes.Buffer

	err := runLearnings(t.Context(), []string{"list", "-repository", "example/other", "-manifest", p}, &out)

	if err == nil || out.Len() != 0 {
		t.Errorf("err=%v out=%q, want a refusal and no listing", err, out.String())
	}
}

func TestListingRequiresTheRepositoryItChecksEntriesAgainst(t *testing.T) {
	if err := runLearnings(t.Context(), []string{"list"}, &bytes.Buffer{}); err == nil {
		t.Error("list without -repository succeeded")
	}
}
