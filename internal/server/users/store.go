// Package users manages database-backed local accounts, single-use invite links,
// and single-use password reset tokens.
package users

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	netmail "net/mail"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
)

const (
	// InvitePrefix begins every invite token so leaked URLs are recognizable.
	InvitePrefix = "npi_"
	// ResetPrefix begins every password reset token so leaked URLs are recognizable.
	ResetPrefix = "npr_"

	// DefaultInviteDays applies when CreateInvite receives a zero expiry.
	DefaultInviteDays = 7
	// MaxInviteDays bounds how long an invite may stay valid.
	MaxInviteDays = 90
	// MaxPendingInvites bounds active unredeemed invites kept in the database.
	MaxPendingInvites = 500

	// DefaultResetHours applies when CreateReset receives a zero expiry.
	DefaultResetHours = 24
	// MaxResetHours bounds how long a password reset link may stay valid.
	MaxResetHours = 168

	// MinPasswordLen is the shortest password accepted on signup or reset.
	MinPasswordLen = 12
	// MaxPasswordLen bounds password input length before argon2id hashing.
	MaxPasswordLen = 1024

	lastLoginEvery = time.Minute
)

var (
	// ErrInvalid reports that a caller supplied malformed user or invite fields.
	ErrInvalid = errors.New("invalid input")
	// ErrNotFound is returned when a user or invite does not exist.
	ErrNotFound = errors.New("not found")
	// ErrUsernameTaken is returned when a username already exists in the database or users file.
	ErrUsernameTaken = errors.New("username already exists")
	// ErrInviteUnavailable is returned when an invite token is unknown, expired, or already redeemed.
	ErrInviteUnavailable = errors.New("invite is invalid, expired, or already used")
	// ErrResetUnavailable is returned when a reset token is unknown, expired, used, or belongs to an inactive user.
	ErrResetUnavailable = errors.New("password reset link is invalid, expired, or already used")
	// ErrTooManyInvites is returned when MaxPendingInvites are already open.
	ErrTooManyInvites = fmt.Errorf("%w: at most %d pending invites are allowed; revoke one first", ErrInvalid, MaxPendingInvites)
)

type localUserRow struct {
	ID            uint       `gorm:"primaryKey;autoIncrement"`
	Username      string     `gorm:"size:100;not null"`
	UsernameKey   string     `gorm:"size:100;not null;uniqueIndex:idx_local_user_key"`
	Email         string     `gorm:"size:254;not null;default:''"`
	PasswordHash  string     `gorm:"size:256;not null"`
	Active        bool       `gorm:"not null;default:true"`
	RevocationGen uint64     `gorm:"not null;default:0"`
	CreatedBy     string     `gorm:"size:200;not null;default:''"`
	CreatedAt     time.Time  `gorm:"precision:6;not null"`
	UpdatedAt     time.Time  `gorm:"precision:6;not null"`
	LastLoginAt   *time.Time `gorm:"precision:6"`
	// UsernameLocked is true when the invite fixed the user name, so an administrator
	// wrote it. A row from before the column is false: who chose its name is not known.
	UsernameLocked bool `gorm:"not null;default:false"`
}

func (localUserRow) TableName() string { return "local_users" }

// generationRow is where a deleted account's revocation count stopped. An account made
// later under the name starts above it, so a session of the old one is void and not
// revived by a count that began again at zero.
type generationRow struct {
	UsernameKey string `gorm:"size:100;primaryKey"`
	Generation  uint64 `gorm:"not null"`
}

func (generationRow) TableName() string { return "local_user_generations" }

type inviteRow struct {
	ID        uint       `gorm:"primaryKey;autoIncrement"`
	TokenHash string     `gorm:"size:64;not null;uniqueIndex:idx_user_invite_hash"`
	Hint      string     `gorm:"size:8;not null"`
	Username  string     `gorm:"size:100;not null;default:''"`
	Email     string     `gorm:"size:254;not null;default:''"`
	RolesJSON string     `gorm:"type:text;not null"`
	Note      string     `gorm:"size:200;not null;default:''"`
	CreatedBy string     `gorm:"size:200;not null;default:''"`
	CreatedAt time.Time  `gorm:"precision:6;not null"`
	ExpiresAt time.Time  `gorm:"precision:6;not null;index:idx_user_invite_expires"`
	UsedAt    *time.Time `gorm:"precision:6"`
	UsedBy    string     `gorm:"size:200;not null;default:''"`
}

func (inviteRow) TableName() string { return "user_invites" }

type resetRow struct {
	ID        uint       `gorm:"primaryKey;autoIncrement"`
	UserID    uint       `gorm:"not null;index:idx_password_reset_user"`
	TokenHash string     `gorm:"size:64;not null;uniqueIndex:idx_password_reset_hash"`
	Hint      string     `gorm:"size:8;not null"`
	CreatedBy string     `gorm:"size:200;not null;default:''"`
	CreatedAt time.Time  `gorm:"precision:6;not null"`
	ExpiresAt time.Time  `gorm:"precision:6;not null"`
	UsedAt    *time.Time `gorm:"precision:6"`
	// SelfService marks a link anyone can ask for by naming the account. It may replace
	// another of its kind and never one an administrator made.
	SelfService bool `gorm:"not null;default:false"`
}

