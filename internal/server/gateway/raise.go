package gateway

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// MaxRaiseDays is the longest a raise may last. A raise that has to last longer is a new limit,
// which an administrator sets on the budget itself.
const MaxRaiseDays = 366

// Raise is a temporary lift of a cap, as the admin API shows it.
type Raise struct {
	ID        uint       `json:"id"`
	Scope     string     `json:"scope"`
	Subject   string     `json:"subject"`
	Window    Window     `json:"window"`
	AddUSD    float64    `json:"add_usd"`
	ExpiresAt time.Time  `json:"expires_at"`
	Active    bool       `json:"active"`
	Reason    string     `json:"reason"`
	GrantedBy string     `json:"granted_by"`
	RequestID *uint      `json:"request_id"`
	RevokedAt *time.Time `json:"revoked_at"`
	CreatedAt time.Time  `json:"created_at"`
}

func raiseOf(r raiseRow, now time.Time) Raise {
	return Raise{ID: r.ID, Scope: r.Scope, Subject: r.Subject, Window: Window(r.Window), AddUSD: Money(r.AddMicro).Dollars(),
		ExpiresAt: r.ExpiresAt, Active: r.RevokedAt == nil && r.ExpiresAt.After(now), Reason: r.Reason, GrantedBy: r.GrantedBy,
		RequestID: r.RequestID, RevokedAt: r.RevokedAt, CreatedAt: r.CreatedAt}
}

// NewRaise is what an administrator gives to lift a cap for a while.
type NewRaise struct {
	Scope, Subject string
	Window         Window
	Add            Money
	ExpiresAt      time.Time
	Reason         string
}

func checkRaise(in NewRaise, now time.Time) error {
	if in.Scope == ScopeDefault {
		return invalid("a raise is for the server or for one person: raise a person's own slot, or change the default")
	}
	if err := checkSlot(in.Scope, in.Subject, in.Window); err != nil {
		return err
	}
	switch {
	case in.Add <= 0 || in.Add > MaxMoney:
		return invalid("a raise must be more than $0 and at most $%.0f", MaxMoney.Dollars())
	case !in.ExpiresAt.After(now):
		return invalid("a raise must end in the future")
	case in.ExpiresAt.After(now.AddDate(0, 0, MaxRaiseDays)):
		return invalid("a raise may last at most %d days; set the limit on the budget for longer", MaxRaiseDays)
	case len(in.Reason) > 500:
		return invalid("the reason is at most 500 characters")
	}
	return nil
}

// CreateRaise lifts a cap until a time. The raise adds to the slot's limit and is gone on its own
// when it expires.
func (s *Store) CreateRaise(ctx context.Context, in NewRaise, by string) (Raise, error) {
	now := time.Now().UTC()
	in.ExpiresAt = in.ExpiresAt.UTC()
	if err := checkRaise(in, now); err != nil {
		s.deny(ctx, by, "gateway.raise.create", "raise", err)
		return Raise{}, err
	}
	row := raiseRow{Scope: in.Scope, Subject: in.Subject, Window: string(in.Window), AddMicro: int64(in.Add), ExpiresAt: in.ExpiresAt,
		Reason: in.Reason, GrantedBy: clip(by, 200), CreatedAt: now}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return Raise{}, fmt.Errorf("write the raise: %w", err)
	}
	s.record(ctx, by, "gateway.raise.create", "raise", fmt.Sprintf("%s %s %s +$%.2f until %s", in.Scope, in.Subject, in.Window, in.Add.Dollars(), in.ExpiresAt.Format(time.RFC3339)))
	return raiseOf(row, now), nil
}

// Raises lists raises, newest first. Only those in force unless all is set.
func (s *Store) Raises(ctx context.Context, all bool) ([]Raise, error) {
	now := time.Now().UTC()
	q := s.db.WithContext(ctx).Order("id DESC").Limit(500)
	if !all {
		q = q.Where("revoked_at IS NULL AND expires_at > ?", now)
	}
	var rows []raiseRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list the raises: %w", err)
	}
	out := make([]Raise, 0, len(rows))
	for _, r := range rows {
		out = append(out, raiseOf(r, now))
	}
	return out, nil
}

