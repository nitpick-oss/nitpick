// Package notify stores outbound webhook targets, seals optional HMAC signing
// secrets at rest, and delivers review and gateway alerts over an SSRF-safe
// HTTP client with a delivery log.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/privateip"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
)

// Supported payload formats for outbound notification targets.
const (
	FormatWebhook = "webhook"
	FormatSlack   = "slack"
	FormatDiscord = "discord"
	FormatTeams   = "teams"
)

// Supported event types that notification targets may subscribe to.
const (
	EventReviewHighRisk     = "review.high_risk"
	EventReviewIncomplete   = "review.incomplete"
	EventReviewCriticalVuln = "review.critical_vulnerability"
	EventGatewaySpendCap    = "gateway.spend_cap"
	EventTest               = "notification.test"
)

// Formats lists the supported payload formats in UI display order.
var Formats = []string{FormatWebhook, FormatSlack, FormatDiscord, FormatTeams}

// SubscribableEvents lists the event types operators may subscribe a target to.
var SubscribableEvents = []string{
	EventReviewHighRisk,
	EventReviewIncomplete,
	EventReviewCriticalVuln,
	EventGatewaySpendCap,
}

// Sentinel errors returned by Store so HTTP handlers map validation,
// missing-record, and conflict failures without inspecting driver text.
var (
	ErrInvalid       = errors.New("invalid notification target")
	ErrNotFound      = errors.New("notification target not found")
	ErrDuplicateName = errors.New("notification target name already exists")
)

var internalSuffixes = []string{".localhost", ".local", ".internal", ".lan", ".home.arpa", ".svc", ".cluster.local"}

type targetRow struct {
	ID           uint      `gorm:"primaryKey;autoIncrement"`
	Name         string    `gorm:"size:100;not null;uniqueIndex:idx_notify_target_name"`
	Format       string    `gorm:"size:20;not null"`
	URL          string    `gorm:"size:500;not null"`
	SecretSealed string    `gorm:"size:512;not null;default:''"`
	SecretHint   string    `gorm:"size:16;not null;default:''"`
	EventsJSON   string    `gorm:"type:text;not null"`
	RepoFilter   string    `gorm:"size:200;not null;default:''"`
	Enabled      bool      `gorm:"not null;default:true"`
	CreatedBy    string    `gorm:"size:200;not null;default:''"`
	CreatedAt    time.Time `gorm:"precision:6;not null"`
	UpdatedAt    time.Time `gorm:"precision:6;not null"`
}

func (targetRow) TableName() string { return "notification_targets" }

type deliveryRow struct {
	ID          uint      `gorm:"primaryKey;autoIncrement"`
	TargetID    uint      `gorm:"not null;index:idx_notify_delivery_target"`
	TargetName  string    `gorm:"size:100;not null"`
	Event       string    `gorm:"size:64;not null"`
	Repo        string    `gorm:"size:200;not null;default:''"`
	StatusCode  int       `gorm:"not null;default:0"`
	OK          bool      `gorm:"not null;default:false"`
	Error       string    `gorm:"size:500;not null;default:''"`
	DurationMS  int64     `gorm:"not null;default:0"`
	DeliveredAt time.Time `gorm:"precision:6;not null;index:idx_notify_delivery_at"`
}

func (deliveryRow) TableName() string { return "notification_deliveries" }

// Models returns the SQL tables this package migrates.
func Models() []any {
	return []any{&targetRow{}, &deliveryRow{}}
}

