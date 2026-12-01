package database_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

type thing struct {
	ID    uint   `gorm:"primaryKey"`
	Name  string `gorm:"size:100;uniqueIndex"`
	Count int
}

func TestOpenRefusesWhatItCannotUse(t *testing.T) {
	for name, tc := range map[string]struct{ url, want string }{
		"no url":        {"", "no database URL"},
		"a file":        {"sqlite:///tmp/x.db", "not postgres or mysql"},
		"mysql no host": {"mysql:///db", "no host"},
		"mysql no db":   {"mysql://u:p@localhost:3306/", "no database"},
		"not a url":     {"::::", "not a URL"},
	} {
		_, err := database.Open(context.Background(), tc.url)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one naming %q", name, err, tc.want)
		}
	}
}

func TestAnErrorNeverRepeatsTheDatabasePassword(t *testing.T) {
	const secret = "hunter2-very-secret"
	for _, raw := range []string{
		"postgres://u:" + secret + "@127.0.0.1:1/db?sslmode=disable&connect_timeout=1",
		"mysql://u:" + secret + "@127.0.0.1:1/db",
	} {
		_, err := database.Open(context.Background(), raw)
		if err == nil {
			t.Fatalf("%s: connected to a closed port", raw[:8])
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("the error repeats the password: %v", err)
		}
	}
}

func TestMigrateRunsOnceWhenManyServersStartTogether(t *testing.T) {
	databasetest.Each(t, nil, func(t *databasetest.Sub) {
		db := t.DB
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- db.Migrate(context.Background(), &thing{})
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Errorf("a concurrent migration failed: %v", err)
			}
		}
		if !db.Migrator().HasTable(&thing{}) {
			t.Error("the table was not created")
		}
	})
}