// RevokeRaise ends a raise now. The row stays, so the trail shows it was given.
func (s *Store) RevokeRaise(ctx context.Context, id uint, by string) error {
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var row raiseRow
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Limit(1).Find(&row)
		if res.Error != nil {
			return fmt.Errorf("read the raise: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		if row.RevokedAt != nil {
			return nil
		}
		now := time.Now().UTC()
		row.RevokedAt, row.RevokedBy = &now, clip(by, 200)
		return tx.Save(&row).Error
	})
	if err != nil {
		return err
	}
	s.record(ctx, by, "gateway.raise.revoke", "raise", fmt.Sprintf("id=%d", id))
	return nil
}

// MaxOpenRequests bounds how many requests one person may have waiting, so a script cannot
// fill the administrator's list.
const MaxOpenRequests = 5

// Request is a person's ask for more, as the admin API shows it.
type Request struct {
	ID           uint       `json:"id"`
	Subject      string     `json:"subject"`
	Window       Window     `json:"window"`
	WantedUSD    float64    `json:"wanted_usd"`
	Note         string     `json:"note"`
	Status       string     `json:"status"`
	DecidedBy    string     `json:"decided_by"`
	DecisionNote string     `json:"decision_note"`
	RaiseID      *uint      `json:"raise_id"`
	CreatedAt    time.Time  `json:"created_at"`
	DecidedAt    *time.Time `json:"decided_at"`
}

func requestOf(r requestRow) Request {
	return Request{ID: r.ID, Subject: r.Subject, Window: Window(r.Window), WantedUSD: Money(r.WantedMicro).Dollars(), Note: r.Note,
		Status: r.Status, DecidedBy: r.DecidedBy, DecisionNote: r.DecisionNote, RaiseID: r.RaiseID, CreatedAt: r.CreatedAt, DecidedAt: r.DecidedAt}
}

// AskForMore is AskForMoreAs for a person, who shares a budget with no one.
func (s *Store) AskForMore(ctx context.Context, subject string, w Window, want Money, note string) (Request, error) {
	return s.AskForMoreAs(ctx, Payer{Subject: subject}, w, want, note)
}

// slot is whose budget a payer's request in one window is about: the one that names the payer, or
// else the default counted for what it shares. A raise given on the request then lifts the cap that
// refused the call, and a workload cannot pass MaxOpenRequests by asking under a new subject.
func (p Payer) slot(db *gorm.DB, w Window) (string, error) {
	own, err := p.ownBudgets(db)
	if err != nil {
		return "", err
	}
	for _, b := range own {
		if b.Window == string(w) {
			return b.Subject, nil
		}
	}
	return p.budgetSubject(), nil
}

// AskForMoreAs records a request for room in one of the payer's windows. The payer is who the
// caller was identified as, never a name the request body gives.
func (s *Store) AskForMoreAs(ctx context.Context, payer Payer, w Window, want Money, note string) (Request, error) {
	if err := payer.valid(); err != nil {
		return Request{}, err
	}
	if err := checkSlot(ScopePerson, payer.Subject, w); err != nil {
		return Request{}, err
	}
	if want <= 0 || want > MaxMoney {
		return Request{}, invalid("ask for more than $0 and at most $%.0f", MaxMoney.Dollars())
	}
	if len(note) > 500 {
		return Request{}, invalid("the note is at most 500 characters")
	}
	var out requestRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		subject, err := payer.slot(tx, w)
		if err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&personRow{Subject: subject}).Error; err != nil {
			return fmt.Errorf("record the person: %w", err)
		}
		var person personRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("subject = ?", subject).Take(&person).Error; err != nil {
			return fmt.Errorf("lock the person: %w", err)
		}
		var open int64
		if err := tx.Model(&requestRow{}).Where("subject = ? AND status = ?", subject, StatusPending).Count(&open).Error; err != nil {
			return fmt.Errorf("count the open requests: %w", err)
		}
		if open >= MaxOpenRequests {
			return fmt.Errorf("%w: %d requests are waiting; wait for an answer", ErrConflict, open)
		}
		out = requestRow{Subject: subject, Window: string(w), WantedMicro: int64(want), Note: note, Status: StatusPending, CreatedAt: time.Now().UTC()}
		if err := tx.Create(&out).Error; err != nil {
			return fmt.Errorf("write the request: %w", err)
		}
		return nil
	})
	if err != nil {
		return Request{}, err
	}
	s.record(ctx, payer.Subject, "gateway.request.create", "request", fmt.Sprintf("%s +$%.2f", w, want.Dollars()))
	return requestOf(out), nil
}

