package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/database"
)

// Money is an amount in millionths of a US dollar. A price is dollars per million tokens, so
// tokens times that price is already in these units, and sums of spend stay exact.
type Money int64

// MaxMoney is the most a limit or a raise may be, $10 million. A larger figure is a typing mistake.
const MaxMoney = Money(10_000_000 * 1_000_000)

// Dollars is the amount as dollars, for display and for the wire.
func (m Money) Dollars() float64 { return float64(m) / 1e6 }

// ParseDollars turns dollars from the wire into Money, refusing a figure that is negative,
// not finite, or over MaxMoney. It rounds to the nearest millionth.
func ParseDollars(d float64) (Money, error) {
	if !finite(d) || d < 0 {
		return 0, errors.New("an amount must be zero or more dollars")
	}
	m := Money(math.Round(d * 1e6))
	if m > MaxMoney || d > MaxMoney.Dollars() {
		return 0, fmt.Errorf("an amount over $%.0f is a mistake", MaxMoney.Dollars())
	}
	return m, nil
}

// Usage is what one model call used. Input counts only the tokens that were neither read from
// nor written to a cache, so the four add up to what the caller was billed for. Reasoning is
// included in Output (matching OpenAI and OpenTelemetry) and kept for trace attribution.
type Usage struct {
	Input, Output, CacheRead, CacheWrite, Reasoning int
}

func (c Card) cacheReadRate() float64 {
	if c.CacheRead > 0 {
		return c.CacheRead
	}
	return c.Input
}

func (c Card) cacheWriteRate() float64 {
	if c.CacheWrite > 0 {
		return c.CacheWrite
	}
	return c.Input
}

// Cost is the price of a call, rounded up to the next millionth of a dollar so that a sum of
// many small calls can only be too high, never too low. When a card omits a cache rate, cached
// tokens fall back to the input rate rather than billing as free.
func (c Card) Cost(u Usage) Money {
	v := float64(u.Input)*c.Input + float64(u.Output)*c.Output +
		float64(u.CacheRead)*c.cacheReadRate() + float64(u.CacheWrite)*c.cacheWriteRate()
	if !finite(v) || v < 0 {
		return 0
	}
	return Money(math.Ceil(v))
}

// Estimate is the most a request can cost: its input tokens, plus the largest answer the model may
// give, once for each answer the request asks for. A caller counts every byte of the request as an
// input token, which is more than any tokenizer produces, so a request near a cap can be refused when
// it would have fitted. That is the price of a cap that holds when requests run at once. The figure
// never passes MaxMoney, so a request that asks for an absurd number of answers is refused by the cap
// and does not overflow.
func (c Card) Estimate(input, maxOutput, answers int) Money {
	if answers < 1 {
		answers = 1
	}
	rate := math.Max(c.Input, c.CacheWrite)
	v := math.Ceil(float64(input)*rate + float64(maxOutput)*float64(answers)*c.Output)
	if !finite(v) || v > float64(MaxMoney) {
		return MaxMoney
	}
	return Money(v)
}

// scaled multiplies an amount by a whole factor of 1 or more and holds the result to MaxMoney, so the
// figure a reservation is made at never passes the maximum Estimate promises, whatever the factor.
func scaled(m Money, factor int) Money {
	if factor < 1 {
		factor = 1
	}
	if m >= MaxMoney || m > MaxMoney/Money(factor) {
		return MaxMoney
	}
	return m * Money(factor)
}

// Scopes a budget may have.
const (
	ScopeServer  = "server"
	ScopePerson  = "person"
	ScopeDefault = "default"
)

