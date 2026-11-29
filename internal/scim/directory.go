package scim

import (
	"context"
	"fmt"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// Directory answers the server's questions about the people SCIM manages. It is the
// server.Directory the server consults at sign-in and on every request, so a person
// SCIM switches off is refused at once.
type Directory struct{ store *Store }

// NewDirectory returns the directory over a store.
func NewDirectory(store *Store) *Directory { return &Directory{store: store} }

// Lookup implements server.Directory.
func (d *Directory) Lookup(ctx context.Context, provider, subject string) (server.DirectoryEntry, error) {
	s := d.store
	if provider != s.cfg.Provider {
		return server.DirectoryEntry{}, nil
	}
	key := s.subjectKey(subject)
	if key == "" {
		return server.DirectoryEntry{Governed: true}, nil
	}

	var revoked []revocationRow
	if err := s.db.WithContext(ctx).Where("subject_key = ?", key).Limit(1).Find(&revoked).Error; err != nil {
		return server.DirectoryEntry{}, fmt.Errorf("read the revocations: %w", err)
	}
	var generation uint64
	if len(revoked) > 0 {
		generation = revoked[0].Generation
	}

	col := "user_key"
	if s.cfg.match() == "externalId" {
		col = "external_id"
	}
	var rows []userRow
	if err := s.db.WithContext(ctx).Where(col+" = ?", key).Limit(2).Find(&rows).Error; err != nil {
		return server.DirectoryEntry{}, fmt.Errorf("read the user: %w", err)
	}
	if len(rows) > 1 {
		return server.DirectoryEntry{}, fmt.Errorf("more than one SCIM user matches %q", key)
	}
	if len(rows) == 0 {
		// A person SCIM removed stays refused: their old sessions are void and the
		// revocation says why. One it never listed follows the configuration.
		if len(revoked) > 0 || s.cfg.RequireProvisioned {
			return server.DirectoryEntry{Governed: true, Generation: generation}, nil
		}
		// Let in on the provider's word. The groups the provider reports for them are
		// still ignored when the directory is the authority for groups, since a name
		// there can be one a stranger registered.
		entry := server.DirectoryEntry{Governed: true, Provisional: true, Active: true}
		if s.cfg.groups() == GroupsDirectory {
			entry.ReplaceGroups = true
		}
		return entry, nil
	}

	u := rows[0]
	entry := server.DirectoryEntry{Governed: true, Known: true, Active: u.Active, Generation: generation}
	if !u.Active {
		return entry, nil
	}
	var names []string
	err := s.db.WithContext(ctx).Table("scim_members AS m").
		Joins("JOIN scim_groups AS g ON g.id = m.group_id").
		Where("m.user_id = ?", u.ID).Order("g.display_name").Pluck("g.display_name", &names).Error
	if err != nil {
		return server.DirectoryEntry{}, fmt.Errorf("read the groups: %w", err)
	}
	switch s.cfg.groups() {
	case GroupsDirectory:
		entry.Groups, entry.ReplaceGroups = names, true
	case GroupsBoth:
		entry.Groups = names
	}
	return entry, nil
}

var _ server.Directory = (*Directory)(nil)