func TestMigrateOnlyAddsAndKeepsWhatIsThere(t *testing.T) {
	type v1 struct {
		ID   uint `gorm:"primaryKey"`
		Name string
	}
	type v2 struct {
		ID    uint `gorm:"primaryKey"`
		Name  string
		Extra string
	}
	databasetest.Each(t, nil, func(t *databasetest.Sub) {
		db := t.DB
		if err := db.Table("t").AutoMigrate(&v1{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Table("t").Create(&v1{Name: "kept"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(context.Background(), &thing{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Table("t").AutoMigrate(&v2{}); err != nil {
			t.Fatal(err)
		}
		var got v2
		if err := db.Table("t").First(&got).Error; err != nil || got.Name != "kept" {
			t.Errorf("row after adding a column = %+v, %v", got, err)
		}
	})
}

func TestTransactRunsAgainAfterADeadlockAndStopsOnAnyOtherError(t *testing.T) {
	databasetest.Each(t, []any{&thing{}}, func(t *databasetest.Sub) {
		db := t.DB
		ctx := context.Background()
		if err := db.Create(&thing{Name: "a"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&thing{Name: "b"}).Error; err != nil {
			t.Fatal(err)
		}
		// Two transactions take two rows in opposite order until one is chosen as a
		// deadlock victim. Transact must run the victim again so both finish.
		var wg sync.WaitGroup
		results := make(chan error, 2)
		start := make(chan struct{})
		for _, order := range [][2]string{{"a", "b"}, {"b", "a"}} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results <- db.Transact(ctx, func(tx *gorm.DB) error {
					for _, name := range order {
						if err := tx.Exec("UPDATE things SET count = count + 1 WHERE name = ?", name).Error; err != nil {
							return err
						}
						time.Sleep(40 * time.Millisecond)
					}
					return nil
				})
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		for err := range results {
			if err != nil {
				t.Errorf("a transaction was left failed by a deadlock: %v", err)
			}
		}
		var sum int
		db.Raw("SELECT SUM(count) FROM things").Scan(&sum)
		if sum != 4 {
			t.Errorf("each of two transactions adds one to two rows: sum = %d, want 4", sum)
		}

		calls := 0
		err := db.Transact(ctx, func(*gorm.DB) error { calls++; return errors.New("not a deadlock") })
		if err == nil || calls != 1 {
			t.Errorf("a plain error ran %d times (err %v), want once", calls, err)
		}
	})
}

func TestADuplicateKeyIsRecognisedOnBothEngines(t *testing.T) {
	databasetest.Each(t, []any{&thing{}}, func(t *databasetest.Sub) {
		db := t.DB
		if err := db.Create(&thing{Name: "x"}).Error; err != nil {
			t.Fatal(err)
		}
		err := db.Create(&thing{Name: "x"}).Error
		if !database.IsDuplicate(err) {
			t.Errorf("a repeated unique key was not recognised: %v", err)
		}
		if database.IsDuplicate(errors.New("other")) {
			t.Error("an unrelated error was taken for a duplicate")
		}
	})
}

type caseProbe struct {
	ID   uint   `gorm:"primaryKey;autoIncrement"`
	Name string `gorm:"size:100;uniqueIndex"`
}

func (caseProbe) TableName() string { return "case_probe" }

// A string key is exact on both engines: "Ana" and "ana" are two keys, and "ana " is a
// third, and an equality match for one does not find another. MySQL's default collation
// would say the first two are the same, and its binary one the last two.
func TestStringKeysAreComparedExactlyOnEachEngine(t *testing.T) {
	databasetest.Each(t, []any{&caseProbe{}}, func(t *databasetest.Sub) {
		db := t.DB
		for _, name := range []string{"Ana", "ana", "ANA", "ana ", " ana"} {
			if err := db.Create(&caseProbe{Name: name}).Error; err != nil {
				t.Fatalf("%q was refused beside a name that differs only in case: %v", name, err)
			}
		}
		var n int64
		if err := db.Model(&caseProbe{}).Where("name = ?", "ana").Count(&n).Error; err != nil || n != 1 {
			t.Fatalf("name = 'ana' matched %d rows (%v), want exactly 1", n, err)
		}
		if err := db.Model(&caseProbe{}).Where("name = ?", "ana ").Count(&n).Error; err != nil || n != 1 {
			t.Fatalf("name = 'ana ' matched %d rows (%v), want exactly 1", n, err)
		}
	})
}

func TestOnlyMySQLEightOrNewerIsAccepted(t *testing.T) {
	for v, ok := range map[string]bool{
		"8.0.36": true, "8.4.3": true, "9.1.0": true, "8.0.36-0ubuntu0.22.04.1": true,
		"5.7.44": false, "5.6.51": false, "": false, "garbage": false,
		"10.11.6-MariaDB-1:10.11.6+maria~ubu2204": false, "11.4.2-MariaDB": false,
	} {
		if err := database.AcceptableMySQL(v); (err == nil) != ok {
			t.Errorf("%q accepted = %v, want %v (%v)", v, err == nil, ok, err)
		}
	}
}

type oldProbe struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"size:50"`
}

func (oldProbe) TableName() string { return "old_probe" }

type newProbe struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"size:50"`
}

func (newProbe) TableName() string { return "new_probe" }

// A database first made by an earlier release has tables that compare loosely. The
// migration does not change them, so the server has to be able to say which they are.
func TestATableMadeBeforeExactComparisonIsReportedAndOneMadeAfterIsNot(t *testing.T) {
	databasetest.Each(t, nil, func(t *databasetest.Sub) {
		db := t.DB
		if db.Dialect == database.MySQL {
			if err := db.Exec("CREATE TABLE old_probe (id BIGINT UNSIGNED PRIMARY KEY, name VARCHAR(50)) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci").Error; err != nil {
				t.Fatal(err)
			}
		} else if err := db.Exec("CREATE TABLE old_probe (id BIGINT PRIMARY KEY, name VARCHAR(50))").Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(context.Background(), &newProbe{}); err != nil {
			t.Fatal(err)
		}
		got, err := db.InexactTables(context.Background(), &oldProbe{}, &newProbe{})
		if err != nil {
			t.Fatal(err)
		}
		if db.Dialect == database.Postgres {
			if len(got) != 0 {
				t.Errorf("postgres compares exactly, but %v were reported", got)
			}
			return
		}
		if len(got) != 1 || got[0] != "old_probe" {
			t.Errorf("reported %v, want only old_probe", got)
		}
	})
}

type mixedProbe struct {
	ID   uint   `gorm:"primaryKey"`
	Name string `gorm:"size:50"`
	Note string `gorm:"size:50"`
}

func (mixedProbe) TableName() string { return "mixed_probe" }

// MySQL lets a column carry a collation of its own. A table that is exact by default but
// has one string column that compares loosely would merge "Ana" and "ana" in a unique key
// on that column, so it is reported as the tables that are loose throughout are.
func TestATableWithOneLooseColumnIsReportedAndOneWithNoneIsNot(t *testing.T) {
	databasetest.Each(t, nil, func(t *databasetest.Sub) {
		db := t.DB
		if db.Dialect != database.MySQL {
			t.Skip("only MySQL has columns that compare loosely")
		}
		if err := db.Migrate(context.Background(), &newProbe{}); err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("CREATE TABLE mixed_probe (id BIGINT UNSIGNED PRIMARY KEY, name VARCHAR(50), note VARCHAR(50) COLLATE utf8mb4_0900_ai_ci) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin").Error; err != nil {
			t.Fatal(err)
		}
		var tableDefault string
		if err := db.Raw("SELECT table_collation FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'mixed_probe'").Scan(&tableDefault).Error; err != nil || tableDefault != "utf8mb4_0900_bin" {
			t.Fatalf("the probe's table default is %q (%v), want it exact so only the column is loose", tableDefault, err)
		}
		got, err := db.InexactTables(context.Background(), &mixedProbe{}, &newProbe{})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0] != "mixed_probe" {
			t.Errorf("reported %v, want only mixed_probe", got)
		}
		// Rule 10: the same table with the column made exact is not reported, so the
		// report above is the column's.
		if err := db.Exec("ALTER TABLE mixed_probe MODIFY note VARCHAR(50) COLLATE utf8mb4_0900_bin").Error; err != nil {
			t.Fatal(err)
		}
		if got, err := db.InexactTables(context.Background(), &mixedProbe{}); err != nil || len(got) != 0 {
			t.Errorf("after the column was made exact: %v, %v; want none", got, err)
		}
	})
}