// budgetRow is a cap on spend in one window. A server budget counts everyone. A person budget
// counts one subject. A default budget stands in for every person who has no budget of their
// own in that window, so a new person is bound from their first request.
type budgetRow struct {
	ID         uint      `gorm:"primaryKey;autoIncrement"`
	Scope      string    `gorm:"size:16;not null;uniqueIndex:idx_gateway_budget_slot,priority:1"`
	Subject    string    `gorm:"size:200;not null;uniqueIndex:idx_gateway_budget_slot,priority:2"`
	Window     string    `gorm:"column:window_name;size:16;not null;uniqueIndex:idx_gateway_budget_slot,priority:3"`
	LimitMicro int64     `gorm:"not null"`
	CreatedBy  string    `gorm:"size:200"`
	CreatedAt  time.Time `gorm:"precision:6;not null"`
	UpdatedAt  time.Time `gorm:"precision:6;not null"`
}

func (budgetRow) TableName() string { return "gateway_budgets" }

// raiseRow lifts a slot's limit for a while. It attaches to the slot, a scope, subject and
// window, and not to a budget row, so a raise for a person still applies when their limit comes
// from the default budget. It falls away by itself at ExpiresAt, or earlier when revoked.
type raiseRow struct {
	ID        uint       `gorm:"primaryKey;autoIncrement"`
	Scope     string     `gorm:"size:16;not null;index:idx_gateway_raise_slot,priority:1"`
	Subject   string     `gorm:"size:200;not null;index:idx_gateway_raise_slot,priority:2"`
	Window    string     `gorm:"column:window_name;size:16;not null;index:idx_gateway_raise_slot,priority:3"`
	AddMicro  int64      `gorm:"not null"`
	ExpiresAt time.Time  `gorm:"precision:6;not null"`
	Reason    string     `gorm:"size:500"`
	GrantedBy string     `gorm:"size:200"`
	RequestID *uint      `gorm:""`
	RevokedAt *time.Time `gorm:"precision:6"`
	RevokedBy string     `gorm:"size:200"`
	CreatedAt time.Time  `gorm:"precision:6;not null"`
}

func (raiseRow) TableName() string { return "gateway_raises" }

// requestRow is a person asking for more. An administrator decides it, and approving it makes
// a raise.
type requestRow struct {
	ID           uint       `gorm:"primaryKey;autoIncrement"`
	Subject      string     `gorm:"size:200;not null;index:idx_gateway_request_subject"`
	Window       string     `gorm:"column:window_name;size:16;not null"`
	WantedMicro  int64      `gorm:"not null"`
	Note         string     `gorm:"size:500"`
	Status       string     `gorm:"size:16;not null;index:idx_gateway_request_status"`
	DecidedBy    string     `gorm:"size:200"`
	DecisionNote string     `gorm:"size:500"`
	RaiseID      *uint      `gorm:""`
	CreatedAt    time.Time  `gorm:"precision:6;not null"`
	DecidedAt    *time.Time `gorm:"precision:6"`
}

func (requestRow) TableName() string { return "gateway_requests" }

// Request statuses.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusDenied   = "denied"
)

// personRow exists so that one person's requests can be made to take turns. A request locks the
// row of the person who made it, which is what stops two of their machines from each finding
// room for a request that together would not fit.
type personRow struct {
	ID      uint   `gorm:"primaryKey;autoIncrement"`
	Subject string `gorm:"size:200;not null;uniqueIndex:idx_gateway_person_subject"`
}

func (personRow) TableName() string { return "gateway_people" }

// holdRow is room set aside for a request that has been admitted and not yet answered. It
// counts against every cap that applies, so requests that run at once cannot jointly overshoot.
// A hold that is never released, because the server stopped, stops counting when it expires.
type holdRow struct {
	ID          uint      `gorm:"primaryKey;autoIncrement"`
	Subject     string    `gorm:"size:200;not null;index:idx_gateway_hold_subject"`
	Shared      string    `gorm:"column:shared_subject;size:200;not null;default:'';index:idx_gateway_hold_shared"`
	AmountMicro int64     `gorm:"not null"`
	CreatedAt   time.Time `gorm:"precision:6;not null;index:idx_gateway_hold_created"`
	ExpiresAt   time.Time `gorm:"precision:6;not null"`
}

func (holdRow) TableName() string { return "gateway_holds" }