// Target is the public view of a configured webhook target. It never carries
// the signing secret or sealed ciphertext.
type Target struct {
	ID     uint   `json:"id"`
	Name   string `json:"name"`
	Format string `json:"format"`
	// URL is masked: whoever has the path of a chat service's webhook can post to it.
	URL        string    `json:"url"`
	Events     []string  `json:"events"`
	RepoFilter string    `json:"repo_filter"`
	Enabled    bool      `json:"enabled"`
	SecretSet  bool      `json:"secret_set"`
	SecretHint string    `json:"secret_hint,omitempty"`
	CreatedBy  string    `json:"created_by"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Delivery records one outbound webhook attempt.
type Delivery struct {
	ID          uint      `json:"id"`
	TargetID    uint      `json:"target_id"`
	TargetName  string    `json:"target_name"`
	Event       string    `json:"event"`
	Repo        string    `json:"repo,omitempty"`
	StatusCode  int       `json:"status_code"`
	OK          bool      `json:"ok"`
	Error       string    `json:"error,omitempty"`
	DurationMS  int64     `json:"duration_ms"`
	DeliveredAt time.Time `json:"delivered_at"`
}

// TargetInput holds the fields accepted when creating or updating a target.
type TargetInput struct {
	Name       string   `json:"name"`
	Format     string   `json:"format"`
	URL        string   `json:"url"`
	Secret     string   `json:"secret,omitempty"`
	Events     []string `json:"events"`
	RepoFilter *string  `json:"repo_filter,omitempty"`
	Enabled    *bool    `json:"enabled,omitempty"`
}

// Store persists notification targets and delivery history in SQL.
type Store struct {
	db           *database.DB
	sealer       *seal.Sealer
	allowPrivate bool
	now          func() time.Time
}

// NewStore builds a Store over db. sealer may be nil when no master key is
// configured; in that case unsigned targets (such as Slack/Discord/Teams
// incoming webhooks) work while HMAC signing secrets are refused.
func NewStore(db *database.DB, sealer *seal.Sealer) *Store {
	return &Store{
		db:     db,
		sealer: sealer,
		now:    func() time.Time { return time.Now().UTC() },
	}
}

// HasSealer reports whether this store can seal webhook signing secrets.
func (s *Store) HasSealer() bool { return s.sealer != nil }

// ValidateTargetURL checks that raw is a safe outbound webhook address.
// Production targets must use https, carry no embedded credentials, and must
// not point at loopback, private, link-local, or internal hostnames.
func ValidateTargetURL(raw string, allowPrivate bool) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 500 {
		return fmt.Errorf("%w: URL must be between 1 and 500 characters", ErrInvalid)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: URL must be a valid https address", ErrInvalid)
	}
	if u.User != nil {
		return fmt.Errorf("%w: URL must not contain embedded credentials", ErrInvalid)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && (!allowPrivate || scheme != "http") {
		return fmt.Errorf("%w: URL must use https", ErrInvalid)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return fmt.Errorf("%w: URL must include a host", ErrInvalid)
	}
	if !allowPrivate {
		if host == "localhost" {
			return fmt.Errorf("%w: localhost webhook URLs are not allowed", ErrInvalid)
		}
		for _, sfx := range internalSuffixes {
			if strings.HasSuffix(host, sfx) {
				return fmt.Errorf("%w: internal hostnames are not allowed", ErrInvalid)
			}
		}
		if ip := net.ParseIP(host); ip != nil && privateip.Is(ip) {
			return fmt.Errorf("%w: private or link-local IP addresses are not allowed", ErrInvalid)
		}
	}
	return nil
}

// maskedPath stands where the path of a webhook URL is not shown.
const maskedPath = "/..."

// maskURL shows where a webhook goes without what it takes to use it: the scheme, the host and,
// when enough is left hidden, the last four characters.
func maskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	rest := strings.TrimPrefix(u.RequestURI(), "/")
	if u.Fragment != "" {
		rest += "#" + u.EscapedFragment()
	}
	if rest == "" {
		return raw
	}
	masked := u.Scheme + "://" + u.Host + maskedPath
	if len(rest) >= minSecretLen {
		masked += rest[len(rest)-4:]
	}
	return masked
}

// refuseMasked catches a masked URL sent back as if it were an address.
func refuseMasked(raw string) error {
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && strings.HasPrefix(u.Path, maskedPath) {
		return fmt.Errorf("%w: give the whole URL; the one shown has its path hidden", ErrInvalid)
	}
	return nil
}

func validFormat(f string) bool {
	for _, allowed := range Formats {
		if f == allowed {
			return true
		}
	}
	return false
}

func cleanEvents(events []string) ([]string, error) {
	allowed := map[string]bool{}
	for _, e := range SubscribableEvents {
		allowed[e] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range events {
		e := strings.TrimSpace(raw)
		if !allowed[e] {
			return nil, fmt.Errorf("%w: unknown event type %q", ErrInvalid, e)
		}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: select at least one event", ErrInvalid)
	}
	return out, nil
}

const secretPurpose = "notify.target.secret"

// minSecretLen is the shortest signing secret taken. A receiver's copy of one delivery is
// enough to try guesses against, offline and at any speed.
const minSecretLen = 16

// secretHint is the end of a secret, to tell two apart by, and nothing for one so short that
// the hint would be much of it.
func secretHint(plain string) string {
	r := []rune(plain)
	if len(r) < minSecretLen {
		return ""
	}
	return string(r[len(r)-4:])
}

// sealSecret seals a signing secret. An empty one means the target has none. One that is only
// spaces is refused: it was meant to be something, and taking it for none would leave the
// deliveries unsigned.
func (s *Store) sealSecret(given string) (sealed, hint string, err error) {
	if given == "" {
		return "", "", nil
	}
	plain := strings.TrimSpace(given)
	if s.sealer == nil {
		return "", "", fmt.Errorf("%w: a master key is required to store webhook signing secrets", ErrInvalid)
	}
	if utf8.RuneCountInString(plain) < minSecretLen || len(plain) > 256 {
		return "", "", fmt.Errorf("%w: signing secret must be %d to 256 characters", ErrInvalid, minSecretLen)
	}
	ct, err := s.sealer.Seal(secretPurpose, []byte(plain))
	if err != nil {
		return "", "", fmt.Errorf("seal webhook secret: %w", err)
	}
	return ct, secretHint(plain), nil
}

// sealedTargets reads the targets that have a signing secret.
func sealedTargets(db *gorm.DB) ([]targetRow, error) {
	var rows []targetRow
	if err := db.Where("secret_sealed <> ?", "").Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the notification targets: %w", err)
	}
	return rows, nil
}

// Unreadable lists the targets whose signing secret is sealed under a master key sealer does not
// have. Every delivery to one fails.
func (s *Store) Unreadable(ctx context.Context, sealer *seal.Sealer) ([]string, error) {
	rows, err := sealedTargets(s.db.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		id, err := seal.KeyID(r.SecretSealed)
		switch {
		case err != nil:
			out = append(out, r.Name+" (its secret is damaged)")
		case !sealer.Knows(id):
			out = append(out, fmt.Sprintf("%s (sealed under key %s)", r.Name, id))
		}
	}
	return out, nil
}

// RotateSecrets reseals every signing secret under sealer's current key, in one transaction, so a
// secret that cannot be opened leaves every row as it was. The rows are locked, so a secret replaced
// while this runs is not put back. It reports how many it moved and is harmless to run again.
func (s *Store) RotateSecrets(ctx context.Context, sealer *seal.Sealer) (int, error) {
	moved := 0
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		moved = 0
		rows, err := sealedTargets(tx.Clauses(clause.Locking{Strength: "UPDATE"}))
		if err != nil {
			return err
		}
		for _, r := range rows {
			need, err := sealer.NeedsRotation(r.SecretSealed)
			if err != nil {
				return fmt.Errorf("notification target %s: %w", r.Name, err)
			}
			if !need {
				continue
			}
			plain, err := sealer.Open(secretPurpose, r.SecretSealed)
			if err != nil {
				return fmt.Errorf("notification target %s: %w", r.Name, err)
			}
			sealed, err := sealer.Seal(secretPurpose, plain)
			if err != nil {
				return fmt.Errorf("notification target %s: %w", r.Name, err)
			}
			// The hint is worked out again because an earlier release kept the whole of a short secret as one.
			change := map[string]any{"secret_sealed": sealed, "secret_hint": secretHint(string(plain))}
			if err := tx.Model(&targetRow{}).Where("id = ?", r.ID).Updates(change).Error; err != nil {
				return fmt.Errorf("write notification target %s: %w", r.Name, err)
			}
			moved++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return moved, nil
}

func (s *Store) openSecret(sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if s.sealer == nil {
		return "", errors.New("master key is not configured to open webhook signing secret")
	}
	raw, err := s.sealer.Open(secretPurpose, sealed)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func targetOf(row targetRow) Target {
	var events []string
	_ = json.Unmarshal([]byte(row.EventsJSON), &events)
	if events == nil {
		events = []string{}
	}
	return Target{
		ID:         row.ID,
		Name:       row.Name,
		Format:     row.Format,
		URL:        maskURL(row.URL),
		Events:     events,
		RepoFilter: row.RepoFilter,
		Enabled:    row.Enabled,
		SecretSet:  row.SecretSealed != "",
		SecretHint: row.SecretHint,
		CreatedBy:  row.CreatedBy,
		CreatedAt:  row.CreatedAt,
		UpdatedAt:  row.UpdatedAt,
	}
}

func deliveryOf(row deliveryRow) Delivery {
	return Delivery(row)
}

// CreateTarget validates and stores a new outbound notification target.
func (s *Store) CreateTarget(ctx context.Context, in TargetInput, actor string) (Target, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 100 {
		return Target{}, fmt.Errorf("%w: name must be between 1 and 100 characters", ErrInvalid)
	}
	format := strings.ToLower(strings.TrimSpace(in.Format))
	if format == "" {
		format = FormatWebhook
	}
	if !validFormat(format) {
		return Target{}, fmt.Errorf("%w: unsupported format %q", ErrInvalid, format)
	}
	if err := ValidateTargetURL(in.URL, s.allowPrivate); err != nil {
		return Target{}, err
	}
	if err := refuseMasked(in.URL); err != nil {
		return Target{}, err
	}
	events, err := cleanEvents(in.Events)
	if err != nil {
		return Target{}, err
	}
	repoFilter := ""
	if in.RepoFilter != nil {
		repoFilter = strings.TrimSpace(*in.RepoFilter)
	}
	if len(repoFilter) > 200 {
		return Target{}, fmt.Errorf("%w: repository filter is too long", ErrInvalid)
	}
	sealed, hint, err := s.sealSecret(in.Secret)
	if err != nil {
		return Target{}, err
	}
	eventsRaw, err := json.Marshal(events)
	if err != nil {
		return Target{}, fmt.Errorf("encode events: %w", err)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	now := s.now()
	row := targetRow{
		Name:         name,
		Format:       format,
		URL:          strings.TrimSpace(in.URL),
		SecretSealed: sealed,
		SecretHint:   hint,
		EventsJSON:   string(eventsRaw),
		RepoFilter:   repoFilter,
		Enabled:      enabled,
		CreatedBy:    strings.TrimSpace(actor),
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		if database.IsDuplicate(err) {
			return Target{}, ErrDuplicateName
		}
		return Target{}, fmt.Errorf("create notification target: %w", err)
	}
	return targetOf(row), nil
}

// UpdateTarget updates an existing notification target. Fields omitted or empty
// in partial updates keep their existing values; Enabled is updated when non-nil. The URL as
// ListTargets shows it is taken for no change, since a form sends back what it was given.
func (s *Store) UpdateTarget(ctx context.Context, id uint, in TargetInput) (Target, error) {
	var out Target
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var row targetRow
		// Locked, because the whole row is written back: a rotation or another change that landed
		// in between would be undone.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read notification target: %w", err)
		}
		if err := s.applyInput(&row, in); err != nil {
			return err
		}
		if err := tx.Save(&row).Error; err != nil {
			if database.IsDuplicate(err) {
				return ErrDuplicateName
			}
			return fmt.Errorf("update notification target: %w", err)
		}
		out = targetOf(row)
		return nil
	})
	if err != nil {
		return Target{}, err
	}
	return out, nil
}

// applyInput checks what an update gives and sets it on row.
func (s *Store) applyInput(row *targetRow, in TargetInput) error {
	if name := strings.TrimSpace(in.Name); name != "" {
		if len(name) > 100 {
			return fmt.Errorf("%w: name must be 100 characters or fewer", ErrInvalid)
		}
		row.Name = name
	}
	if format := strings.ToLower(strings.TrimSpace(in.Format)); format != "" {
		if !validFormat(format) {
			return fmt.Errorf("%w: unsupported format %q", ErrInvalid, format)
		}
		row.Format = format
	}
	if rawURL := strings.TrimSpace(in.URL); rawURL != "" && rawURL != maskURL(row.URL) {
		if err := ValidateTargetURL(rawURL, s.allowPrivate); err != nil {
			return err
		}
		if err := refuseMasked(rawURL); err != nil {
			return err
		}
		row.URL = rawURL
	}
	if len(in.Events) > 0 {
		events, err := cleanEvents(in.Events)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(events)
		if err != nil {
			return fmt.Errorf("encode events: %w", err)
		}
		row.EventsJSON = string(raw)
	}
	if in.RepoFilter != nil {
		rf := strings.TrimSpace(*in.RepoFilter)
		if len(rf) > 200 {
			return fmt.Errorf("%w: repository filter is too long", ErrInvalid)
		}
		row.RepoFilter = rf
	}
	if in.Secret != "" {
		sealed, hint, err := s.sealSecret(in.Secret)
		if err != nil {
			return err
		}
		row.SecretSealed = sealed
		row.SecretHint = hint
	}
	if in.Enabled != nil {
		row.Enabled = *in.Enabled
	}
	row.UpdatedAt = s.now()
	return nil
}

// DeleteTarget removes a notification target by ID.
func (s *Store) DeleteTarget(ctx context.Context, id uint) error {
	res := s.db.WithContext(ctx).Delete(&targetRow{}, "id = ?", id)
	if res.Error != nil {
		return fmt.Errorf("delete notification target: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ListTargets returns all configured notification targets ordered by name.
func (s *Store) ListTargets(ctx context.Context) ([]Target, error) {
	var rows []targetRow
	if err := s.db.WithContext(ctx).Order("name ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list notification targets: %w", err)
	}
	out := make([]Target, 0, len(rows))
	for _, r := range rows {
		out = append(out, targetOf(r))
	}
	return out, nil
}

func (s *Store) getTargetRow(ctx context.Context, id uint) (targetRow, error) {
	var row targetRow
	if err := s.db.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return targetRow{}, ErrNotFound
		}
		return targetRow{}, fmt.Errorf("read notification target: %w", err)
	}
	return row, nil
}

func (s *Store) enabledTargetRows(ctx context.Context) ([]targetRow, error) {
	var rows []targetRow
	if err := s.db.WithContext(ctx).Where("enabled = ?", true).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list enabled notification targets: %w", err)
	}
	return rows, nil
}

const (
	// deliveryRetention is how long a delivery is kept, and maxDeliveries how many are, since how
	// many are made is up to whoever reports reviews.
	deliveryRetention = 30 * 24 * time.Hour
	maxDeliveries     = 10_000
)

// PruneDeliveries deletes the deliveries that are too old to keep, and then the oldest of those left
// over keep.
func (s *Store) PruneDeliveries(ctx context.Context, keep int) error {
	db := s.db.WithContext(ctx)
	if err := db.Where("delivered_at < ?", s.now().Add(-deliveryRetention)).Delete(&deliveryRow{}).Error; err != nil {
		return fmt.Errorf("delete old notification deliveries: %w", err)
	}
	var over []uint
	if err := db.Model(&deliveryRow{}).Order("id DESC").Offset(keep).Limit(1).Pluck("id", &over).Error; err != nil {
		return fmt.Errorf("count the notification deliveries: %w", err)
	}
	if len(over) == 0 {
		return nil
	}
	if err := db.Where("id <= ?", over[0]).Delete(&deliveryRow{}).Error; err != nil {
		return fmt.Errorf("delete notification deliveries over the limit: %w", err)
	}
	return nil
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// RecordDelivery stores one delivery attempt.
func (s *Store) RecordDelivery(ctx context.Context, d Delivery) (Delivery, error) {
	errMsg := clipRunes(strings.TrimSpace(d.Error), 480)
	at := d.DeliveredAt
	if at.IsZero() {
		at = s.now()
	}
	row := deliveryRow{
		TargetID:    d.TargetID,
		TargetName:  d.TargetName,
		Event:       d.Event,
		Repo:        clipRunes(d.Repo, 200),
		StatusCode:  d.StatusCode,
		OK:          d.OK,
		Error:       errMsg,
		DurationMS:  d.DurationMS,
		DeliveredAt: at,
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return Delivery{}, fmt.Errorf("record notification delivery: %w", err)
	}
	return deliveryOf(row), nil
}

// ListDeliveries returns the most recent delivery attempts, newest first.
func (s *Store) ListDeliveries(ctx context.Context, targetID uint, limit int) ([]Delivery, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := s.db.WithContext(ctx).Order("delivered_at DESC, id DESC").Limit(limit)
	if targetID > 0 {
		q = q.Where("target_id = ?", targetID)
	}
	var rows []deliveryRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list notification deliveries: %w", err)
	}
	out := make([]Delivery, 0, len(rows))
	for _, r := range rows {
		out = append(out, deliveryOf(r))
	}
	return out, nil
}
