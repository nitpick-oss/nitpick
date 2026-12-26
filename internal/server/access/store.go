// Package access keeps the parts of access control that change while the server
// runs: role bindings an administrator manages, and the audit trail. Both live in
// the database, so every server sees a change at once.
package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server"
)

// Binding kinds.
const (
	KindUser  = "user"
	KindGroup = "group"
)

// passwordProvider is the sign-in provider of local accounts.
const passwordProvider = "password"

// bindingRow is one role given to, or denied a user or group. A binding that names
// several roles is one row for each.
type bindingRow struct {
	ID        uint      `gorm:"primaryKey;autoIncrement"`
	Provider  string    `gorm:"size:64;not null;uniqueIndex:idx_access_binding,priority:1"`
	Kind      string    `gorm:"size:8;not null;uniqueIndex:idx_access_binding,priority:2"`
	Selector  string    `gorm:"size:300;not null;uniqueIndex:idx_access_binding,priority:3"`
	Role      string    `gorm:"size:100;not null;uniqueIndex:idx_access_binding,priority:4"`
	Deny      bool      `gorm:"not null;uniqueIndex:idx_access_binding,priority:5"`
	CreatedBy string    `gorm:"size:200"`
	CreatedAt time.Time `gorm:"precision:6;not null"`
}

func (bindingRow) TableName() string { return "access_bindings" }

// auditRow is one entry of the audit trail.
type auditRow struct {
	ID      uint      `gorm:"primaryKey;autoIncrement"`
	At      time.Time `gorm:"precision:6;not null;index:idx_audit_at"`
	Actor   string    `gorm:"size:200;index:idx_audit_actor"`
	Action  string    `gorm:"size:64;index:idx_audit_action"`
	Target  string    `gorm:"size:300"`
	Outcome string    `gorm:"size:16"`
	Detail  string    `gorm:"size:400"`
}

func (auditRow) TableName() string { return "audit_events" }

// Models are the tables this package keeps, for the migration.
func Models() []any { return []any{&bindingRow{}, &auditRow{}, &tokenRow{}} }

