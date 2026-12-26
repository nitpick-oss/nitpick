package scim

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/database"
)

// Config says how SCIM people are matched to the people who sign in.
type Config struct {
	// Provider is the sign-in provider SCIM governs: "oidc", "saml" or "oauth2". Only
	// people who sign in through it are checked against the directory.
	Provider string

	// Match is the SCIM attribute that equals the provider's name for a person:
	// "userName" (the default) or "externalId". Entra ID gives an OpenID Connect
	// provider the object id as externalId and the principal name as userName, so which
	// one is right depends on what the provider reports as the subject.
	Match string

	// RequireProvisioned refuses a sign-in from anyone SCIM has not listed. With it
	// off, a person SCIM never heard of may sign in by the provider's say alone, and a
	// person SCIM lists follows SCIM.
	RequireProvisioned bool

	// BaseURL is the public address of the server, for the location of each resource.
	BaseURL string

	// Groups says whose groups a governed person has: "directory" (the default) means the
	// groups SCIM lists and no others, "provider" means the groups the sign-in provider
	// reports and none from SCIM, and "both" joins them. A name the provider reports can
	// be one a stranger registered, such as a GitHub organisation, so it is not trusted
	// to mean what a SCIM group of the same name means.
	Groups string
}

// Group modes.
const (
	GroupsDirectory = "directory"
	GroupsProvider  = "provider"
	GroupsBoth      = "both"
)

func (c Config) groups() string {
	switch c.Groups {
	case GroupsProvider, GroupsBoth:
		return c.Groups
	}
	return GroupsDirectory
}

func (c Config) match() string {
	if c.Match == "externalId" {
		return "externalId"
	}
	return "userName"
}

type userRow struct {
	ID          string    `gorm:"primaryKey;size:36"`
	UserName    string    `gorm:"size:255;not null"`
	UserKey     string    `gorm:"size:255;not null;uniqueIndex:idx_scim_user_key"`
	ExternalID  *string   `gorm:"size:255;uniqueIndex:idx_scim_user_ext"`
	DisplayName string    `gorm:"size:255"`
	GivenName   string    `gorm:"size:255"`
	FamilyName  string    `gorm:"size:255"`
	Emails      string    `gorm:"type:text"`
	EmailKey    string    `gorm:"size:320;index:idx_scim_user_email"`
	Active      bool      `gorm:"not null"`
	CreatedAt   time.Time `gorm:"precision:6;not null;index:idx_scim_user_created"`
	UpdatedAt   time.Time `gorm:"precision:6;not null"`
}

func (userRow) TableName() string { return "scim_users" }

type groupRow struct {
	ID          string    `gorm:"primaryKey;size:36"`
	DisplayName string    `gorm:"size:255;not null;uniqueIndex:idx_scim_group_name"`
	ExternalID  *string   `gorm:"size:255;uniqueIndex:idx_scim_group_ext"`
	CreatedAt   time.Time `gorm:"precision:6;not null;index:idx_scim_group_created"`
	UpdatedAt   time.Time `gorm:"precision:6;not null"`
}

func (groupRow) TableName() string { return "scim_groups" }

type memberRow struct {
	GroupID string `gorm:"primaryKey;size:36"`
	UserID  string `gorm:"primaryKey;size:36;index:idx_scim_member_user"`
}

func (memberRow) TableName() string { return "scim_members" }

// revocationRow counts the times a person's sessions were revoked. A session records
// the count it began under and is void once the count is higher. It outlives the user
// row, so removing a person and adding them again does not bring back a session they
// had before, and it is a counter and not a time so that servers whose clocks differ
// agree on which sessions were ended.
type revocationRow struct {
	SubjectKey string `gorm:"primaryKey;size:255"`
	Generation uint64 `gorm:"not null"`
}

func (revocationRow) TableName() string { return "scim_revocations" }

// Models are the tables this package keeps, for the migration.
func Models() []any { return []any{&userRow{}, &groupRow{}, &memberRow{}, &revocationRow{}} }

