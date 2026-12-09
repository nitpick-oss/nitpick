package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server"
)

// SecretPrefix begins every secret the server generates, so a leaked one can be
// recognised by a scanner and by the person who finds it.
const SecretPrefix = "npt_"

// MaxTokens bounds how many provisioned tokens the server keeps. A page that lists
// them and a lookup that runs on every machine request are sized for a few dozen.
const MaxTokens = 200

// MaxExpiryDays is the longest a token may be made to last.
const MaxExpiryDays = 3650

// lastUsedEvery is how often a token's last use is written. A write for every request
// would make each machine call a write to the database.
const lastUsedEvery = time.Minute

// tokenRow is one provisioned machine credential. The secret is not kept, only its hash.
type tokenRow struct {
	ID         uint       `gorm:"primaryKey;autoIncrement"`
	Component  string     `gorm:"size:32;not null;uniqueIndex:idx_machine_token_name,priority:1"`
	Name       string     `gorm:"size:100;not null;uniqueIndex:idx_machine_token_name,priority:2"`
	Role       string     `gorm:"size:32;not null"`
	Hash       string     `gorm:"size:64;not null;uniqueIndex:idx_machine_token_hash"`
	Hint       string     `gorm:"size:8;not null"`
	Owner      string     `gorm:"size:200"`
	CreatedBy  string     `gorm:"size:200"`
	CreatedAt  time.Time  `gorm:"precision:6;not null"`
	ExpiresAt  *time.Time `gorm:"precision:6"`
	LastUsedAt *time.Time `gorm:"precision:6"`
}

func (tokenRow) TableName() string { return "machine_tokens" }

