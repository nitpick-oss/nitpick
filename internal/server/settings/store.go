package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/database"
)

type row struct {
	Key   string `gorm:"column:setting_key;primaryKey;size:200"`
	Value []byte `gorm:"not null"`
	// The store sets this itself. GORM would otherwise overwrite a field with this
	// name on every write, with its own clock and not the store's.
	UpdatedAt time.Time `gorm:"column:updated_at;precision:6;not null;autoUpdateTime:false;autoCreateTime:false"`
	UpdatedBy string    `gorm:"column:updated_by;size:200;not null"`
}

func (row) TableName() string { return "server_settings" }

// Models are the tables the settings live in, for the migration.
func Models() []any { return []any{&row{}} }

// Stored is a setting as the database holds it.
type Stored struct {
	Raw       json.RawMessage
	UpdatedBy string
	UpdatedAt time.Time
}

// Store reads and writes settings in the database, checking each write against
// the specs. Every server over one database sees the same settings.
type Store struct {
	db    *database.DB
	specs map[string]Spec
	pol   Policy
	now   func() time.Time
}

// New returns a store over db for the settings the specs describe. The table must
// have been migrated with Models.
func New(db *database.DB, specs []Spec, pol Policy) *Store {
	by := make(map[string]Spec, len(specs))
	for _, s := range specs {
		by[s.Key] = s
	}
	return &Store{db: db, specs: by, pol: pol, now: func() time.Time { return time.Now().UTC() }}
}

// WithClock returns a store that reads the time from now, for a test.
func (s *Store) WithClock(now func() time.Time) *Store {
	return &Store{db: s.db, specs: s.specs, pol: s.pol, now: now}
}

// Set writes a setting, replacing any value under the key. The key must have a
// spec, the value must satisfy it, and the write must say who made it: nothing
// that fails any of those reaches the table.
func (s *Store) Set(ctx context.Context, key string, value json.RawMessage, by string) error {
	spec, known := s.specs[key]
	if !known {
		return fmt.Errorf("setting %q is not one the server knows", key)
	}
	if err := s.pol.checkStored(spec, value); err != nil {
		return err
	}
	if strings.TrimSpace(by) == "" {
		return errors.New("a setting is written with the name of who changed it")
	}
	r := row{Key: key, Value: value, UpdatedAt: s.now().UTC(), UpdatedBy: by}
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&r).Error; err != nil {
		return fmt.Errorf("write setting %s: %w", key, err)
	}
	return nil
}

// Delete removes a setting, so it falls back to its default. Deleting one that is
// not there is not an error.
func (s *Store) Delete(ctx context.Context, key string) error {
	if err := s.db.WithContext(ctx).Where("setting_key = ?", key).Delete(&row{}).Error; err != nil {
		return fmt.Errorf("delete setting %s: %w", key, err)
	}
	return nil
}

// All returns every stored setting by key. An empty table is an empty map and no
// error: it is what a first start reads.
func (s *Store) All(ctx context.Context) (map[string]Stored, error) {
	var rows []row
	if err := s.db.WithContext(ctx).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	out := make(map[string]Stored, len(rows))
	for _, r := range rows {
		out[r.Key] = Stored{Raw: r.Value, UpdatedBy: r.UpdatedBy, UpdatedAt: r.UpdatedAt.UTC()}
	}
	return out, nil
}
