package settings

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

var t0 = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// at is a store whose clock reads t0 plus d, over db, so a test can say when a
// setting was changed and another server, over the same database, can read it.
func at(db *database.DB, d time.Duration) *Store {
	return New(db, testSpecs, testPolicy).WithClock(func() time.Time { return t0.Add(d) })
}

func TestASettingWrittenByOneServerIsReadByAnother(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		if err := at(t.DB, 0).Set(ctx, "session.idle", raw(`"45m"`), "alice"); err != nil {
			t.Fatal(err)
		}
		all, err := at(t.DB, time.Hour).All(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := all["session.idle"]
		if !ok || string(got.Raw) != `"45m"` || got.UpdatedBy != "alice" || !got.UpdatedAt.Equal(t0) {
			t.Errorf("All = %+v, want 45m by alice at %v", all, t0)
		}
		if len(all) != 1 {
			t.Errorf("All holds %d settings, want only the one written", len(all))
		}
	})
}

func TestSettingTheSameKeyAgainReplacesTheValueAndRecordsWhoAndWhen(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		_ = at(t.DB, 0).Set(ctx, "session.idle", raw(`"45m"`), "alice")
		if err := at(t.DB, time.Hour).Set(ctx, "session.idle", raw(`"10m"`), "bob"); err != nil {
			t.Fatal(err)
		}
		all, _ := at(t.DB, 2*time.Hour).All(ctx)
		got := all["session.idle"]
		if string(got.Raw) != `"10m"` || got.UpdatedBy != "bob" || !got.UpdatedAt.Equal(t0.Add(time.Hour)) {
			t.Errorf("after the second write: %+v", got)
		}
		if len(all) != 1 {
			t.Errorf("a second write left %d rows, want one", len(all))
		}
	})
}

// What fails its spec is refused before it reaches the table, so a later start-up
// does not find a value it cannot use.
func TestASettingThatFailsItsSpecIsNotStored(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := at(t.DB, 0)
		err := s.Set(ctx, "session.idle", raw(`"soon"`), "alice")
		if err == nil || !strings.Contains(err.Error(), "session.idle") {
			t.Errorf("Set of an invalid value: error = %v, want a refusal naming the key", err)
		}
		if all, _ := s.All(ctx); len(all) != 0 {
			t.Errorf("a refused write left %v in the table", all)
		}
	})
}

func TestASettingKeyNoSpecKnowsIsNotStored(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := at(t.DB, 0)
		if err := s.Set(ctx, "session.idel", raw(`"5m"`), "alice"); err == nil {
			t.Error("a misspelled key was accepted")
		}
		if all, _ := s.All(ctx); len(all) != 0 {
			t.Errorf("a refused write left %v in the table", all)
		}
	})
}

// A write must say who made it. The record of a change that names no one is not
// a record.
func TestASettingWrittenWithNoAuthorIsRefused(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		if err := at(t.DB, 0).Set(context.Background(), "session.idle", raw(`"5m"`), " "); err == nil {
			t.Error("a write with no author was accepted")
		}
	})
}

func TestDeletingASettingRemovesItAndDeletingAnAbsentOneIsNotAnError(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := at(t.DB, 0)
		_ = s.Set(ctx, "session.idle", raw(`"45m"`), "alice")
		_ = s.Set(ctx, "session.absolute", raw(`"8h"`), "alice")
		if err := s.Delete(ctx, "session.idle"); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, "session.idle"); err != nil {
			t.Errorf("deleting an absent setting: %v", err)
		}
		all, _ := s.All(ctx)
		if _, still := all["session.idle"]; still || len(all) != 1 {
			t.Errorf("after the delete: %v, want only session.absolute", all)
		}
	})
}

// An empty table is the normal first start. All says so with an empty map and
// no error, and the caller resolves to the file and the defaults.
func TestAnEmptyTableReadsAsNoSettingsAndNoError(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		all, err := at(t.DB, 0).All(context.Background())
		if err != nil || len(all) != 0 {
			t.Errorf("All on an empty table = %v, %v", all, err)
		}
	})
}