// Outcomes a ledger row records.
const (
	OutcomeOK        = "ok"
	OutcomeEstimated = "estimated"
	OutcomeFailed    = "failed"
)

// ledgerRow is one settled call. It is appended and never changed. It holds metadata only: the
// server keeps no prompt and no answer.
type ledgerRow struct {
	ID               uint      `gorm:"primaryKey;autoIncrement"`
	CreatedAt        time.Time `gorm:"precision:6;not null;index:idx_gateway_ledger_time"`
	Subject          string    `gorm:"size:200;not null;index:idx_gateway_ledger_subject,priority:1"`
	TokenID          uint      `gorm:"not null"`
	Provider         string    `gorm:"size:64;not null"`
	Model            string    `gorm:"size:200;not null"`
	InputTokens      int       `gorm:"not null"`
	OutputTokens     int       `gorm:"not null"`
	CacheReadTokens  int       `gorm:"not null"`
	CacheWriteTokens int       `gorm:"not null"`
	CostMicro        int64     `gorm:"not null"`
	PriceSource      string    `gorm:"size:16;not null"`
	Outcome          string    `gorm:"size:16;not null"`
	// Shared is Payer.Shared. Subject beside it still says which workload made the call.
	Shared string `gorm:"column:shared_subject;size:200;not null;default:'';index:idx_gateway_ledger_shared"`
}

func (ledgerRow) TableName() string { return "gateway_ledger" }

// Payer is who a call is counted against.
type Payer struct {
	// Subject made the call. A budget that names it applies to it, and the ledger records it.
	Subject string
	// Shared is set for a workload that can mint itself new subjects, as anyone who can push a
	// branch can, and is the one name all of them have in common. The default budget is counted
	// against it, or each new subject would arrive with a full one.
	Shared string
}

// budgetSubject is who the payer's default budget, and a raise of it, belongs to.
func (p Payer) budgetSubject() string {
	if p.Shared != "" {
		return p.Shared
	}
	return p.Subject
}

func (p Payer) valid() error {
	if err := validSubject(p.Subject); err != nil {
		return err
	}
	return validSubject(p.budgetSubject())
}

// ownBudgets reads the budgets that name the payer, at most one for each window. One that names
// the caller itself is more particular than one that names what it shares, and wins.
func (p Payer) ownBudgets(db *gorm.DB) ([]budgetRow, error) {
	var rows []budgetRow
	if err := db.Where("scope = ? AND subject IN ?", ScopePerson, []string{p.Subject, p.budgetSubject()}).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the person's budgets: %w", err)
	}
	at := map[string]int{}
	var own []budgetRow
	for _, b := range rows {
		i, seen := at[b.Window]
		switch {
		case !seen:
			at[b.Window] = len(own)
			own = append(own, b)
		case b.Subject == p.Subject:
			own[i] = b
		}
	}
	return own, nil
}

// budgetsFor is every cap that applies to a payer: the server's, then their own in each window, then
// the default for the windows they have none in.
func budgetsFor(db *gorm.DB, servers []budgetRow, p Payer) ([]budgetRow, error) {
	own, err := p.ownBudgets(db)
	if err != nil {
		return nil, err
	}
	var defaults []budgetRow
	if err := db.Where("scope = ?", ScopeDefault).Find(&defaults).Error; err != nil {
		return nil, fmt.Errorf("read the default budgets: %w", err)
	}
	applies := append(append([]budgetRow(nil), servers...), own...)
	have := map[string]bool{}
	for _, b := range own {
		have[b.Window] = true
	}
	for _, b := range defaults {
		if !have[b.Window] {
			applies = append(applies, b)
		}
	}
	return applies, nil
}

func validSubject(s string) error {
	if s == "" || len(s) > 200 || strings.TrimSpace(s) != s {
		return invalid("a person is named by 1 to 200 characters with no space at either end")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return invalid("a person's name must not hold control characters")
		}
	}
	return nil
}