// Errors the HTTP layer turns into SCIM errors.
var (
	ErrNotFound   = errors.New("resource not found")
	ErrUniqueness = errors.New("the userName, externalId or displayName is already in use")
	ErrInvalid    = errors.New("invalid value")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Store keeps the people and groups a provisioning feed manages.
type Store struct {
	db  *database.DB
	cfg Config
	now func() time.Time
}

// NewStore returns a store over db. The tables must have been migrated with Models.
func NewStore(db *database.DB, cfg Config) *Store {
	return &Store{db: db, cfg: cfg, now: func() time.Time { return time.Now().UTC() }}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func userKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func nonEmpty(p *string) *string {
	if p == nil || strings.TrimSpace(*p) == "" {
		return nil
	}
	v := strings.TrimSpace(*p)
	return &v
}

// subjectKey is the key a sign-in's subject is looked up by, and a revocation kept
// under, for this configuration.
func (s *Store) subjectKey(subject string) string {
	if s.cfg.match() == "externalId" {
		return strings.TrimSpace(subject)
	}
	return userKey(subject)
}

// keyOf is the subject key of a stored user: the value of the attribute SCIM is
// matched on. A user with no value has no key and cannot be matched.
func (s *Store) keyOf(u userRow) string {
	if s.cfg.match() == "externalId" {
		if u.ExternalID == nil {
			return ""
		}
		return *u.ExternalID
	}
	return u.UserKey
}

func (s *Store) revoke(tx *gorm.DB, key string) error {
	if key == "" {
		return nil
	}
	// One statement, so two revocations at once count as two. The table is named in the
	// expression because Postgres calls an unqualified column in it ambiguous.
	row := revocationRow{SubjectKey: key, Generation: 1}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "subject_key"}},
		DoUpdates: clause.Assignments(map[string]any{"generation": gorm.Expr("scim_revocations.generation + 1")}),
	}).Create(&row).Error
}

func (s *Store) location(kind, id string) string {
	return strings.TrimRight(s.cfg.BaseURL, "/") + "/scim/v2/" + kind + "/" + id
}

func marshalEmails(es []Email) (string, string) {
	if len(es) == 0 {
		return "", ""
	}
	b, _ := json.Marshal(es)
	key := ""
	for _, e := range es {
		if e.Primary {
			key = strings.ToLower(e.Value)
			break
		}
	}
	if key == "" {
		key = strings.ToLower(es[0].Value)
	}
	return string(b), key
}

func (s *Store) userResource(r userRow, groups []Ref) User {
	u := User{
		Schemas: []string{SchemaUser}, ID: r.ID, UserName: r.UserName, DisplayName: r.DisplayName, Active: r.Active, Groups: groups,
		Meta: Meta{ResourceType: "User", Created: r.CreatedAt, LastModified: r.UpdatedAt, Location: s.location("Users", r.ID)},
	}
	if r.ExternalID != nil {
		u.ExternalID = *r.ExternalID
	}
	if r.GivenName != "" || r.FamilyName != "" {
		u.Name = &Name{GivenName: r.GivenName, FamilyName: r.FamilyName, Formatted: strings.TrimSpace(r.GivenName + " " + r.FamilyName)}
	}
	if r.Emails != "" {
		_ = json.Unmarshal([]byte(r.Emails), &u.Emails)
	}
	return u
}

// groupsOf returns the groups each of the users is in, keyed by user id.
func (s *Store) groupsOf(ctx context.Context, ids []string) (map[string][]Ref, error) {
	out := map[string][]Ref{}
	if len(ids) == 0 {
		return out, nil
	}
	type pair struct{ UserID, GroupID, DisplayName string }
	var rows []pair
	err := s.db.WithContext(ctx).Table("scim_members AS m").
		Select("m.user_id AS user_id, g.id AS group_id, g.display_name AS display_name").
		Joins("JOIN scim_groups AS g ON g.id = m.group_id").
		Where("m.user_id IN ?", ids).Order("g.display_name").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("read the groups of users: %w", err)
	}
	for _, p := range rows {
		out[p.UserID] = append(out[p.UserID], Ref{Value: p.GroupID, Ref: s.location("Groups", p.GroupID), Display: p.DisplayName})
	}
	return out, nil
}

func (s *Store) validateFullUser(in userInput) error {
	if err := validateUser(in, true); err != nil {
		return invalid("%v", err)
	}
	if s.cfg.match() == "externalId" && nonEmpty(in.ExternalID) == nil {
		return invalid("externalId is required when it is the match attribute")
	}
	return nil
}

// CreateUser adds a person.
func (s *Store) CreateUser(ctx context.Context, in userInput) (User, string, error) {
	if err := s.validateFullUser(in); err != nil {
		return User{}, "", err
	}
	now := s.now()
	row := userRow{ID: newID(), UserName: strings.TrimSpace(in.UserName), UserKey: userKey(in.UserName), ExternalID: nonEmpty(in.ExternalID), Active: true, CreatedAt: now, UpdatedAt: now}
	applyUser(&row, in)
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		if database.IsDuplicate(err) {
			return User{}, "", ErrUniqueness
		}
		return User{}, "", fmt.Errorf("write the user: %w", err)
	}
	return s.userResource(row, nil), row.UserName, nil
}

