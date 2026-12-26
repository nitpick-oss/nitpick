package notary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/wire"
)

// ImportCounts say what ImportDir did with a data directory. Every file it looked
// at lands in exactly one of them, so a run can be checked against `ls`.
type ImportCounts struct {
	// Records and History were copied into the database.
	Records, History int
	// Present were already in the database and were left as they were.
	Present int
	// Skipped could not be read as a record, or are not one. Names lists them, to a
	// limit.
	Skipped int
	Names   []string
}

const maxSkippedNames = 20

func (c *ImportCounts) skip(name string) {
	c.Skipped++
	if len(c.Names) < maxSkippedNames {
		c.Names = append(c.Names, name)
	}
}

var historyName = regexp.MustCompile(`^([0-9a-f]{64})\.([0-9]+)\.json$`)

// ImportDir copies the records and the history of a directory the file store wrote
// into the database, once. A record the database already has is left alone, so
// running it again, or after the server has taken new records, never puts an older
// copy over a newer one. The directory is only read.
func (s *DBStore) ImportDir(ctx context.Context, dir string) (ImportCounts, error) {
	var c ImportCounts
	root, err := os.OpenRoot(dir)
	if err != nil {
		return c, fmt.Errorf("open import directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := importFiles(ctx, root, ".", &c, s.importRecord); err != nil {
		return c, err
	}
	info, err := root.Lstat("history")
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("stat import history: %w", err)
	}
	if !info.IsDir() {
		c.skip("history")
		return c, nil
	}
	err = importFiles(ctx, root, "history", &c, s.importHistory)
	return c, err
}

const maxRecordBytes = 32 << 20

func importFiles(ctx context.Context, root *os.Root, dir string, c *ImportCounts, importFile func(context.Context, string, []byte, os.FileInfo, *ImportCounts) error) error {
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(dir))
	if err != nil {
		return fmt.Errorf("read import directory %q: %w", dir, err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		name := filepath.Join(dir, entry.Name())
		b, info, err := readImportFile(root, name, entry)
		if err != nil {
			return fmt.Errorf("read import file %q: %w", name, err)
		}
		if info == nil {
			c.skip(name)
			continue
		}
		if err := importFile(ctx, name, b, info, c); err != nil {
			return err
		}
	}
	return nil
}

func readImportFile(root *os.Root, name string, entry os.DirEntry) ([]byte, os.FileInfo, error) {
	if !entry.Type().IsRegular() {
		return nil, nil, nil
	}
	before, err := entry.Info()
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > maxRecordBytes {
		return nil, nil, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return nil, nil, nil
	}
	// The directory entry size does not bound a file that grows after opening.
	b, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil || len(b) > maxRecordBytes {
		return nil, nil, err
	}
	return b, info, nil
}

func (s *DBStore) importRecord(ctx context.Context, p string, b []byte, info os.FileInfo, c *ImportCounts) error {
	name := filepath.Base(p)
	hash := strings.TrimSuffix(name, ".json")
	var rec wire.Record
	if !wire.ValidHash(hash) || json.Unmarshal(b, &rec) != nil || rec.Hash != hash {
		c.skip(name)
		return nil
	}
	rec.Provisional = rec.Provisional || strings.HasPrefix(rec.Source, "provisional:")
	body, err := json.Marshal(rec)
	if err != nil {
		c.skip(name)
		return nil
	}
	// The file's own time is when the record was last written, so a listing keeps
	// the order the file store had.
	next := rowFor(rec, body, info.ModTime().UTC())
	var moved bool
	err = s.db.Transact(ctx, func(tx *gorm.DB) error {
		moved = false
		_, found, err := lock(tx, hash)
		if err != nil {
			return err
		}
		if found {
			return nil
		}
		if err := tx.Create(&next).Error; err != nil {
			if database.IsDuplicate(err) {
				// A running server wrote this hash between the read and now. Read
				// again: the row is there, and counts as present.
				return database.ErrRetry
			}
			return err
		}
		moved = true
		return nil
	})
	if err != nil {
		return fmt.Errorf("import %s: %w", name, err)
	}
	if moved {
		c.Records++
	} else {
		c.Present++
	}
	return nil
}

func (s *DBStore) importHistory(ctx context.Context, p string, b []byte, info os.FileInfo, c *ImportCounts) error {
	name := filepath.Base(p)
	m := historyName.FindStringSubmatch(name)
	var rec wire.Record
	if m == nil || json.Unmarshal(b, &rec) != nil || rec.Hash != m[1] {
		c.skip("history/" + name)
		return nil
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		c.skip(p)
		return nil
	}
	rec.Provisional = rec.Provisional || strings.HasPrefix(rec.Source, "provisional:")
	var moved bool
	err = s.db.Transact(ctx, func(tx *gorm.DB) error {
		moved = false
		var have int64
		if err := tx.Model(&historyRow{}).Where("hash = ? AND kind = ? AND clears = ?", rec.Hash, "cleared", n).Count(&have).Error; err != nil {
			return err
		}
		if have > 0 {
			return nil
		}
		body, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if err := tx.Create(&historyRow{Hash: rec.Hash, Kind: "cleared", Clears: n, At: info.ModTime().UTC(), Body: body}).Error; err != nil {
			return err
		}
		moved = true
		return nil
	})
	if err != nil {
		return fmt.Errorf("import history/%s: %w", name, err)
	}
	if moved {
		c.History++
	} else {
		c.Present++
	}
	return nil
}