func checkSlot(scope, subject string, w Window) error {
	if !ValidWindow(w) {
		return invalid("the window must be one of hour, day, week or month")
	}
	switch scope {
	case ScopeServer, ScopeDefault:
		if subject != "" {
			return invalid("a %s budget is not for one person", scope)
		}
	case ScopePerson:
		return validSubject(subject)
	default:
		return invalid("the scope must be server, person or default")
	}
	return nil
}

// Budget is a cap as the admin API shows it, with what has been spent against it now.
type Budget struct {
	ID        uint      `json:"id"`
	Scope     string    `json:"scope"`
	Subject   string    `json:"subject"`
	Window    Window    `json:"window"`
	LimitUSD  float64   `json:"limit_usd"`
	RaisedUSD float64   `json:"raised_usd"`
	SpentUSD  float64   `json:"spent_usd"`
	HeldUSD   float64   `json:"held_usd"`
	ResetsAt  time.Time `json:"resets_at"`
	CreatedBy string    `json:"created_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SetBudget creates the cap for a slot or changes its limit. It is how an administrator edits a
// cap, and it takes effect on the next request.
func (s *Store) SetBudget(ctx context.Context, scope, subject string, w Window, limit Money, by string) (Budget, error) {
	if err := checkSlot(scope, subject, w); err != nil {
		s.deny(ctx, by, "gateway.budget.set", "budget", err)
		return Budget{}, err
	}
	if limit < 0 || limit > MaxMoney {
		err := invalid("the limit must be between $0 and $%.0f", MaxMoney.Dollars())
		s.deny(ctx, by, "gateway.budget.set", "budget", err)
		return Budget{}, err
	}
	var row budgetRow
	var was int64 = -1
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		now := time.Now().UTC()
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("scope = ? AND subject = ? AND window_name = ?", scope, subject, string(w)).Limit(1).Find(&row)
		if res.Error != nil {
			return fmt.Errorf("read the budget: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			row = budgetRow{Scope: scope, Subject: subject, Window: string(w), LimitMicro: int64(limit), CreatedBy: by, CreatedAt: now, UpdatedAt: now}
			was = -1
			if err := tx.Create(&row).Error; err != nil {
				if database.IsDuplicate(err) {
					return database.ErrRetry
				}
				return fmt.Errorf("create the budget: %w", err)
			}
			return nil
		}
		was = row.LimitMicro
		row.LimitMicro, row.UpdatedAt = int64(limit), now
		if err := tx.Save(&row).Error; err != nil {
			return fmt.Errorf("change the budget: %w", err)
		}
		return nil
	})
	if err != nil {
		return Budget{}, err
	}
	detail := fmt.Sprintf("%s %s %s limit=$%.2f", scope, subject, w, limit.Dollars())
	if was >= 0 {
		detail += fmt.Sprintf(" was=$%.2f", Money(was).Dollars())
	}
	s.record(ctx, by, "gateway.budget.set", "budget", detail)
	return s.budgetView(ctx, row, time.Now().UTC())
}

// DeleteBudget removes a cap. The slot then has no limit, unless a default applies to it.
func (s *Store) DeleteBudget(ctx context.Context, id uint, by string) error {
	var gone budgetRow
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		res := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Limit(1).Find(&gone)
		if res.Error != nil {
			return fmt.Errorf("read the budget: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return tx.Delete(&budgetRow{}, "id = ?", id).Error
	})
	if err != nil {
		return err
	}
	s.record(ctx, by, "gateway.budget.delete", "budget", fmt.Sprintf("%s %s %s", gone.Scope, gone.Subject, gone.Window))
	return nil
}

// Budgets lists every cap with what has been spent against it in its current window.
func (s *Store) Budgets(ctx context.Context) ([]Budget, error) {
	var rows []budgetRow
	if err := s.db.WithContext(ctx).Order("scope, subject, window_name").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list the budgets: %w", err)
	}
	now := time.Now().UTC()
	out := make([]Budget, 0, len(rows))
	for _, r := range rows {
		b, err := s.budgetView(ctx, r, now)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

func (s *Store) budgetView(ctx context.Context, r budgetRow, now time.Time) (Budget, error) {
	w := Window(r.Window)
	start, end, err := w.Bounds(now)
	if err != nil {
		return Budget{}, err
	}
	db := s.db.WithContext(ctx)
	raised, err := sumRaises(db, r.Scope, r.Subject, w, now)
	if err != nil {
		return Budget{}, err
	}
	// A default budget is a limit for each person, so one figure for it is the most any one person has
	// used. The server's total, which is what summing it as a server budget would give, is not that.
	sum := func() (Money, Money, error) { return sumSpend(db, r.Scope, r.Subject, start, now) }
	if r.Scope == ScopeDefault {
		sum = func() (Money, Money, error) { return mostByOnePerson(db, start, now) }
	}
	spent, held, err := sum()
	if err != nil {
		return Budget{}, err
	}
	return Budget{ID: r.ID, Scope: r.Scope, Subject: r.Subject, Window: w, LimitUSD: Money(r.LimitMicro).Dollars(),
		RaisedUSD: raised.Dollars(), SpentUSD: spent.Dollars(), HeldUSD: held.Dollars(), ResetsAt: end,
		CreatedBy: r.CreatedBy, UpdatedAt: r.UpdatedAt}, nil
}

// sumRaises adds up the raises in force on a slot.
func sumRaises(db *gorm.DB, scope, subject string, w Window, now time.Time) (Money, error) {
	var total int64
	err := db.Model(&raiseRow{}).
		Where("scope = ? AND subject = ? AND window_name = ? AND revoked_at IS NULL AND expires_at > ?", scope, subject, string(w), now).
		Select("COALESCE(SUM(add_micro), 0)").Scan(&total).Error
	if err != nil {
		return 0, fmt.Errorf("add up the raises: %w", err)
	}
	return Money(total), nil
}

// mostByOnePerson is the most any one person has settled since start, and the most any one person has
// held now. It is what a default budget is measured against, since that limit applies to each person.
// Workloads that share a default budget count as one person.
func mostByOnePerson(db *gorm.DB, start, now time.Time) (spent, held Money, err error) {
	const payer = "COALESCE(NULLIF(shared_subject, ''), subject)"
	var a, b int64
	if err = db.Raw("SELECT COALESCE(MAX(t.s), 0) FROM (SELECT SUM(amount_micro) AS s FROM gateway_holds WHERE created_at >= ? AND expires_at > ? GROUP BY "+payer+") t", start, now).Scan(&b).Error; err != nil {
		return 0, 0, fmt.Errorf("find the most one person holds: %w", err)
	}
	if err = db.Raw("SELECT COALESCE(MAX(t.s), 0) FROM (SELECT SUM(cost_micro) AS s FROM gateway_ledger WHERE created_at >= ? GROUP BY "+payer+") t", start).Scan(&a).Error; err != nil {
		return 0, 0, fmt.Errorf("find the most one person spent: %w", err)
	}
	return Money(a), Money(b), nil
}

// sumSpend is what has been settled since start and what is held now. A person's own scope
// counts only their rows. The server scope, and a default budget read as the server's, count
// everyone's when subject is empty. A subject counts what it spent and what was spent by those
// that share it.
//
// The holds are read first. Each statement sees what is committed when it starts, and a call that
// settles moves from the holds to the ledger: between the two reads it is counted twice, which
// refuses a request that might have fitted. Read the other way round it would be counted by
// neither, and a request over the cap would be let in.
func sumSpend(db *gorm.DB, scope, subject string, start, now time.Time) (spent, held Money, err error) {
	ledger := db.Model(&ledgerRow{}).Where("created_at >= ?", start)
	holds := db.Model(&holdRow{}).Where("created_at >= ? AND expires_at > ?", start, now)
	if scope == ScopePerson {
		const theirs = "(subject = ? OR shared_subject = ?)"
		ledger, holds = ledger.Where(theirs, subject, subject), holds.Where(theirs, subject, subject)
	}
	var a, b int64
	if err = holds.Select("COALESCE(SUM(amount_micro), 0)").Scan(&b).Error; err != nil {
		return 0, 0, fmt.Errorf("add up the holds: %w", err)
	}
	if err = ledger.Select("COALESCE(SUM(cost_micro), 0)").Scan(&a).Error; err != nil {
		return 0, 0, fmt.Errorf("add up the spend: %w", err)
	}
	return Money(a), Money(b), nil
}

// Refusal says why a request was not admitted, with the figures a person needs to act on it.
type Refusal struct {
	Scope    string    `json:"scope"`
	Subject  string    `json:"subject"`
	Window   Window    `json:"window"`
	Limit    Money     `json:"-"`
	Spent    Money     `json:"-"`
	Held     Money     `json:"-"`
	Wanted   Money     `json:"-"`
	ResetsAt time.Time `json:"resets_at"`
}

// Headroom is what the cap has left, never below zero.
func (r Refusal) Headroom() Money {
	h := r.Limit - r.Spent - r.Held
	if h < 0 {
		return 0
	}
	return h
}

// Error reads as the sentence the caller is shown.
func (r Refusal) Error() string {
	who := "the server's"
	if r.Scope != ScopeServer {
		who = "your"
	}
	return fmt.Sprintf("%s %s budget is $%.2f, $%.2f is spent or reserved and $%.2f is left; this request may cost up to $%.2f. It resets at %s",
		who, r.Window, r.Limit.Dollars(), (r.Spent + r.Held).Dollars(), r.Headroom().Dollars(), r.Wanted.Dollars(),
		r.ResetsAt.UTC().Format("2006-01-02 15:04 UTC"))
}

// Hold is room reserved for a request. Settle it when the upstream answers, or release it.
type Hold struct {
	ID      uint
	Subject string
	Shared  string
	Amount  Money
}

// DefaultHoldTTL is how long a hold counts before it is taken to be abandoned. It is longer than
// the server's write timeout, so a request that is still running is still counted.
const DefaultHoldTTL = 10 * time.Minute

// Reserve is ReserveFor for a person, who shares a budget with no one.
func (s *Store) Reserve(ctx context.Context, subject string, want Money, ttl time.Duration) (Hold, []Refusal, error) {
	return s.ReserveFor(ctx, Payer{Subject: subject}, want, ttl)
}

// ReserveFor admits a request if every cap that applies has room for want, and sets that room aside.
// The caps that apply are every server budget and, for the person, their own budget in each window
// or else the default for it. It returns the caps that had no room, and no hold, when it refuses.
//
// The server budgets, and then the row of whoever the default budget is counted for, are locked
// before anything is summed, in a fixed order, so two requests that meet at a cap take turns and the
// second sees the first's hold. The person's own and default budgets are read without a lock: a
// change to one made while a request is in flight is a limit that was valid either way, and the
// person's row already orders their requests.
// With no caps at all the request is admitted, because an administrator who set none asked for none;
// an error reading them is not admitted.
func (s *Store) ReserveFor(ctx context.Context, payer Payer, want Money, ttl time.Duration) (Hold, []Refusal, error) {
	if err := payer.valid(); err != nil {
		return Hold{}, nil, err
	}
	locked := payer.budgetSubject()
	if want < 0 {
		return Hold{}, nil, invalid("a request cannot cost less than nothing")
	}
	if ttl <= 0 {
		ttl = DefaultHoldTTL
	}
	var hold Hold
	var refused []Refusal
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		hold, refused = Hold{}, nil
		now := time.Now().UTC()

		var servers []budgetRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("scope = ?", ScopeServer).Order("id").Find(&servers).Error; err != nil {
			return fmt.Errorf("read the server budgets: %w", err)
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&personRow{Subject: locked}).Error; err != nil {
			return fmt.Errorf("record the person: %w", err)
		}
		var person personRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("subject = ?", locked).Take(&person).Error; err != nil {
			return fmt.Errorf("lock the person: %w", err)
		}
		applies, err := budgetsFor(tx, servers, payer)
		if err != nil {
			return err
		}
		if err := tx.Where("(subject = ? OR shared_subject = ?) AND expires_at <= ?", payer.Subject, locked, now).Delete(&holdRow{}).Error; err != nil {
			return fmt.Errorf("clear the lapsed holds: %w", err)
		}
		for _, b := range applies {
			w := Window(b.Window)
			start, end, err := w.Bounds(now)
			if err != nil {
				return err
			}
			scope, who := b.Scope, b.Subject
			if scope == ScopeDefault {
				scope, who = ScopePerson, locked
			}
			raised, err := sumRaises(tx, scope, who, w, now)
			if err != nil {
				return err
			}
			spent, held, err := sumSpend(tx, scope, who, start, now)
			if err != nil {
				return err
			}
			limit := Money(b.LimitMicro) + raised
			if spent+held+want > limit {
				refused = append(refused, Refusal{Scope: scope, Subject: who, Window: w, Limit: limit, Spent: spent, Held: held, Wanted: want, ResetsAt: end})
			}
		}
		if len(refused) > 0 {
			return nil
		}
		row := holdRow{Subject: payer.Subject, Shared: payer.Shared, AmountMicro: int64(want), CreatedAt: now, ExpiresAt: now.Add(ttl)}
		if err := tx.Create(&row).Error; err != nil {
			return fmt.Errorf("set the room aside: %w", err)
		}
		hold = Hold{ID: row.ID, Subject: payer.Subject, Shared: payer.Shared, Amount: want}
		return nil
	})
	if err != nil {
		return Hold{}, nil, err
	}
	return hold, refused, nil
}

// Call is what the ledger records of one call.
type Call struct {
	Subject     string
	TokenID     uint
	Provider    string
	Model       string
	Usage       Usage
	Cost        Money
	PriceSource string
	Outcome     string
}

// Settle writes the call to the ledger and gives back the hold. It writes the ledger row whether
// or not the hold is still there, because spend that happened is spend: a hold that lapsed during a
// slow call must not make the call free. The cost may exceed the hold, since a hold is an
// estimate; the next request sees the true figure.
func (s *Store) Settle(ctx context.Context, h Hold, c Call) error {
	if c.Subject == "" {
		c.Subject = h.Subject
	}
	if c.Outcome == "" {
		c.Outcome = OutcomeOK
	}
	if c.Cost < 0 {
		return errors.New("a call cannot cost less than nothing")
	}
	return s.db.Transact(ctx, func(tx *gorm.DB) error {
		if h.ID != 0 {
			if err := tx.Delete(&holdRow{}, "id = ?", h.ID).Error; err != nil {
				return fmt.Errorf("give back the hold: %w", err)
			}
		}
		row := ledgerRow{CreatedAt: time.Now().UTC(), Subject: c.Subject, Shared: h.Shared, TokenID: c.TokenID, Provider: c.Provider, Model: c.Model,
			InputTokens: c.Usage.Input, OutputTokens: c.Usage.Output, CacheReadTokens: c.Usage.CacheRead, CacheWriteTokens: c.Usage.CacheWrite,
			CostMicro: int64(c.Cost), PriceSource: c.PriceSource, Outcome: c.Outcome}
		if err := tx.Create(&row).Error; err != nil {
			return fmt.Errorf("write the ledger: %w", err)
		}
		return nil
	})
}

// Release gives back a hold for a request that spent nothing, such as one the upstream refused
// before it began.
func (s *Store) Release(ctx context.Context, h Hold) error {
	if h.ID == 0 {
		return nil
	}
	if err := s.db.WithContext(ctx).Delete(&holdRow{}, "id = ?", h.ID).Error; err != nil {
		return fmt.Errorf("give back the hold: %w", err)
	}
	return nil
}
