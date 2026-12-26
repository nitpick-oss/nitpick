package notary

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestImportReadsLiteralDirectoriesAndOnlyBoundedRegularFiles(t *testing.T) {
	store := NewDBStore(testDB(t))
	dir := filepath.Join(t.TempDir(), "records[")
	if err := os.MkdirAll(filepath.Join(dir, "history"), 0o750); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(rec(true))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{hash + ".json", filepath.Join("history", hash+".1.json")} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(hash+".json", filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "directory.json"), 0o750); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "large.json"))
	if err != nil {
		t.Fatal(err)
	}
	err = f.Truncate(maxRecordBytes + 1)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("prepare oversized file: truncate=%v close=%v", err, closeErr)
	}
	got, err := store.ImportDir(t.Context(), dir)
	if err != nil || got.Records != 1 || got.History != 1 || got.Skipped != 3 {
		t.Fatalf("import: %+v, err=%v", got, err)
	}
}

func TestImportSkipsASymlinkedHistoryDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "history")); err != nil {
		t.Fatal(err)
	}
	got, err := NewDBStore(nil).ImportDir(t.Context(), dir)
	if err != nil || got.Skipped != 1 || got.History != 0 {
		t.Fatalf("import: %+v, err=%v", got, err)
	}
}