// Binding is a role rule an administrator manages.
type Binding struct {
	ID        uint      `json:"id"`
	Provider  string    `json:"provider"`
	Kind      string    `json:"kind"`
	Selector  string    `json:"selector"`
	Role      string    `json:"role"`
	Deny      bool      `json:"deny"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// ErrInvalid wraps every refusal of a binding's content.
var ErrInvalid = errors.New("invalid binding")

// ErrNotFound is returned for a binding that does not exist.
var ErrNotFound = errors.New("no such binding")

// Store keeps bindings and the audit trail.
type Store struct {
	db *database.DB

	mu     sync.Mutex
	pruned time.Time
	// Retention is how long audit events are kept. Zero keeps them for ever.
	Retention time.Duration
	// OnError is told of a failure to write the audit trail, which does not fail the
	// request that caused it.
	OnError func(op string, err error)

	// tokenRoles are the roles a provisioned token may hold, for each component that
	// takes them. See AllowTokens.
	tokenRoles map[string][]string
	// ownerActive is asked about a token's owner on each lookup. See WithOwnerCheck.
	ownerActive OwnerCheck
}

// NewStore returns a store over db. The tables must have been migrated with Models.
func NewStore(db *database.DB) *Store { return &Store{db: db} }

func (s *Store) fail(op string, err error) {
	if s.OnError != nil {
		s.OnError(op, err)
	}
}

// Rules implements server.RuleSource.
func (s *Store) Rules(ctx context.Context) ([]server.RoleRule, error) {
	var rows []bindingRow
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the bindings: %w", err)
	}
	return ruleList(rows, 0), nil
}

// ruleList turns bindings into rules, leaving out the one with the id skip.
func ruleList(rows []bindingRow, skip uint) []server.RoleRule {
	rules := make([]server.RoleRule, 0, len(rows))
	for _, r := range rows {
		if r.ID == skip {
			continue
		}
		rule := server.RoleRule{Roles: []server.Role{server.Role(r.Role)}, Provider: r.Provider, Deny: r.Deny}
		if r.Kind == KindUser {
			rule.User = r.Selector
		} else {
			rule.Group = r.Selector
		}
		rules = append(rules, rule)
	}
	return rules
}

// List returns every binding.
func (s *Store) List(ctx context.Context) ([]Binding, error) {
	var rows []bindingRow
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the bindings: %w", err)
	}
	out := make([]Binding, 0, len(rows))
	for _, r := range rows {
		out = append(out, Binding(r))
	}
	return out, nil
}

// Create adds a binding. The same binding twice is kept once and is not an error.
func (s *Store) Create(ctx context.Context, b Binding, by string) (Binding, error) {
	return s.CreateInTx(s.db.WithContext(ctx), b, by)
}

// CreateInTx adds a binding inside an existing database transaction so callers
// can couple role grants atomically with invite redemption.
func (s *Store) CreateInTx(tx *gorm.DB, b Binding, by string) (Binding, error) {
	b.Provider, b.Kind, b.Selector, b.Role = strings.TrimSpace(b.Provider), strings.TrimSpace(b.Kind), strings.TrimSpace(b.Selector), strings.TrimSpace(b.Role)
	if err := validate(b); err != nil {
		return Binding{}, err
	}
	row := bindingRow{Provider: b.Provider, Kind: b.Kind, Selector: b.Selector, Role: b.Role, Deny: b.Deny, CreatedBy: clip(by, 200), CreatedAt: time.Now().UTC()}
	err := tx.Create(&row).Error
	if database.IsDuplicate(err) {
		var have bindingRow
		if err := tx.Where("provider = ? AND kind = ? AND selector = ? AND role = ? AND deny = ?", b.Provider, b.Kind, b.Selector, b.Role, b.Deny).First(&have).Error; err != nil {
			return Binding{}, fmt.Errorf("read the binding: %w", err)
		}
		row = have
	} else if err != nil {
		return Binding{}, fmt.Errorf("write the binding: %w", err)
	}
	return Binding(row), nil
}

// Delete removes a binding and returns what it was.
func (s *Store) Delete(ctx context.Context, id uint) (Binding, error) {
	return s.DeleteUnless(ctx, id, nil)
}

// DeleteUserBindings removes every user binding for provider and selector. It is
// used when deleting a local account so a future account with the same name does
// not inherit stale grants.
func (s *Store) DeleteUserBindings(ctx context.Context, provider, selector string) error {
	return s.DeleteUserBindingsInTx(s.db.WithContext(ctx), provider, selector)
}

// DeleteUserBindingsInTx removes every user binding for provider and selector
// inside an existing database transaction.
func (s *Store) DeleteUserBindingsInTx(tx *gorm.DB, provider, selector string) error {
	if err := tx.
		Where("provider = ? AND kind = ? AND selector = ?", provider, KindUser, selector).
		Delete(&bindingRow{}).Error; err != nil {
		return fmt.Errorf("delete user bindings: %w", err)
	}
	return nil
}

// lockBindings reads every binding and locks it, in id order, so two changes that depend on
// who is an administrator take turns and the second reads what the first left. Locking
// only the one being changed would not do: each administrator changes a different row.
func lockBindings(tx *gorm.DB) ([]bindingRow, error) {
	var rows []bindingRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the bindings: %w", err)
	}
	return rows, nil
}

// ReservedUsername returns the check users.Store.WithReservedUsernames takes: whether a
// rule in roles, or a binding, already names a password username. Case is ignored, since a
// binding for "ana" would otherwise not keep "Ana" from being taken.
func (s *Store) ReservedUsername(roles *server.RoleMap) func(ctx context.Context, tx *gorm.DB, username string) (bool, error) {
	return func(ctx context.Context, tx *gorm.DB, username string) (bool, error) {
		if roles.NamesUser(passwordProvider, username) {
			return true, nil
		}
		var selectors []string
		if err := tx.WithContext(ctx).Model(&bindingRow{}).
			Where("provider = ? AND kind = ?", passwordProvider, KindUser).
			Pluck("selector", &selectors).Error; err != nil {
			return false, fmt.Errorf("read the bindings for a username: %w", err)
		}
		return slices.ContainsFunc(selectors, func(have string) bool { return strings.EqualFold(have, username) }), nil
	}
}

// ErrWouldRemoveAdmin is returned when a deletion would leave its caller without the
// admin role they hold.
var ErrWouldRemoveAdmin = errors.New("this would remove the caller's own admin role")

// DeleteUnless removes a binding and returns what it was, unless removesAdmin says the
// bindings that would be left take the caller's admin role away. The check and the
// delete are one step: two administrators who each hold the role through the other's
// binding would otherwise each pass the check against the bindings as they were and
// both delete, leaving none. removesAdmin may be nil, and may run more than once.
func (s *Store) DeleteUnless(ctx context.Context, id uint, removesAdmin func(rest []server.RoleRule) bool) (Binding, error) {
	return s.deleteChecked(ctx, id, func(_ *gorm.DB, rest []server.RoleRule) error {
		if removesAdmin != nil && removesAdmin(rest) {
			return ErrWouldRemoveAdmin
		}
		return nil
	})
}

// deleteChecked removes a binding unless check refuses. check is given the bindings that
// would be left, and runs in the transaction with all of them locked.
func (s *Store) deleteChecked(ctx context.Context, id uint, check func(tx *gorm.DB, rest []server.RoleRule) error) (Binding, error) {
	var gone bindingRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		rows, err := lockBindings(tx)
		if err != nil {
			return err
		}
		found := false
		for _, r := range rows {
			if r.ID == id {
				gone, found = r, true
			}
		}
		if !found {
			return ErrNotFound
		}
		if err := check(tx, ruleList(rows, id)); err != nil {
			return err
		}
		if err := tx.Delete(&bindingRow{}, "id = ?", id).Error; err != nil {
			return fmt.Errorf("delete the binding: %w", err)
		}
		return nil
	})
	if err != nil {
		return Binding{}, err
	}
	return Binding{ID: gone.ID, Provider: gone.Provider, Kind: gone.Kind, Selector: gone.Selector, Role: gone.Role, Deny: gone.Deny}, nil
}

func validate(b Binding) error {
	invalid := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
	}
	switch {
	case b.Provider == "" || len(b.Provider) > 64:
		return invalid("provider must be 1 to 64 characters")
	case b.Kind != KindUser && b.Kind != KindGroup:
		return invalid("kind must be %q or %q", KindUser, KindGroup)
	case b.Selector == "" || len(b.Selector) > 300:
		return invalid("selector must be 1 to 300 characters")
	case b.Role == "" || len(b.Role) > 100:
		return invalid("role must be 1 to 100 characters")
	case hasControl(b.Provider) || hasControl(b.Selector) || hasControl(b.Role):
		return invalid("provider, selector and role must be printable")
	}
	rule := server.RoleRule{Roles: []server.Role{server.Role(b.Role)}, Provider: b.Provider, Deny: b.Deny}
	if b.Kind == KindUser {
		rule.User = b.Selector
	} else {
		rule.Group = b.Selector
	}
	if err := rule.Validate(); err != nil {
		return invalid("%v", err)
	}
	return nil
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

// Record implements server.Auditor. A failure is reported and never returned: an event
// that cannot be written must not take the request that caused it down.
func (s *Store) Record(ctx context.Context, e server.AuditEvent) {
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	// A request that was cancelled is still an event that happened.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	row := auditRow{At: e.At.UTC(), Actor: clip(e.Actor, 200), Action: clip(e.Action, 64), Target: clip(e.Target, 300), Outcome: clip(e.Outcome, 16), Detail: clip(e.Detail, 400)}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		s.fail("write an audit event", err)
		return
	}
	s.prune(ctx)
}

// prune removes events past the retention, at most once an hour per server.
func (s *Store) prune(ctx context.Context) {
	if s.Retention <= 0 {
		return
	}
	s.mu.Lock()
	due := time.Since(s.pruned) >= time.Hour
	if due {
		s.pruned = time.Now()
	}
	s.mu.Unlock()
	if !due {
		return
	}
	cut := time.Now().UTC().Add(-s.Retention)
	if err := s.db.WithContext(ctx).Where("at < ?", cut).Delete(&auditRow{}).Error; err != nil {
		s.fail("prune the audit trail", err)
	}
}

// Event is one audit entry as the admin API returns it.
type Event struct {
	ID      uint      `json:"id"`
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`
	Action  string    `json:"action"`
	Target  string    `json:"target"`
	Outcome string    `json:"outcome"`
	Detail  string    `json:"detail"`
}

// EventQuery narrows a listing of the audit trail.
type EventQuery struct {
	Actor, Action string
	// Before is the id of the oldest event already seen; events are listed newest
	// first, so the next page is the ones before it.
	Before uint
	Limit  int
}

// Events lists the audit trail, newest first. The next cursor is zero at the end.
func (s *Store) Events(ctx context.Context, q EventQuery) ([]Event, uint, error) {
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	tx := s.db.WithContext(ctx).Model(&auditRow{})
	if q.Actor != "" {
		tx = tx.Where("actor = ?", q.Actor)
	}
	if q.Action != "" {
		tx = tx.Where("action = ?", q.Action)
	}
	if q.Before > 0 {
		tx = tx.Where("id < ?", q.Before)
	}
	var rows []auditRow
	if err := tx.Order("id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("read the audit trail: %w", err)
	}
	var next uint
	if len(rows) > limit {
		rows = rows[:limit]
		next = rows[len(rows)-1].ID
	}
	out := make([]Event, 0, len(rows))
	for _, r := range rows {
		out = append(out, Event(r))
	}
	return out, next, nil
}

var _ server.RuleSource = (*Store)(nil)
var _ server.Auditor = (*Store)(nil)