// Requests lists requests, newest first, filtered to a status when one is given.
func (s *Store) Requests(ctx context.Context, status string) ([]Request, error) {
	q := s.db.WithContext(ctx).Order("id DESC").Limit(500)
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var rows []requestRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list the requests: %w", err)
	}
	out := make([]Request, 0, len(rows))
	for _, r := range rows {
		out = append(out, requestOf(r))
	}
	return out, nil
}

// MyRequests lists a payer's requests, and those of whoever shares its budget, newest first.
func (s *Store) MyRequests(ctx context.Context, payer Payer) ([]Request, error) {
	var rows []requestRow
	if err := s.db.WithContext(ctx).Where("subject IN ?", []string{payer.Subject, payer.budgetSubject()}).Order("id DESC").Limit(50).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list the requests: %w", err)
	}
	out := make([]Request, 0, len(rows))
	for _, r := range rows {
		out = append(out, requestOf(r))
	}
	return out, nil
}

// Decision is an administrator's answer to a request. Approving creates a raise for the amount
// and until the time given, which need not be what was asked for.
type Decision struct {
	Approve   bool
	Add       Money
	ExpiresAt time.Time
	Note      string
}

// Decide answers a pending request. A request is decided once: a second answer is a conflict, so two
// administrators who open it together cannot both approve.
func (s *Store) Decide(ctx context.Context, id uint, d Decision, by string) (Request, error) {
	if len(d.Note) > 500 {
		return Request{}, invalid("the note is at most 500 characters")
	}
	var out requestRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Limit(1).Find(&out)
		if res.Error != nil {
			return fmt.Errorf("read the request: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		if out.Status != StatusPending {
			return fmt.Errorf("%w: the request was already %s", ErrConflict, out.Status)
		}
		now := time.Now().UTC()
		out.DecidedBy, out.DecisionNote, out.DecidedAt = clip(by, 200), d.Note, &now
		if !d.Approve {
			out.Status = StatusDenied
			return tx.Save(&out).Error
		}
		in := NewRaise{Scope: ScopePerson, Subject: out.Subject, Window: Window(out.Window), Add: d.Add, ExpiresAt: d.ExpiresAt.UTC(), Reason: "request " + fmt.Sprint(out.ID)}
		if err := checkRaise(in, now); err != nil {
			return err
		}
		rid := out.ID
		raise := raiseRow{Scope: in.Scope, Subject: in.Subject, Window: string(in.Window), AddMicro: int64(in.Add), ExpiresAt: in.ExpiresAt,
			Reason: in.Reason, GrantedBy: clip(by, 200), RequestID: &rid, CreatedAt: now}
		if err := tx.Create(&raise).Error; err != nil {
			return fmt.Errorf("write the raise: %w", err)
		}
		out.Status, out.RaiseID = StatusApproved, &raise.ID
		return tx.Save(&out).Error
	})
	if err != nil {
		if errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict) {
			s.deny(ctx, by, "gateway.request.decide", "request", err)
		}
		return Request{}, err
	}
	verb := "gateway.request.deny"
	if d.Approve {
		verb = "gateway.request.approve"
	}
	s.record(ctx, by, verb, "request", fmt.Sprintf("id=%d %s", id, out.Subject))
	return requestOf(out), nil
}