// Token is a provisioned credential as the admin API lists it. It never carries the
// secret or its hash: the secret is shown once, when the token is made.
type Token struct {
	ID uint `json:"id"`
	// Owner is the person the token's gateway spend is counted against: whoever approved a device
	// sign-in, or for a token made by hand, the token itself ("token:" and its name).
	Owner      string     `json:"owner"`
	Component  string     `json:"component"`
	Name       string     `json:"name"`
	Role       string     `json:"role"`
	Hint       string     `json:"hint"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

func tokenOf(r tokenRow) Token {
	return Token{ID: r.ID, Owner: ownerOf(r), Component: r.Component, Name: r.Name, Role: r.Role, Hint: r.Hint, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, LastUsedAt: r.LastUsedAt}
}

// ownerOf is who a token speaks for. It is the same answer LookupToken gives a component, so the
// listing shows what a spend cap counts.
func ownerOf(r tokenRow) string {
	if r.Owner != "" {
		return r.Owner
	}
	return "token:" + r.Name
}

// ErrInvalidToken wraps every refusal of a token's content.
var ErrInvalidToken = errors.New("invalid token")

// ErrNoSuchToken is returned for a token that does not exist.
var ErrNoSuchToken = errors.New("no such token")

// ErrTooManyTokens is returned when MaxTokens are already kept.
var ErrTooManyTokens = fmt.Errorf("%w: the server keeps at most %d tokens; revoke one first", ErrInvalidToken, MaxTokens)

// NewTokenRequest is what an administrator asks for.
type NewTokenRequest struct {
	Component string
	Name      string
	Role      string
	// ExpiresInDays is how long the token lasts. Zero is for ever.
	ExpiresInDays int
	// Owner is the person the token speaks for, when it is not the token itself. A sign-in
	// sets it to whoever approved it.
	Owner string
}

// AllowTokens says which roles a token may be made with, for each component that takes
// provisioned tokens. A component not named here cannot be given a token, and neither
// can a role it does not have. It is set once at start-up.
func (s *Store) AllowTokens(roles map[string][]string) { s.tokenRoles = roles }

// TokenRoles is what AllowTokens was given, copied, with the roles in a stable order.
func (s *Store) TokenRoles() map[string][]string {
	if s == nil {
		return map[string][]string{}
	}
	out := make(map[string][]string, len(s.tokenRoles))
	for component, roles := range s.tokenRoles {
		out[component] = slices.Clone(roles)
	}
	return out
}

// NewSecret returns a secret of 256 random bits. It is generated here and not by the
// caller, so a person cannot choose one that can be guessed.
func NewSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return SecretPrefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func hashOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// hintOf is the last four characters of a secret: enough for the person who made it
// to tell their tokens apart, and 24 of its 256 bits.
func hintOf(secret string) string { return secret[len(secret)-4:] }

// CreateToken makes a token and returns it with its secret. The secret is not kept and
// cannot be shown again.
func (s *Store) CreateToken(ctx context.Context, req NewTokenRequest, by string) (Token, string, error) {
	req.Component, req.Name, req.Role = strings.TrimSpace(req.Component), strings.TrimSpace(req.Name), strings.TrimSpace(req.Role)
	if err := s.validateToken(req); err != nil {
		return Token{}, "", err
	}
	secret, err := NewSecret()
	if err != nil {
		return Token{}, "", err
	}
	now := time.Now().UTC()
	row := tokenRow{Component: req.Component, Name: req.Name, Role: req.Role, Hash: hashOf(secret), Hint: hintOf(secret), Owner: clip(strings.TrimSpace(req.Owner), 200), CreatedBy: clip(by, 200), CreatedAt: now}
	if req.ExpiresInDays > 0 {
		at := now.AddDate(0, 0, req.ExpiresInDays)
		row.ExpiresAt = &at
	}
	// The count and the insert are one step, so two administrators at the limit cannot
	// both pass the count.
	err = s.db.Transact(ctx, func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&tokenRow{}).Count(&n).Error; err != nil {
			return fmt.Errorf("count the tokens: %w", err)
		}
		if n >= MaxTokens {
			return ErrTooManyTokens
		}
		return tx.Create(&row).Error
	})
	switch {
	case database.IsDuplicate(err):
		return Token{}, "", fmt.Errorf("%w: a token named %q already exists for %s", ErrInvalidToken, req.Name, req.Component)
	case errors.Is(err, ErrTooManyTokens):
		return Token{}, "", err
	case err != nil:
		return Token{}, "", fmt.Errorf("write the token: %w", err)
	}
	return tokenOf(row), secret, nil
}

func (s *Store) validateToken(req NewTokenRequest) error {
	invalid := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidToken, fmt.Sprintf(format, a...))
	}
	roles, ok := s.tokenRoles[req.Component]
	switch {
	case !ok:
		return invalid("%q takes no provisioned tokens; the components that do are %v", req.Component, s.componentNames())
	case req.Name == "" || len(req.Name) > 100:
		return invalid("name must be 1 to 100 characters")
	case hasControl(req.Name):
		return invalid("name must be printable")
	case !slices.Contains(roles, req.Role):
		return invalid("%q has no token role %q; the roles are %v", req.Component, req.Role, roles)
	case req.ExpiresInDays < 0 || req.ExpiresInDays > MaxExpiryDays:
		return invalid("expires_in_days must be 0, for no expiry, or from 1 to %d", MaxExpiryDays)
	}
	return nil
}

func (s *Store) componentNames() []string {
	names := make([]string, 0, len(s.tokenRoles))
	for c := range s.tokenRoles {
		names = append(names, c)
	}
	slices.Sort(names)
	return names
}

// Tokens lists every token, oldest first.
func (s *Store) Tokens(ctx context.Context) ([]Token, error) {
	var rows []tokenRow
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the tokens: %w", err)
	}
	out := make([]Token, 0, len(rows))
	for _, r := range rows {
		out = append(out, tokenOf(r))
	}
	return out, nil
}

// RevokeToken deletes a token and returns what it was. A request that arrives after
// this returns is refused, on every server, since each one reads the database.
func (s *Store) RevokeToken(ctx context.Context, id uint) (Token, error) {
	var gone tokenRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		if err := tx.First(&gone, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNoSuchToken
			}
			return fmt.Errorf("read the token: %w", err)
		}
		return tx.Delete(&tokenRow{}, "id = ?", id).Error
	})
	if err != nil {
		return Token{}, err
	}
	return tokenOf(gone), nil
}

// LookupToken implements server.TokenSource. A token that has expired is not found.
func (s *Store) LookupToken(ctx context.Context, component string, sum [32]byte) (server.MachineToken, bool, error) {
	now := time.Now().UTC()
	var row tokenRow
	err := s.db.WithContext(ctx).
		Where("hash = ? AND component = ? AND (expires_at IS NULL OR expires_at > ?)", hex.EncodeToString(sum[:]), component, now).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return server.MachineToken{}, false, nil
	}
	if err != nil {
		return server.MachineToken{}, false, fmt.Errorf("look up the token: %w", err)
	}
	s.touch(ctx, row, now)
	return server.MachineToken{Name: row.Name, Role: row.Role, ID: row.ID, Owner: ownerOf(row)}, true, nil
}

// touch records that a token was used, at most once a minute. A failure is reported and
// does not refuse the request: a use that cannot be written down is still a use of a
// token that exists.
func (s *Store) touch(ctx context.Context, row tokenRow, now time.Time) {
	if row.LastUsedAt != nil && now.Sub(*row.LastUsedAt) < lastUsedEvery {
		return
	}
	cut := now.Add(-lastUsedEvery)
	err := s.db.WithContext(context.WithoutCancel(ctx)).Model(&tokenRow{}).
		Where("id = ? AND (last_used_at IS NULL OR last_used_at < ?)", row.ID, cut).
		Update("last_used_at", now).Error
	if err != nil {
		s.fail("record a token's use", err)
	}
}

var _ server.TokenSource = (*Store)(nil)
