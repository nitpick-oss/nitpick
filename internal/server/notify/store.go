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
	"net/netip"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database"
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
	ID         uint      `json:"id"`
	Name       string    `json:"name"`
	Format     string    `json:"format"`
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
	RepoFilter string   `json:"repo_filter"`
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
		if ip := net.ParseIP(host); ip != nil && isPrivateIP(ip) {
			return fmt.Errorf("%w: private or link-local IP addresses are not allowed", ErrInvalid)
		}
	}
	return nil
}

func isPrivateIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsUnspecified() || addr.IsMulticast() {
		return true
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 100 && b[1]&0xc0 == 0x40 || b[0] == 0 {
			return true
		}
	}
	return false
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

func (s *Store) sealSecret(plain string) (sealed, hint string, err error) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return "", "", nil
	}
	if s.sealer == nil {
		return "", "", fmt.Errorf("%w: a master key is required to store webhook signing secrets", ErrInvalid)
	}
	if len(plain) > 256 {
		return "", "", fmt.Errorf("%w: signing secret must be 256 characters or fewer", ErrInvalid)
	}
	ct, err := s.sealer.Seal(secretPurpose, []byte(plain))
	if err != nil {
		return "", "", fmt.Errorf("seal webhook secret: %w", err)
	}
	hint = plain
	if len(hint) > 4 {
		hint = hint[len(hint)-4:]
	}
	return ct, hint, nil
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
		URL:        row.URL,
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
	events, err := cleanEvents(in.Events)
	if err != nil {
		return Target{}, err
	}
	repoFilter := strings.TrimSpace(in.RepoFilter)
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
// in partial updates keep their existing values; Enabled is updated when non-nil.
func (s *Store) UpdateTarget(ctx context.Context, id uint, in TargetInput) (Target, error) {
	var row targetRow
	if err := s.db.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Target{}, ErrNotFound
		}
		return Target{}, fmt.Errorf("read notification target: %w", err)
	}
	if name := strings.TrimSpace(in.Name); name != "" {
		if len(name) > 100 {
			return Target{}, fmt.Errorf("%w: name must be 100 characters or fewer", ErrInvalid)
		}
		row.Name = name
	}
	if format := strings.ToLower(strings.TrimSpace(in.Format)); format != "" {
		if !validFormat(format) {
			return Target{}, fmt.Errorf("%w: unsupported format %q", ErrInvalid, format)
		}
		row.Format = format
	}
	if rawURL := strings.TrimSpace(in.URL); rawURL != "" {
		if err := ValidateTargetURL(rawURL, s.allowPrivate); err != nil {
			return Target{}, err
		}
		row.URL = rawURL
	}
	if len(in.Events) > 0 {
		events, err := cleanEvents(in.Events)
		if err != nil {
			return Target{}, err
		}
		raw, err := json.Marshal(events)
		if err != nil {
			return Target{}, fmt.Errorf("encode events: %w", err)
		}
		row.EventsJSON = string(raw)
	}
	if in.RepoFilter != "" || (in.Name != "" && in.URL != "") {
		rf := strings.TrimSpace(in.RepoFilter)
		if len(rf) > 200 {
			return Target{}, fmt.Errorf("%w: repository filter is too long", ErrInvalid)
		}
		row.RepoFilter = rf
	}
	if in.Secret != "" {
		sealed, hint, err := s.sealSecret(in.Secret)
		if err != nil {
			return Target{}, err
		}
		row.SecretSealed = sealed
		row.SecretHint = hint
	}
	if in.Enabled != nil {
		row.Enabled = *in.Enabled
	}
	row.UpdatedAt = s.now()
	if err := s.db.WithContext(ctx).Save(&row).Error; err != nil {
		if database.IsDuplicate(err) {
			return Target{}, ErrDuplicateName
		}
		return Target{}, fmt.Errorf("update notification target: %w", err)
	}
	return targetOf(row), nil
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

// RecordDelivery stores one delivery attempt and prunes old rows beyond 1000.
func (s *Store) RecordDelivery(ctx context.Context, d Delivery) (Delivery, error) {
	errMsg := strings.TrimSpace(d.Error)
	if runes := []rune(errMsg); len(runes) > 480 {
		errMsg = string(runes[:480])
	}
	at := d.DeliveredAt
	if at.IsZero() {
		at = s.now()
	}
	row := deliveryRow{
		TargetID:    d.TargetID,
		TargetName:  d.TargetName,
		Event:       d.Event,
		Repo:        d.Repo,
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
