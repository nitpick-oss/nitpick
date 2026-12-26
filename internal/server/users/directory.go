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
		return server.DirectoryEntry{Governed: true, Known: false, LocalAccount: true}, nil
	}
	if err != nil {
		return server.DirectoryEntry{}, fmt.Errorf("read local user status: %w", err)
	}
	return server.DirectoryEntry{
		Governed:     true,
		Known:        true,
		Active:       row.Active,
		Generation:   row.RevocationGen,
		LocalAccount: true,
	}, nil
}

// TrustedEmail is the address an administrator vouched for, for the identity provider to
// assert as verified. It is the address on the account, which only an administrator sets.
// An account with none answers server.ErrOperatorNamed when its user name was written for
// it, in the users file or on a locked invite, and is otherwise not verified: the person
// typed that name, and could have typed someone else's address.
func (s *Store) TrustedEmail(ctx context.Context, id server.Identity) (email string, verified bool, err error) {
	if id.Provider != "password" {
		return "", false, nil
	}
	if s.isStatic(id.Subject) {
		return "", false, server.ErrOperatorNamed
	}
	var row localUserRow
	err = s.db.WithContext(ctx).Where("username_key = ? AND active = ?", strings.ToLower(id.Subject), true).First(&row).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read a local user's email: %w", err)
	case row.Email != "":
		return row.Email, true, nil
	case row.UsernameLocked:
		return "", false, server.ErrOperatorNamed
	}
	return "", false, nil
}

var _ server.Directory = (*Directory)(nil)
