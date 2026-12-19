package users

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// Directory enforces activation and session revocation for database-backed
// password accounts on every request. Static users_file accounts are left
// ungoverned so break-glass operators cannot be locked out by database state.
type Directory struct {
	store     *Store
	hasStatic func(string) bool
}

// NewDirectory returns a server.Directory over store.
func NewDirectory(store *Store, hasStatic func(string) bool) *Directory {
	return &Directory{store: store, hasStatic: hasStatic}
}

// Lookup implements server.Directory.
func (d *Directory) Lookup(ctx context.Context, provider, subject string) (server.DirectoryEntry, error) {
	if provider != "password" {
		return server.DirectoryEntry{}, nil
	}
	if d.hasStatic != nil && d.hasStatic(subject) {
		return server.DirectoryEntry{}, nil
	}
	var row localUserRow
	err := d.store.db.WithContext(ctx).Where("username_key = ?", strings.ToLower(subject)).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return server.DirectoryEntry{Governed: true, Known: false}, nil
	}
	if err != nil {
		return server.DirectoryEntry{}, fmt.Errorf("read local user status: %w", err)
	}
	return server.DirectoryEntry{
		Governed:   true,
		Known:      true,
		Active:     row.Active,
		Generation: row.RevocationGen,
	}, nil
}

var _ server.Directory = (*Directory)(nil)