// applyUser copies the fields the client sent onto a row.
func applyUser(r *userRow, in userInput) {
	if in.DisplayName != nil {
		r.DisplayName = *in.DisplayName
	}
	if in.GivenName != nil {
		r.GivenName = *in.GivenName
	}
	if in.FamilyName != nil {
		r.FamilyName = *in.FamilyName
	}
	if in.Emails != nil {
		r.Emails, r.EmailKey = marshalEmails(*in.Emails)
	}
	if in.Active != nil {
		r.Active = *in.Active
	}
}

// GetUser returns one person.
func (s *Store) GetUser(ctx context.Context, id string) (User, error) {
	var row userRow
	res := s.db.WithContext(ctx).Where("id = ?", id).Limit(1).Find(&row)
	if res.Error != nil {
		return User{}, fmt.Errorf("read the user: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return User{}, ErrNotFound
	}
	groups, err := s.groupsOf(ctx, []string{id})
	if err != nil {
		return User{}, err
	}
	return s.userResource(row, groups[id]), nil
}

var userColumns = map[string]column{
	"id":              {name: "id"},
	"username":        {name: "user_key", keyed: true},
	"externalid":      {name: "external_id"},
	"displayname":     {name: "display_name", fold: true},
	"active":          {name: "active", boolean: true},
	"name.givenname":  {name: "given_name", fold: true},
	"name.familyname": {name: "family_name", fold: true},
	"emails.value":    {name: "email_key", keyed: true},
	"emails":          {name: "email_key", keyed: true},
}

// ListUsers returns a page of people matching the filter, and how many match in all.
func (s *Store) ListUsers(ctx context.Context, filter string, start, count int) ([]User, int, error) {
	tx := s.db.WithContext(ctx).Model(&userRow{})
	if strings.TrimSpace(filter) != "" {
		n, err := parseFilter(filter)
		if err != nil {
			return nil, 0, err
		}
		where, args, err := sqlOf(n, userColumns)
		if err != nil {
			return nil, 0, err
		}
		tx = tx.Where(where, args...)
	}
	var total int64
	if err := tx.Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count the users: %w", err)
	}
	var rows []userRow
	if count > 0 {
		if err := tx.Order("created_at, id").Offset(start - 1).Limit(count).Find(&rows).Error; err != nil {
			return nil, 0, fmt.Errorf("read the users: %w", err)
		}
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	groups, err := s.groupsOf(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	out := make([]User, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.userResource(r, groups[r.ID]))
	}
	return out, int(total), nil
}

// ReplaceUser sets every writable attribute of a person to what the client sent. It
// returns the user, the actions the change amounts to, and the user's name.
func (s *Store) ReplaceUser(ctx context.Context, id string, in userInput) (User, []string, error) {
	if err := s.validateFullUser(in); err != nil {
		return User{}, nil, err
	}
	// A replace clears what the client left out.
	if in.DisplayName == nil {
		e := ""
		in.DisplayName = &e
	}
	if in.GivenName == nil {
		e := ""
		in.GivenName, in.FamilyName = &e, &e
	}
	if in.Emails == nil {
		in.Emails = &[]Email{}
	}
	// A PUT that leaves out active keeps what is stored. Treating it as true would let a
	// client that does not send the attribute switch a deactivated person back on.
	return s.change(ctx, id, func(r *userRow) error {
		r.UserName, r.UserKey, r.ExternalID = strings.TrimSpace(in.UserName), userKey(in.UserName), nonEmpty(in.ExternalID)
		applyUser(r, in)
		return nil
	})
}

// PatchUser applies the operations of a PATCH request to a person.
func (s *Store) PatchUser(ctx context.Context, id string, ops []patchOp) (User, []string, error) {
	return s.change(ctx, id, func(r *userRow) error { return patchUser(r, ops) })
}

// change reads a user for update, lets fn change it, and writes it back. When the
// change switches the person off or changes the name they sign in by, their sessions
// are revoked in the same transaction, so there is no moment when the user is changed
// and their sessions are not.
func (s *Store) change(ctx context.Context, id string, fn func(*userRow) error) (User, []string, error) {
	var out userRow
	var actions []string
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		actions = actions[:0]
		var row userRow
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Limit(1).Find(&row)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		before := row
		if err := fn(&row); err != nil {
			return err
		}
		if err := validateRow(row); err != nil {
			return err
		}
		row.UpdatedAt = s.now()
		if err := tx.Save(&row).Error; err != nil {
			if database.IsDuplicate(err) {
				return ErrUniqueness
			}
			return err
		}
		// The sessions of the name the person had are ended once however many of the
		// changes below call for it: the count says how many times they were ended.
		oldKey, newKey := s.keyOf(before), s.keyOf(row)
		revokeOld := false
		if before.Active && !row.Active {
			actions = append(actions, "deactivate")
			revokeOld = true
		}
		if !before.Active && row.Active {
			actions = append(actions, "activate")
		}
		if oldKey != newKey {
			actions = append(actions, "rename")
			revokeOld = true
		}
		if revokeOld {
			if err := s.revoke(tx, oldKey); err != nil {
				return err
			}
		}
		out = row
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUniqueness) || errors.Is(err, ErrInvalid) {
			return User{}, nil, err
		}
		return User{}, nil, fmt.Errorf("change the user: %w", err)
	}
	groups, err := s.groupsOf(ctx, []string{id})
	if err != nil {
		return User{}, nil, err
	}
	return s.userResource(out, groups[id]), append([]string(nil), actions...), nil
}