func (resetRow) TableName() string { return "password_resets" }

// Models returns the SQL tables this package migrates.
func Models() []any {
	return []any{&localUserRow{}, &inviteRow{}, &resetRow{}, &generationRow{}}
}

// User is a database-backed local account as returned by the admin API.
// It never exposes the password hash.
type User struct {
	ID            uint       `json:"id"`
	Username      string     `json:"username"`
	Email         string     `json:"email"`
	Source        string     `json:"source"`
	Active        bool       `json:"active"`
	RevocationGen uint64     `json:"revocation_gen"`
	CreatedBy     string     `json:"created_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	LastLoginAt   *time.Time `json:"last_login_at"`
}

func userOf(r localUserRow) User {
	return User{
		ID:            r.ID,
		Username:      r.Username,
		Email:         r.Email,
		Source:        "database",
		Active:        r.Active,
		RevocationGen: r.RevocationGen,
		CreatedBy:     r.CreatedBy,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
		LastLoginAt:   r.LastLoginAt,
	}
}

// Invite is a single-use onboarding link as listed by the admin API.
// It never carries the raw token or its hash.
type Invite struct {
	ID        uint       `json:"id"`
	Hint      string     `json:"hint"`
	Username  string     `json:"username"`
	Email     string     `json:"email"`
	Roles     []string   `json:"roles"`
	Note      string     `json:"note"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at"`
	UsedBy    string     `json:"used_by"`
	Status    string     `json:"status"`
}

func inviteOf(r inviteRow, now time.Time) Invite {
	var roles []string
	if err := json.Unmarshal([]byte(r.RolesJSON), &roles); err != nil || roles == nil {
		roles = []string{}
	}
	status := "pending"
	switch {
	case r.UsedAt != nil:
		status = "used"
	case !r.ExpiresAt.After(now):
		status = "expired"
	}
	return Invite{
		ID:        r.ID,
		Hint:      r.Hint,
		Username:  r.Username,
		Email:     r.Email,
		Roles:     roles,
		Note:      r.Note,
		CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt,
		ExpiresAt: r.ExpiresAt,
		UsedAt:    r.UsedAt,
		UsedBy:    r.UsedBy,
		Status:    status,
	}
}

