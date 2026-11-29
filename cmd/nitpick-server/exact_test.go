package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/scim"
)

// A database an earlier release made has a table that compares loosely, and SCIM looks
// people up in it. Starting would answer a lookup with a different person's row.
func TestStartingOnALooseSCIMTableIsRefusedUnlessTheOperatorAllowsIt(t *testing.T) {
	databasetest.Each(t, nil, func(t *databasetest.Sub) {
		db := t.DB
		if db.Dialect != database.MySQL {
			err := checkExactTables(context.Background(), db, false, identityModels(true), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatalf("postgres compares exactly, but the check refused: %v", err)
			}
			return
		}
		if err := db.Exec("CREATE TABLE scim_users (id BIGINT UNSIGNED PRIMARY KEY, user_name VARCHAR(100)) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci").Error; err != nil {
			t.Fatal(err)
		}
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		err := checkExactTables(context.Background(), db, false, identityModels(true), scim.Models(), log)
		if err == nil || !strings.Contains(err.Error(), "scim_users") {
			t.Fatalf("a loose scim_users was accepted: %v", err)
		}
		if err := checkExactTables(context.Background(), db, false, identityModels(false), nil, log); err != nil {
			t.Errorf("a loose table SCIM does not use stopped a start with SCIM off: %v", err)
		}
		if err := checkExactTables(context.Background(), db, true, identityModels(true), scim.Models(), log); err != nil {
			t.Errorf("the operator's explicit allowance was ignored: %v", err)
		}
	})
}