func validateRow(r userRow) error {
	if strings.TrimSpace(r.UserName) == "" {
		return invalid("userName is required")
	}
	return validateUser(userInput{UserName: r.UserName, ExternalID: r.ExternalID}, true)
}

// DeleteUser removes a person and revokes their sessions.
func (s *Store) DeleteUser(ctx context.Context, id string) (string, error) {
	var name string
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var row userRow
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Limit(1).Find(&row)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		name = row.UserName
		if err := s.revoke(tx, s.keyOf(row)); err != nil {
			return err
		}
		if err := tx.Delete(&memberRow{}, "user_id = ?", id).Error; err != nil {
			return err
		}
		return tx.Delete(&userRow{}, "id = ?", id).Error
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", err
		}
		return "", fmt.Errorf("delete the user: %w", err)
	}
	return name, nil
}

func (s *Store) groupResource(r groupRow, members []Ref) Group {
	g := Group{
		Schemas: []string{SchemaGroup}, ID: r.ID, DisplayName: r.DisplayName, Members: members,
		Meta: Meta{ResourceType: "Group", Created: r.CreatedAt, LastModified: r.UpdatedAt, Location: s.location("Groups", r.ID)},
	}
	if r.ExternalID != nil {
		g.ExternalID = *r.ExternalID
	}
	return g
}

func (s *Store) membersOf(ctx context.Context, ids []string) (map[string][]Ref, error) {
	out := map[string][]Ref{}
	if len(ids) == 0 {
		return out, nil
	}
	type pair struct{ GroupID, UserID, UserName string }
	var rows []pair
	err := s.db.WithContext(ctx).Table("scim_members AS m").
		Select("m.group_id AS group_id, u.id AS user_id, u.user_name AS user_name").
		Joins("JOIN scim_users AS u ON u.id = m.user_id").
		Where("m.group_id IN ?", ids).Order("u.user_key").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("read the members of groups: %w", err)
	}
	for _, p := range rows {
		out[p.GroupID] = append(out[p.GroupID], Ref{Value: p.UserID, Ref: s.location("Users", p.UserID), Display: p.UserName, Type: "User"})
	}
	return out, nil
}

// CreateGroup adds a group, with its members when the client names them.
func (s *Store) CreateGroup(ctx context.Context, in groupInput) (Group, error) {
	if err := validateGroup(in, true); err != nil {
		return Group{}, invalid("%v", err)
	}
	now := s.now()
	row := groupRow{ID: newID(), DisplayName: strings.TrimSpace(in.DisplayName), ExternalID: nonEmpty(in.ExternalID), CreatedAt: now, UpdatedAt: now}
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			if database.IsDuplicate(err) {
				return ErrUniqueness
			}
			return err
		}
		if in.Members != nil {
			return setMembers(tx, row.ID, *in.Members)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrUniqueness) || errors.Is(err, ErrInvalid) {
			return Group{}, err
		}
		return Group{}, fmt.Errorf("write the group: %w", err)
	}
	return s.GetGroup(ctx, row.ID)
}

