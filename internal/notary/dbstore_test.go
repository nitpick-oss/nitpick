package notary

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/wire"
	"github.com/nitpick-oss/nitpick/internal/wire/storetest"
)

func TestTheDatabaseStoreMeetsTheSuiteOnEachEngine(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		db := t.DB
		fresh := map[*testing.T]bool{}
		storetest.Run(t.T, func(t *testing.T) wire.Store {
			t.Helper()
			// The first store a behaviour asks for starts from an empty database; a
			// second one, standing for another server, shares it.
			if !fresh[t] {
				fresh[t] = true
				for _, table := range []string{"notary_records", "notary_history"} {
					if err := db.Exec("DELETE FROM " + table).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			return NewDBStore(db)
		}, storetest.Options{MultiServer: true})
	})
}

func TestAClearKeepsTheRecordInHistoryWithItsCount(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		db := t.DB
		s := NewDBStore(db)
		ctx := t.Context()
		r := wire.Record{Schema: wire.Schema, Hash: storetest.Hash(1), Complete: true, Batches: 1, Answers: map[string]string{"a#0": "kept"}}
		if err := s.Put(ctx, r); err != nil {
			t.Fatal(err)
		}
		for _, by := range []string{"alice", "bob"} {
			if err := s.Clear(ctx, r.Hash, by); err != nil {
				t.Fatal(err)
			}
		}
		var rows []historyRow
		if err := db.Order("clears").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].Kind != "cleared" || rows[0].Clears != 1 || rows[1].Clears != 2 {
			t.Fatalf("history = %+v, want two cleared rows counted 1 and 2", rows)
		}
		if !strings.Contains(string(rows[0].Body), "kept") {
			t.Errorf("the first history row lost the answers the clear removed: %s", rows[0].Body)
		}
	})
}

func TestARecordThatCannotBeDecodedIsAnErrorToReadAndIsSetAsideToWriteOver(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		db := t.DB
		s := NewDBStore(db)
		ctx := t.Context()
		good := wire.Record{Schema: wire.Schema, Hash: storetest.Hash(1), Complete: true, Batches: 1, Answers: map[string]string{"a#0": "x"}}
		if err := s.Put(ctx, good); err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&recordRow{}).Where("hash = ?", good.Hash).Update("body", []byte("{not json")).Error; err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.Get(ctx, good.Hash); err == nil || ok {
			t.Fatalf("a record that cannot be decoded was read as %v, %v", ok, err)
		}
		// Writing over it must work, or the hash is stuck until someone edits the table.
		if err := s.Put(ctx, good); err != nil {
			t.Fatalf("a corrupt record wedged its hash: %v", err)
		}
		if got, ok, err := s.Get(ctx, good.Hash); err != nil || !ok || !got.Complete {
			t.Errorf("after writing over it: %+v, %v, %v", got, ok, err)
		}
		var kept []historyRow
		db.Where("kind = ?", "corrupt").Find(&kept)
		if len(kept) != 1 || string(kept[0].Body) != "{not json" {
			t.Errorf("the corrupt body was not kept as evidence: %+v", kept)
		}
		// A clear of one removes it and keeps the evidence.
		_ = db.Model(&recordRow{}).Where("hash = ?", good.Hash).Update("body", []byte("{also not json")).Error
		if err := s.Clear(ctx, good.Hash, "alice"); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.Get(ctx, good.Hash); err != nil || ok {
			t.Errorf("a cleared corrupt record is still there: %v, %v", ok, err)
		}
	})
}

func TestARecordWithAnyTextInItsFieldsRoundTripsOnBothEngines(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		db := t.DB
		s := NewDBStore(db)
		ctx := t.Context()
		r := wire.Record{Schema: wire.Schema, Hash: storetest.Hash(7), Complete: true, Batches: 1,
			Model: "m/é💥", Tool: strings.Repeat("v", 600), Source: "ci\x00x",
			Answers: map[string]string{"a#0": "日本語   💥 \"quoted\" \\ back"}}
		if err := s.Put(ctx, r); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.Get(ctx, r.Hash)
		if err != nil || !ok || got.Model != r.Model || got.Answers["a#0"] != r.Answers["a#0"] || got.Tool != r.Tool {
			t.Errorf("round trip: %+v, %v, %v", got, ok, err)
		}
		// A name longer than its column is still stored whole in the body, and
		// the listing's copy is cut, not an error.
		page, _, err := s.List(ctx, wire.ListQuery{})
		if err != nil || len(page) != 1 || len(page[0].Tool) > 400 {
			t.Errorf("listing a record with a %d-byte version: %v, %v", len(r.Tool), page, err)
		}
	})
}

// An import that runs while servers are writing the same hashes meets rows that
// appear between its read and its insert. That must count as present and not abort
// the import, or a migration run beside a live server fails at random.
func TestImportBesideServersWritingTheSameHashesNeverAborts(t *testing.T) {
	db := testDB(t)
	store := NewDBStore(db)
	dir := t.TempDir()
	src, err := wire.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	const n = 40
	for i := 0; i < n; i++ {
		rec := wire.Record{Schema: 4, Hash: storetest.Hash(i), Model: "file", Created: time.Now(), Answers: map[string]string{"k": "{}"}, Batches: 1, Complete: true}
		if err := src.Put(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := wire.Record{Schema: 4, Hash: storetest.Hash(i), Model: "live", Created: time.Now(), Answers: map[string]string{"k": "{}"}, Batches: 1, Complete: true}
			errs <- store.Put(context.Background(), rec)
		}()
	}
	var counts ImportCounts
	var importErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		counts, importErr = store.ImportDir(context.Background(), dir)
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("a live write failed: %v", err)
		}
	}
	if importErr != nil {
		t.Fatalf("the import aborted beside live writers: %v", importErr)
	}
	if got := counts.Records + counts.Present; got != n {
		t.Errorf("import accounted for %d of %d files (%+v)", got, n, counts)
	}
}

func TestImportOfADirectoryThatIsNotThereIsAnErrorAndNotAnEmptySuccess(t *testing.T) {
	store := NewDBStore(testDB(t))
	if _, err := store.ImportDir(context.Background(), t.TempDir()+"/nope"); err == nil {
		t.Fatal("a mistyped data directory imported zero records and reported success")
	}
}

func TestAuthoritativeWriteReplacesAProvisionalCompleteRecord(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		store := NewDBStore(t.DB)
		for i, complete := range []bool{false, true} {
			provisional := wire.Record{Hash: storetest.Hash(i + 1), Complete: true, Provisional: true}
			if err := store.Put(t.Context(), provisional); err != nil {
				t.Fatal(err)
			}
			want := wire.Record{Hash: provisional.Hash, Complete: complete, Source: "ci"}
			if err := store.Put(t.Context(), want); err != nil {
				t.Fatal(err)
			}
			got, found, err := store.Get(t.Context(), want.Hash)
			if err != nil || !found || got.Provisional || got.Complete != complete || got.Source != want.Source {
				t.Fatalf("record: %+v, found=%t, err=%v", got, found, err)
			}
		}
	})
}