// PasswordReset describes a single-use password reset link without its secret.
type PasswordReset struct {
	ID        uint      `json:"id"`
	UserID    uint      `json:"user_id"`
	Username  string    `json:"username"`
	Hint      string    `json:"hint"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ResetLookup is the public information shown on the password reset page.
type ResetLookup struct {
	UserID    uint
	Username  string
	ExpiresAt time.Time
}

// NewInviteRequest specifies an invite to create.
type NewInviteRequest struct {
	Username      string
	Email         string
	Roles         []string
	Note          string
	ExpiresInDays int
}

// RedeemResult reports the account and roles produced by redeeming a local invite.
type RedeemResult struct {
	User   User
	Invite Invite
}

// Store persists local accounts, invites, and password reset tokens in SQL.
type Store struct {
	db        *database.DB
	hasStatic func(string) bool
	reserved  ReservedUsernameFunc
	now       func() time.Time
	// OnError receives non-fatal persistence errors such as last-login updates.
	OnError func(op string, err error)
}

// NewStore builds a Store backed by db. Tables must be migrated with Models.
func NewStore(db *database.DB) *Store {
	return &Store{
		db:  db,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// WithStaticUsers registers a check for accounts defined in a static users_file
// so database accounts and invites never collide with break-glass accounts.
func (s *Store) WithStaticUsers(has func(string) bool) *Store {
	s.hasStatic = has
	return s
}

// ReservedUsernameFunc reports whether role rules already name a password username. It runs
// inside the redemption's transaction.
type ReservedUsernameFunc func(ctx context.Context, tx *gorm.DB, username string) (bool, error)

// WithReservedUsernames registers the check a self-chosen username must pass. Without it an
// invitee could take a name that has rules waiting for it and hold their roles. A username
// an administrator locked on the invite is not checked, since they gave it on purpose.
func (s *Store) WithReservedUsernames(reserved ReservedUsernameFunc) *Store {
	s.reserved = reserved
	return s
}

func (s *Store) fail(op string, err error) {
	if s.OnError != nil {
		s.OnError(op, err)
	}
}

func (s *Store) isStatic(username string) bool {
	return s.hasStatic != nil && s.hasStatic(username)
}

// ValidateUsername checks that a local username is safe for login and role rules.
func ValidateUsername(name string) error {
	if name == "" || len(name) > 100 {
		return fmt.Errorf("%w: username must be 1 to 100 characters", ErrInvalid)
	}
	if strings.ContainsAny(name, " \t\r\n:") || hasControl(name) {
		return fmt.Errorf("%w: username must not contain spaces, colons, or control characters", ErrInvalid)
	}
	return nil
}

// ValidatePassword checks that a new password meets length bounds.
func ValidatePassword(password string) error {
	if len(password) < MinPasswordLen {
		return fmt.Errorf("%w: password must be at least %d characters", ErrInvalid, MinPasswordLen)
	}
	if len(password) > MaxPasswordLen {
		return fmt.Errorf("%w: password must be at most %d bytes", ErrInvalid, MaxPasswordLen)
	}
	return nil
}

// ValidateEmail checks an optional email address and returns its normalized address.
func ValidateEmail(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > 254 || hasControl(raw) {
		return "", fmt.Errorf("%w: email address is invalid", ErrInvalid)
	}
	parsed, err := netmail.ParseAddress(raw)
	if err != nil || parsed.Address != raw {
		return "", fmt.Errorf("%w: email must be a plain address such as user@example.com", ErrInvalid)
	}
	return parsed.Address, nil
}

// ListUsers returns all database-backed local users, oldest first.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	var rows []localUserRow
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read local users: %w", err)
	}
	out := make([]User, 0, len(rows))
	for _, r := range rows {
		out = append(out, userOf(r))
	}
	return out, nil
}

// GetUser returns one database-backed local user by ID.
func (s *Store) GetUser(ctx context.Context, id uint) (User, error) {
	var row localUserRow
	err := s.db.WithContext(ctx).First(&row, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("read local user: %w", err)
	}
	return userOf(row), nil
}

// SetActive enables or disables a database-backed local user. Disabling also
// increments revocation_gen so active sessions end on the next request.
func (s *Store) SetActive(ctx context.Context, id uint, active bool) (User, error) {
	return s.SetActiveWith(ctx, id, active, AccountChange{})
}

// SetActiveWith is SetActive with the checks and cleanup of change in its transaction.
// Disabling also removes the pending invites the user made, which would otherwise let
// them back in under another name.
func (s *Store) SetActiveWith(ctx context.Context, id uint, active bool, change AccountChange) (User, error) {
	now := s.now()
	var updated localUserRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var err error
		if updated, err = s.lockForChange(tx, id, change); err != nil {
			return err
		}
		updated.Active = active
		if !active {
			updated.RevocationGen++
		}
		updated.UpdatedAt = now
		if err := tx.Model(&localUserRow{}).Where("id = ?", id).Updates(map[string]any{
			"active":         updated.Active,
			"revocation_gen": updated.RevocationGen,
			"updated_at":     updated.UpdatedAt,
		}).Error; err != nil {
			return fmt.Errorf("update local user: %w", err)
		}
		if !active {
			if err := s.RevokePendingInvitesByCreatorInTx(tx, principal(updated.Username)); err != nil {
				return err
			}
		}
		if change.After != nil {
			return change.After(tx, userOf(updated))
		}
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return userOf(updated), nil
}

// ErrCallerInactive is returned when the administrator making a change was disabled or
// deleted before it could commit.
var ErrCallerInactive = errors.New("the account making this change is no longer active")

// AccountChange is what runs with disabling, enabling or deleting an account, in the
// same transaction. The zero value adds nothing.
type AccountChange struct {
	// Caller is the local username of the administrator making the change, or "" when they
	// signed in another way. The caller's row is locked with the target's, in id order, so
	// of two administrators removing each other the second finds itself removed.
	Caller string
	// Check runs once both rows are locked and refuses the change by returning an error.
	Check func(tx *gorm.DB) error
	// After runs once the account has changed. An error undoes the change.
	After func(tx *gorm.DB, target User) error
}

// CheckActiveInTx returns ErrCallerInactive unless username is an active account, in the
// database or the users file.
func (s *Store) CheckActiveInTx(tx *gorm.DB, username string) error {
	if s.isStatic(username) {
		return nil
	}
	var n int64
	if err := tx.Model(&localUserRow{}).Where("username_key = ? AND active = ?", strings.ToLower(username), true).Count(&n).Error; err != nil {
		return fmt.Errorf("read the caller's account: %w", err)
	}
	if n == 0 {
		return ErrCallerInactive
	}
	return nil
}

// lockForChange locks the target and the caller, and returns the target.
func (s *Store) lockForChange(tx *gorm.DB, id uint, change AccountChange) (localUserRow, error) {
	ids := []uint{id}
	var callerID uint
	if change.Caller != "" && !s.isStatic(change.Caller) {
		var caller localUserRow
		err := tx.Select("id").Where("username_key = ?", strings.ToLower(change.Caller)).First(&caller).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return localUserRow{}, ErrCallerInactive
		}
		if err != nil {
			return localUserRow{}, fmt.Errorf("read the caller's account: %w", err)
		}
		callerID = caller.ID
		if callerID != id {
			ids = append(ids, callerID)
			slices.Sort(ids)
		}
	}
	var target localUserRow
	for _, want := range ids {
		var row localUserRow
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id = ?", want).Error
		missing := errors.Is(err, gorm.ErrRecordNotFound)
		if err != nil && !missing {
			return localUserRow{}, fmt.Errorf("lock local user: %w", err)
		}
		if want == callerID && (missing || !row.Active) {
			return localUserRow{}, ErrCallerInactive
		}
		if missing {
			return localUserRow{}, ErrNotFound
		}
		if want == id {
			target = row
		}
	}
	if change.Check != nil {
		if err := change.Check(tx); err != nil {
			return localUserRow{}, err
		}
	}
	return target, nil
}

// principal is how an account is named where it acts: in created_by, in a token's owner
// and in the audit trail.
func principal(username string) string { return "password:" + username }

// RevokePendingInvitesByCreatorInTx removes the unredeemed invites createdBy made, inside
// an existing transaction.
func (s *Store) RevokePendingInvitesByCreatorInTx(tx *gorm.DB, createdBy string) error {
	if createdBy == "" {
		return fmt.Errorf("%w: an invite's creator is required", ErrInvalid)
	}
	if err := tx.Where("created_by = ? AND used_at IS NULL", clip(createdBy, 200)).Delete(&inviteRow{}).Error; err != nil {
		return fmt.Errorf("revoke pending invites: %w", err)
	}
	return nil
}

// UpdateEmail changes a database-backed local user's email address.
func (s *Store) UpdateEmail(ctx context.Context, id uint, email string) (User, error) {
	clean, err := ValidateEmail(email)
	if err != nil {
		return User{}, err
	}
	now := s.now()
	var updated localUserRow
	err = s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&updated, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read local user: %w", err)
		}
		updated.Email = clean
		updated.UpdatedAt = now
		return tx.Model(&localUserRow{}).Where("id = ?", id).Updates(map[string]any{
			"email":      updated.Email,
			"updated_at": updated.UpdatedAt,
		}).Error
	})
	if err != nil {
		return User{}, err
	}
	return userOf(updated), nil
}

// RevokeSessions increments revocation_gen so all open sessions for id are ended.
func (s *Store) RevokeSessions(ctx context.Context, id uint) (User, error) {
	now := s.now()
	var updated localUserRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&updated, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read local user: %w", err)
		}
		updated.RevocationGen++
		updated.UpdatedAt = now
		return tx.Model(&localUserRow{}).Where("id = ?", id).Updates(map[string]any{
			"revocation_gen": updated.RevocationGen,
			"updated_at":     updated.UpdatedAt,
		}).Error
	})
	if err != nil {
		return User{}, err
	}
	return userOf(updated), nil
}

// DeleteUser removes a database-backed local user and any pending password resets.
func (s *Store) DeleteUser(ctx context.Context, id uint) (User, error) {
	return s.DeleteUserWith(ctx, id, nil)
}

// DeleteUserWith removes a database-backed local user, clears its password resets,
// and runs onTx inside the same transaction so related cleanup commits atomically.
func (s *Store) DeleteUserWith(ctx context.Context, id uint, onTx func(tx *gorm.DB, gone User) error) (User, error) {
	return s.DeleteUserChange(ctx, id, AccountChange{After: onTx})
}

// DeleteUserChange removes a database-backed local user, its password resets and the
// pending invites it made, with the checks and cleanup of change in the transaction. It
// keeps the account's revocation count, for an account made later under the name.
func (s *Store) DeleteUserChange(ctx context.Context, id uint, change AccountChange) (User, error) {
	var gone localUserRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var err error
		if gone, err = s.lockForChange(tx, id, change); err != nil {
			return err
		}
		if err := tx.Delete(&resetRow{}, "user_id = ?", id).Error; err != nil {
			return fmt.Errorf("delete password resets: %w", err)
		}
		if err := tx.Delete(&localUserRow{}, "id = ?", id).Error; err != nil {
			return fmt.Errorf("delete local user: %w", err)
		}
		last := generationRow{UsernameKey: gone.UsernameKey, Generation: gone.RevocationGen}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&last).Error; err != nil {
			return fmt.Errorf("keep the revocation count: %w", err)
		}
		if err := s.RevokePendingInvitesByCreatorInTx(tx, principal(gone.Username)); err != nil {
			return err
		}
		if change.After != nil {
			return change.After(tx, userOf(gone))
		}
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return userOf(gone), nil
}

// Verify checks username and password against database-backed local accounts.
// Unknown and disabled accounts still run one default-cost argon2id decoy hash
// so timing cannot reveal account status. The revocation count is the one read with the
// hash, for the caller to compare once the slow part is over.
func (s *Store) Verify(ctx context.Context, name, password string) (string, uint64, bool, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	var row localUserRow
	err := s.db.WithContext(ctx).Where("username_key = ?", key).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		auth.VerifyDecoy(password)
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("read local user: %w", err)
	}
	if !row.Active {
		auth.VerifyDecoy(password)
		return "", 0, false, nil
	}
	ok, err := auth.VerifyPasswordHash(row.PasswordHash, password)
	if err != nil {
		return "", 0, false, fmt.Errorf("verify local password hash: %w", err)
	}
	if !ok {
		return "", 0, false, nil
	}
	s.touchLogin(ctx, row)
	return row.Username, row.RevocationGen, true, nil
}

// HasActiveLocalUser reports whether an active database-backed local account
// exists for username. Static config users are not stored here and return false.
func (s *Store) HasActiveLocalUser(ctx context.Context, username string) (bool, error) {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return false, nil
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&localUserRow{}).
		Where("username_key = ? AND active = ?", key, true).
		Count(&count).Error; err != nil {
		return false, fmt.Errorf("check local user: %w", err)
	}
	return count > 0, nil
}

// FindActiveByIdentifier resolves an active local database user by username or
// unique email address. Ambiguous shared email addresses return ErrNotFound so
// a self-service reset never targets the wrong account.
func (s *Store) FindActiveByIdentifier(ctx context.Context, identifier string) (User, error) {
	key := strings.ToLower(strings.TrimSpace(identifier))
	if key == "" {
		return User{}, ErrNotFound
	}
	var row localUserRow
	err := s.db.WithContext(ctx).Where("username_key = ? AND active = ?", key, true).First(&row).Error
	if err == nil {
		return userOf(row), nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return User{}, fmt.Errorf("find local user by username: %w", err)
	}
	if !strings.Contains(key, "@") {
		return User{}, ErrNotFound
	}
	var matches []localUserRow
	if err := s.db.WithContext(ctx).
		Where("LOWER(email) = ? AND active = ?", key, true).
		Limit(2).
		Find(&matches).Error; err != nil {
		return User{}, fmt.Errorf("find local user by email: %w", err)
	}
	if len(matches) != 1 {
		return User{}, ErrNotFound
	}
	return userOf(matches[0]), nil
}

// ChangePassword replaces the password hash of an active database-backed user,
// increments revocation_gen to invalidate all existing sessions, and consumes
// any pending password reset links for that account.
func (s *Store) ChangePassword(ctx context.Context, username, newPasswordHash string) (User, error) {
	return s.changePassword(ctx, username, newPasswordHash, nil)
}

// errSuperseded reports that the account's sessions were revoked after its current
// password was verified, so that password may no longer be the right one.
var errSuperseded = errors.New("the account was revoked while its password was being checked")

func (s *Store) changePassword(ctx context.Context, username, newPasswordHash string, verified *uint64) (User, error) {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return User{}, ErrNotFound
	}
	if !strings.HasPrefix(newPasswordHash, "$argon2id$") {
		return User{}, fmt.Errorf("%w: password hash must be argon2id", ErrInvalid)
	}
	now := s.now()
	var row localUserRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("username_key = ?", key).
			First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("lock local user: %w", err)
		}
		if !row.Active {
			return ErrNotFound
		}
		if verified != nil && row.RevocationGen != *verified {
			return errSuperseded
		}
		row.PasswordHash = newPasswordHash
		row.RevocationGen++
		row.UpdatedAt = now
		if err := tx.Model(&localUserRow{}).Where("id = ?", row.ID).Updates(map[string]any{
			"password_hash":  row.PasswordHash,
			"revocation_gen": row.RevocationGen,
			"updated_at":     row.UpdatedAt,
		}).Error; err != nil {
			return fmt.Errorf("update local user password: %w", err)
		}
		if err := tx.Model(&resetRow{}).
			Where("user_id = ? AND used_at IS NULL", row.ID).
			Update("used_at", now).Error; err != nil {
			return fmt.Errorf("invalidate pending resets: %w", err)
		}
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return userOf(row), nil
}

func (s *Store) touchLogin(ctx context.Context, row localUserRow) {
	now := s.now()
	if row.LastLoginAt != nil && now.Sub(*row.LastLoginAt) < lastLoginEvery {
		return
	}
	cut := now.Add(-lastLoginEvery)
	err := s.db.WithContext(context.WithoutCancel(ctx)).Model(&localUserRow{}).
		Where("id = ? AND (last_login_at IS NULL OR last_login_at < ?)", row.ID, cut).
		Update("last_login_at", now).Error
	if err != nil {
		s.fail("record local user login time", err)
	}
}

// CreateInvite stores a hashed single-use invite and returns the metadata and
// one-time secret token.
func (s *Store) CreateInvite(ctx context.Context, req NewInviteRequest, by string) (Invite, string, error) {
	username := strings.TrimSpace(req.Username)
	if username != "" {
		if err := ValidateUsername(username); err != nil {
			return Invite{}, "", err
		}
		if s.isStatic(username) {
			return Invite{}, "", ErrUsernameTaken
		}
	}
	email, err := ValidateEmail(req.Email)
	if err != nil {
		return Invite{}, "", err
	}
	roles, err := normalizeRoles(req.Roles)
	if err != nil {
		return Invite{}, "", err
	}
	note := strings.TrimSpace(req.Note)
	if len(note) > 200 || hasControl(note) {
		return Invite{}, "", fmt.Errorf("%w: note must be printable and at most 200 characters", ErrInvalid)
	}
	days := req.ExpiresInDays
	if days == 0 {
		days = DefaultInviteDays
	}
	if days < 1 || days > MaxInviteDays {
		return Invite{}, "", fmt.Errorf("%w: expires_in_days must be between 1 and %d", ErrInvalid, MaxInviteDays)
	}
	rolesJSON, err := json.Marshal(roles)
	if err != nil {
		return Invite{}, "", fmt.Errorf("encode invite roles: %w", err)
	}
	token, err := newSecret(InvitePrefix)
	if err != nil {
		return Invite{}, "", err
	}
	now := s.now()
	row := inviteRow{
		TokenHash: hashOf(token),
		Hint:      hintOf(token),
		Username:  username,
		Email:     email,
		RolesJSON: string(rolesJSON),
		Note:      note,
		CreatedBy: clip(by, 200),
		CreatedAt: now,
		ExpiresAt: now.AddDate(0, 0, days),
	}
	err = s.db.Transact(ctx, func(tx *gorm.DB) error {
		if username != "" {
			var existing int64
			if err := tx.Model(&localUserRow{}).Where("username_key = ?", strings.ToLower(username)).Count(&existing).Error; err != nil {
				return fmt.Errorf("check username availability: %w", err)
			}
			if existing > 0 {
				return ErrUsernameTaken
			}
		}
		var pending int64
		if err := tx.Model(&inviteRow{}).Where("used_at IS NULL AND expires_at > ?", now).Count(&pending).Error; err != nil {
			return fmt.Errorf("count pending invites: %w", err)
		}
		if pending >= MaxPendingInvites {
			return ErrTooManyInvites
		}
		return tx.Create(&row).Error
	})
	if err != nil {
		return Invite{}, "", err
	}
	return inviteOf(row, now), token, nil
}

// ListInvites returns invites newest first.
func (s *Store) ListInvites(ctx context.Context) ([]Invite, error) {
	var rows []inviteRow
	if err := s.db.WithContext(ctx).Order("id DESC").Limit(500).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read invites: %w", err)
	}
	now := s.now()
	out := make([]Invite, 0, len(rows))
	for _, r := range rows {
		out = append(out, inviteOf(r, now))
	}
	return out, nil
}

// LookupInvite validates rawToken and returns the pending invite or ErrInviteUnavailable.
func (s *Store) LookupInvite(ctx context.Context, rawToken string) (Invite, error) {
	if !strings.HasPrefix(rawToken, InvitePrefix) || len(rawToken) < len(InvitePrefix)+16 {
		return Invite{}, ErrInviteUnavailable
	}
	now := s.now()
	var row inviteRow
	err := s.db.WithContext(ctx).
		Where("token_hash = ? AND used_at IS NULL AND expires_at > ?", hashOf(rawToken), now).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Invite{}, ErrInviteUnavailable
	}
	if err != nil {
		return Invite{}, fmt.Errorf("read invite: %w", err)
	}
	return inviteOf(row, now), nil
}

// RevokeInvite removes an invite by ID.
func (s *Store) RevokeInvite(ctx context.Context, id uint) (Invite, error) {
	now := s.now()
	var gone inviteRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&gone, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read invite: %w", err)
		}
		return tx.Delete(&inviteRow{}, "id = ?", id).Error
	})
	if err != nil {
		return Invite{}, err
	}
	return inviteOf(gone, now), nil
}

// RedeemInviteLocal atomically consumes rawToken and creates a new database-backed
// local user with the pre-hashed argon2id password. Concurrent redemptions of the
// same token race on a row lock so only one can succeed.
func (s *Store) RedeemInviteLocal(ctx context.Context, rawToken, chosenUsername, passwordHash string) (RedeemResult, error) {
	return s.RedeemInviteLocalWith(ctx, rawToken, chosenUsername, passwordHash, nil)
}

// RedeemInviteLocalWith behaves like RedeemInviteLocal and invokes onTx inside
// the same transaction so role grants roll back with the invite on failure.
func (s *Store) RedeemInviteLocalWith(ctx context.Context, rawToken, chosenUsername, passwordHash string, onTx func(tx *gorm.DB, user User, invite Invite) error) (RedeemResult, error) {
	if !strings.HasPrefix(rawToken, InvitePrefix) || len(rawToken) < len(InvitePrefix)+16 {
		return RedeemResult{}, ErrInviteUnavailable
	}
	if !strings.HasPrefix(passwordHash, "$argon2id$") {
		return RedeemResult{}, fmt.Errorf("%w: password hash must be argon2id", ErrInvalid)
	}
	now := s.now()
	var created localUserRow
	var used inviteRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("token_hash = ?", hashOf(rawToken)).
			First(&used).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrInviteUnavailable
			}
			return fmt.Errorf("lock invite: %w", err)
		}
		if used.UsedAt != nil || !used.ExpiresAt.After(now) {
			return ErrInviteUnavailable
		}
		username := strings.TrimSpace(chosenUsername)
		if used.Username != "" {
			// A locked invite always uses the username chosen by the administrator.
			username = used.Username
		}
		if err := ValidateUsername(username); err != nil {
			return err
		}
		if s.isStatic(username) {
			return ErrUsernameTaken
		}
		key := strings.ToLower(username)
		var existing int64
		if err := tx.Model(&localUserRow{}).Where("username_key = ?", key).Count(&existing).Error; err != nil {
			return fmt.Errorf("check username availability: %w", err)
		}
		if existing > 0 {
			return ErrUsernameTaken
		}
		if used.Username == "" && s.reserved != nil {
			reserved, err := s.reserved(ctx, tx, username)
			if err != nil {
				return fmt.Errorf("check the username against role rules: %w", err)
			}
			if reserved {
				return ErrUsernameTaken
			}
		}
		// Read after the count above, which found no account: a deletion that made the name
		// free has then committed, and so has the row it left.
		generation, err := nextGeneration(tx, key)
		if err != nil {
			return err
		}
		created = localUserRow{
			Username:       username,
			UsernameKey:    key,
			Email:          used.Email,
			PasswordHash:   passwordHash,
			Active:         true,
			RevocationGen:  generation,
			CreatedBy:      used.CreatedBy,
			CreatedAt:      now,
			UpdatedAt:      now,
			UsernameLocked: used.Username != "",
		}
		if err := tx.Create(&created).Error; err != nil {
			if database.IsDuplicate(err) {
				return ErrUsernameTaken
			}
			return fmt.Errorf("create local user: %w", err)
		}
		used.UsedAt = &now
		used.UsedBy = clip("password:"+username, 200)
		if err := tx.Model(&inviteRow{}).Where("id = ?", used.ID).Updates(map[string]any{
			"used_at": used.UsedAt,
			"used_by": used.UsedBy,
		}).Error; err != nil {
			return fmt.Errorf("mark invite redeemed: %w", err)
		}
		if onTx != nil {
			return onTx(tx, userOf(created), inviteOf(used, now))
		}
		return nil
	})
	if err != nil {
		return RedeemResult{}, err
	}
	return RedeemResult{User: userOf(created), Invite: inviteOf(used, now)}, nil
}

// nextGeneration is the revocation count a new account under key starts from.
func nextGeneration(tx *gorm.DB, key string) (uint64, error) {
	var last []generationRow
	if err := tx.Where("username_key = ?", key).Limit(1).Find(&last).Error; err != nil {
		return 0, fmt.Errorf("read the revocation count of an earlier account: %w", err)
	}
	if len(last) == 0 {
		return 0, nil
	}
	return last[0].Generation + 1, nil
}

// RedeemInviteSSO atomically consumes an unlocked invite for an already
// authenticated SSO identity (for example GitHub OAuth2 or OIDC).
func (s *Store) RedeemInviteSSO(ctx context.Context, rawToken, provider, subject string) (Invite, error) {
	return s.RedeemInviteSSOWith(ctx, rawToken, provider, subject, nil)
}

// RedeemInviteSSOWith behaves like RedeemInviteSSO and invokes onTx inside the
// same transaction so role grants roll back with the invite on failure.
func (s *Store) RedeemInviteSSOWith(ctx context.Context, rawToken, provider, subject string, onTx func(tx *gorm.DB, invite Invite) error) (Invite, error) {
	if !strings.HasPrefix(rawToken, InvitePrefix) || len(rawToken) < len(InvitePrefix)+16 {
		return Invite{}, ErrInviteUnavailable
	}
	provider = strings.TrimSpace(provider)
	subject = strings.TrimSpace(subject)
	if provider == "" || subject == "" {
		return Invite{}, fmt.Errorf("%w: provider and subject are required", ErrInvalid)
	}
	now := s.now()
	var used inviteRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("token_hash = ?", hashOf(rawToken)).
			First(&used).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrInviteUnavailable
			}
			return fmt.Errorf("lock invite: %w", err)
		}
		if used.UsedAt != nil || !used.ExpiresAt.After(now) {
			return ErrInviteUnavailable
		}
		if used.Username != "" {
			return fmt.Errorf("%w: this invite is locked to a local password username", ErrInvalid)
		}
		used.UsedAt = &now
		used.UsedBy = clip(provider+":"+subject, 200)
		if err := tx.Model(&inviteRow{}).Where("id = ?", used.ID).Updates(map[string]any{
			"used_at": used.UsedAt,
			"used_by": used.UsedBy,
		}).Error; err != nil {
			return fmt.Errorf("mark invite redeemed: %w", err)
		}
		if onTx != nil {
			return onTx(tx, inviteOf(used, now))
		}
		return nil
	})
	if err != nil {
		return Invite{}, err
	}
	return inviteOf(used, now), nil
}

// CreateReset mints a single-use password reset token for userID and invalidates
// any prior unredeemed reset links for that user.
func (s *Store) CreateReset(ctx context.Context, userID uint, expiresInHours int, by string) (PasswordReset, string, error) {
	return s.createReset(ctx, userID, expiresInHours, by, false)
}

// CreateSelfServiceReset mints the reset token a forgot-password request mails. It
// invalidates only an earlier self-service link: anyone can ask for one, and must not be
// able to cancel a link an administrator handed out.
func (s *Store) CreateSelfServiceReset(ctx context.Context, userID uint, expiresInHours int) (PasswordReset, string, error) {
	return s.createReset(ctx, userID, expiresInHours, "self-service", true)
}

func (s *Store) createReset(ctx context.Context, userID uint, expiresInHours int, by string, selfService bool) (PasswordReset, string, error) {
	hours := expiresInHours
	if hours == 0 {
		hours = DefaultResetHours
	}
	if hours < 1 || hours > MaxResetHours {
		return PasswordReset{}, "", fmt.Errorf("%w: expires_in_hours must be between 1 and %d", ErrInvalid, MaxResetHours)
	}
	token, err := newSecret(ResetPrefix)
	if err != nil {
		return PasswordReset{}, "", err
	}
	now := s.now()
	var target localUserRow
	row := resetRow{
		UserID:    userID,
		TokenHash: hashOf(token),
		Hint:      hintOf(token),
		CreatedBy: clip(by, 200),
		CreatedAt: now,
		ExpiresAt: now.Add(time.Duration(hours) * time.Hour),

		SelfService: selfService,
	}
	err = s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&target, "id = ?", userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read local user: %w", err)
		}
		prior := tx.Where("user_id = ? AND used_at IS NULL", userID)
		if selfService {
			prior = prior.Where("self_service = ?", true)
		}
		if err := prior.Delete(&resetRow{}).Error; err != nil {
			return fmt.Errorf("clear prior password resets: %w", err)
		}
		return tx.Create(&row).Error
	})
	if err != nil {
		return PasswordReset{}, "", err
	}
	return PasswordReset{
		ID:        row.ID,
		UserID:    row.UserID,
		Username:  target.Username,
		Hint:      row.Hint,
		CreatedBy: row.CreatedBy,
		CreatedAt: row.CreatedAt,
		ExpiresAt: row.ExpiresAt,
	}, token, nil
}

// LookupReset checks whether rawToken is a live password reset link for an active user.
func (s *Store) LookupReset(ctx context.Context, rawToken string) (ResetLookup, error) {
	if !strings.HasPrefix(rawToken, ResetPrefix) || len(rawToken) < len(ResetPrefix)+16 {
		return ResetLookup{}, ErrResetUnavailable
	}
	now := s.now()
	var row resetRow
	err := s.db.WithContext(ctx).
		Where("token_hash = ? AND used_at IS NULL AND expires_at > ?", hashOf(rawToken), now).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ResetLookup{}, ErrResetUnavailable
	}
	if err != nil {
		return ResetLookup{}, fmt.Errorf("read password reset: %w", err)
	}
	var user localUserRow
	err = s.db.WithContext(ctx).First(&user, "id = ?", row.UserID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || !user.Active {
		return ResetLookup{}, ErrResetUnavailable
	}
	if err != nil {
		return ResetLookup{}, fmt.Errorf("read local user: %w", err)
	}
	return ResetLookup{UserID: user.ID, Username: user.Username, ExpiresAt: row.ExpiresAt}, nil
}

// RedeemReset atomically consumes rawToken and every other open reset link of the user,
// replaces their password hash, and increments revocation_gen to end all active sessions.
func (s *Store) RedeemReset(ctx context.Context, rawToken, newPasswordHash string) (User, error) {
	if !strings.HasPrefix(rawToken, ResetPrefix) || len(rawToken) < len(ResetPrefix)+16 {
		return User{}, ErrResetUnavailable
	}
	if !strings.HasPrefix(newPasswordHash, "$argon2id$") {
		return User{}, fmt.Errorf("%w: password hash must be argon2id", ErrInvalid)
	}
	now := s.now()
	var preview resetRow
	if err := s.db.WithContext(ctx).Where("token_hash = ?", hashOf(rawToken)).First(&preview).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return User{}, ErrResetUnavailable
		}
		return User{}, fmt.Errorf("read password reset: %w", err)
	}
	if preview.UsedAt != nil || !preview.ExpiresAt.After(now) {
		return User{}, ErrResetUnavailable
	}
	var user localUserRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		// Lock local_users before password_resets to match CreateReset and DeleteUserWith
		// and prevent cross-table lock-order deadlocks.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&user, "id = ?", preview.UserID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrResetUnavailable
			}
			return fmt.Errorf("lock local user: %w", err)
		}
		if !user.Active {
			return ErrResetUnavailable
		}
		var row resetRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND token_hash = ?", preview.ID, hashOf(rawToken)).
			First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrResetUnavailable
			}
			return fmt.Errorf("lock password reset: %w", err)
		}
		if row.UsedAt != nil || !row.ExpiresAt.After(now) {
			return ErrResetUnavailable
		}
		user.PasswordHash = newPasswordHash
		user.RevocationGen++
		user.UpdatedAt = now
		if err := tx.Model(&localUserRow{}).Where("id = ?", user.ID).Updates(map[string]any{
			"password_hash":  user.PasswordHash,
			"revocation_gen": user.RevocationGen,
			"updated_at":     user.UpdatedAt,
		}).Error; err != nil {
			return fmt.Errorf("update password hash: %w", err)
		}
		if err := tx.Model(&resetRow{}).Where("user_id = ? AND used_at IS NULL", user.ID).Update("used_at", now).Error; err != nil {
			return fmt.Errorf("consume password resets: %w", err)
		}
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return userOf(user), nil
}

func normalizeRoles(roles []string) ([]string, error) {
	if len(roles) == 0 || len(roles) > 20 {
		return nil, fmt.Errorf("%w: give 1 to 20 roles", ErrInvalid)
	}
	seen := make(map[string]bool, len(roles))
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		r = strings.TrimSpace(r)
		if r == "" || len(r) > 100 || hasControl(r) {
			return nil, fmt.Errorf("%w: role must be 1 to 100 printable characters", ErrInvalid)
		}
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out, nil
}

func newSecret(prefix string) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func hashOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func hintOf(secret string) string {
	if len(secret) <= 4 {
		return secret
	}
	return secret[len(secret)-4:]
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

var _ auth.LocalAccountStore = (*Store)(nil)