// setMembers makes the group's members exactly ids.
func setMembers(tx *gorm.DB, groupID string, ids []string) error {
	seen := map[string]bool{}
	var unique []string
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if len(unique) > maxMembers {
		return invalid("a group holds at most %d members", maxMembers)
	}
	if len(unique) > 0 {
		var have []string
		if err := tx.Model(&userRow{}).Where("id IN ?", unique).Pluck("id", &have).Error; err != nil {
			return err
		}
		if len(have) != len(unique) {
			return invalid("a member is not a user this server knows")
		}
	}
	if err := tx.Delete(&memberRow{}, "group_id = ?", groupID).Error; err != nil {
		return err
	}
	for _, id := range unique {
		if err := tx.Create(&memberRow{GroupID: groupID, UserID: id}).Error; err != nil {
			return err
		}
	}
	return nil
}

// GetGroup returns one group with its members.
func (s *Store) GetGroup(ctx context.Context, id string) (Group, error) {
	var row groupRow
	res := s.db.WithContext(ctx).Where("id = ?", id).Limit(1).Find(&row)
	if res.Error != nil {
		return Group{}, fmt.Errorf("read the group: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return Group{}, ErrNotFound
	}
	members, err := s.membersOf(ctx, []string{id})
	if err != nil {
		return Group{}, err
	}
	return s.groupResource(row, members[id]), nil
}

var groupColumns = map[string]column{
	"id":          {name: "id"},
	"displayname": {name: "display_name", keyed: false, fold: true},
	"externalid":  {name: "external_id"},
}

// ListGroups returns a page of groups matching the filter.
func (s *Store) ListGroups(ctx context.Context, filter string, start, count int) ([]Group, int, error) {
	tx := s.db.WithContext(ctx).Model(&groupRow{})
	if strings.TrimSpace(filter) != "" {
		n, err := parseFilter(filter)
		if err != nil {
			return nil, 0, err
		}
		where, args, err := sqlOf(n, groupColumns)
		if err != nil {
			return nil, 0, err
		}
		tx = tx.Where(where, args...)
	}
	var total int64
	if err := tx.Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count the groups: %w", err)
	}
	var rows []groupRow
	if count > 0 {
		if err := tx.Order("created_at, id").Offset(start - 1).Limit(count).Find(&rows).Error; err != nil {
			return nil, 0, fmt.Errorf("read the groups: %w", err)
		}
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	members, err := s.membersOf(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	out := make([]Group, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.groupResource(r, members[r.ID]))
	}
	return out, int(total), nil
}

// ReplaceGroup sets a group to what the client sent.
func (s *Store) ReplaceGroup(ctx context.Context, id string, in groupInput) (Group, error) {
	if err := validateGroup(in, true); err != nil {
		return Group{}, invalid("%v", err)
	}
	if in.Members == nil {
		none := []string{}
		in.Members = &none
	}
	return s.changeGroup(ctx, id, func(tx *gorm.DB, r *groupRow) error {
		r.DisplayName, r.ExternalID = strings.TrimSpace(in.DisplayName), nonEmpty(in.ExternalID)
		return setMembers(tx, r.ID, *in.Members)
	})
}

// PatchGroup applies the operations of a PATCH request to a group.
func (s *Store) PatchGroup(ctx context.Context, id string, ops []patchOp) (Group, error) {
	return s.changeGroup(ctx, id, func(tx *gorm.DB, r *groupRow) error { return patchGroup(tx, r, ops) })
}

func (s *Store) changeGroup(ctx context.Context, id string, fn func(*gorm.DB, *groupRow) error) (Group, error) {
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var row groupRow
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Limit(1).Find(&row)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		if err := fn(tx, &row); err != nil {
			return err
		}
		if strings.TrimSpace(row.DisplayName) == "" {
			return invalid("displayName is required")
		}
		row.UpdatedAt = s.now()
		if err := tx.Save(&row).Error; err != nil {
			if database.IsDuplicate(err) {
				return ErrUniqueness
			}
			return err
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUniqueness) || errors.Is(err, ErrInvalid) || errors.Is(err, errInvalidMemberPath) {
			return Group{}, err
		}
		return Group{}, fmt.Errorf("change the group: %w", err)
	}
	return s.GetGroup(ctx, id)
}

// DeleteGroup removes a group and its memberships.
func (s *Store) DeleteGroup(ctx context.Context, id string) (string, error) {
	var name string
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var row groupRow
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Limit(1).Find(&row)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		name = row.DisplayName
		if err := tx.Delete(&memberRow{}, "group_id = ?", id).Error; err != nil {
			return err
		}
		return tx.Delete(&groupRow{}, "id = ?", id).Error
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", err
		}
		return "", fmt.Errorf("delete the group: %w", err)
	}
	return name, nil
}
