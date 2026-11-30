package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// The set is stable by construction: an existing file is skipped without a
// model call, so no key is even needed to find that out.
func TestAnExistingImageIsSkippedAndNeverOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "clean.svg")
	if err := os.WriteFile(path, []byte("published"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := run(context.Background(), []string{"-out", dir, "-only", "clean"}, &out, env(nil))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "published" {
		t.Errorf("the published file was changed: %q", got)
	}
	if !strings.Contains(out.String(), "skip clean") {
		t.Errorf("the skip is not reported:\n%s", out.String())
	}
}

// A typo in -only must not look like a run that had nothing to do.
func TestANameOutsideTheSetIsAnError(t *testing.T) {
	err := run(context.Background(), []string{"-out", t.TempDir(), "-only", "claen"}, &bytes.Buffer{}, env(nil))
	if err == nil || !strings.Contains(err.Error(), `"claen"`) {
		t.Errorf("err = %v, want it to name the unknown image", err)
	}
}

func TestAMissingKeyOrModelStopsBeforeAnyCall(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		env  map[string]string
		want string
	}{
		"no key":   {[]string{"-model", "m", "-only", "clean"}, nil, "OPENROUTER_API_KEY"},
		"no model": {[]string{"-only", "clean"}, map[string]string{"OPENROUTER_API_KEY": "k"}, "-model is required"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			err := run(context.Background(), append([]string{"-out", dir}, tc.args...), &bytes.Buffer{}, env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("files were written: %v", entries)
			}
		})
	}
}

func TestListNamesTheWholeSetAndCallsNothing(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-list"}, &out, env(nil)); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, name := range []string{"severity-critical", "banner", "clean"} {
		if !strings.Contains(out.String(), name) {
			t.Errorf("-list lacks %s:\n%s", name, out.String())
		}
	}
}
