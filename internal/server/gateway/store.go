// Package gateway is the part of nitpick-server that lets a locally run nitpick send its
// model requests through the server. Administrators register providers here, with their API
// keys sealed in the database, and say which models may be called and what each costs.
//
// This file is the record of those things. The calls themselves, and the spend caps that
// bound them, are built on it and live beside it.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
)

// providerRow is one upstream an administrator registered. The key is sealed; the hint is
// the last four characters of it, kept so a person can tell two keys apart, and only for a
// key long enough that four characters are a small part of it.
type providerRow struct {
	ID           uint      `gorm:"primaryKey;autoIncrement"`
	Name         string    `gorm:"size:64;not null;uniqueIndex:idx_gateway_provider_name"`
	Kind         string    `gorm:"size:32;not null"`
	BaseURL      string    `gorm:"size:300;not null"`
	SealedKey    string    `gorm:"size:1024;not null"`
	KeyHint      string    `gorm:"size:8;not null"`
	Enabled      bool      `gorm:"not null"`
	AllowPrivate bool      `gorm:"not null"`
	CreatedBy    string    `gorm:"size:200"`
	CreatedAt    time.Time `gorm:"precision:6;not null"`
	UpdatedAt    time.Time `gorm:"precision:6;not null"`

	// The columns below were added after the table first shipped. AllowAllModels carries a default
	// so that adding the column to a table that has rows is not refused for want of a value; the
	// price columns are null on every provider that has none, which is the same as not set.
	AllowAllModels    bool     `gorm:"not null;default:false"`
	DefaultInput      *float64 `gorm:"type:double precision"`
	DefaultOutput     *float64 `gorm:"type:double precision"`
	DefaultCacheRead  *float64 `gorm:"type:double precision"`
	DefaultCacheWrite *float64 `gorm:"type:double precision"`
	CeilingInput      *float64 `gorm:"type:double precision"`
	CeilingOutput     *float64 `gorm:"type:double precision"`
	CeilingCacheRead  *float64 `gorm:"type:double precision"`
	CeilingCacheWrite *float64 `gorm:"type:double precision"`
}

func (providerRow) TableName() string { return "gateway_providers" }

// modelRow is one model callers may ask for. The alias is the name callers use. It is kept
// lower-case because MySQL compares strings without regard to case and Postgres does not,
// and two aliases that differ only in case must not be allowed on one and refused on the other.
type modelRow struct {
	ID              uint      `gorm:"primaryKey;autoIncrement"`
	ProviderID      uint      `gorm:"not null;index:idx_gateway_model_provider"`
	Alias           string    `gorm:"size:200;not null;uniqueIndex:idx_gateway_model_alias"`
	UpstreamModel   string    `gorm:"size:200;not null"`
	Enabled         bool      `gorm:"not null"`
	PriceInput      *float64  `gorm:"type:double precision"`
	PriceOutput     *float64  `gorm:"type:double precision"`
	PriceCacheRead  *float64  `gorm:"type:double precision"`
	PriceCacheWrite *float64  `gorm:"type:double precision"`
	MaxOutputTokens *int      `gorm:""`
	CreatedBy       string    `gorm:"size:200"`
	CreatedAt       time.Time `gorm:"precision:6;not null"`
	UpdatedAt       time.Time `gorm:"precision:6;not null"`
}

func (modelRow) TableName() string { return "gateway_models" }

// Unreadable lists the providers whose key is sealed under a master key this server was not
// given. Each would fail every call it served, so start-up refuses rather than discover it per request.
func (s *Store) Unreadable(ctx context.Context) ([]string, error) {
	ps, err := s.Providers(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ps {
		if p.KeySet && !s.sealer.Knows(p.SealedUnder) {
			out = append(out, fmt.Sprintf("%s (sealed under key %s)", p.Name, p.SealedUnder))
		}
	}
	return out, nil
}

// Models are the tables the gateway keeps, for the migration.
func Models() []any {
	return []any{&providerRow{}, &modelRow{}, &budgetRow{}, &raiseRow{}, &requestRow{}, &personRow{}, &holdRow{}, &ledgerRow{}}
}

// Errors a caller tells apart. ErrInvalid carries a message that is safe to show: it
// describes the input and never repeats a key.
var (
	ErrInvalid  = errors.New("invalid")
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("already exists")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Store keeps providers and models.
type Store struct {
	db     *database.DB
	sealer *seal.Sealer
	audit  server.Auditor
	// listing keeps the prices providers state in their own list of models, for pass-through calls.
	listing *listingPrices
	// OnError is told of a failure that is reported and not returned.
	OnError func(op string, err error)
}

// NewStore returns a store over db. The tables must have been migrated with Models. audit
// receives an event for each change, and none of them carries a key.
func NewStore(db *database.DB, sealer *seal.Sealer, audit server.Auditor) (*Store, error) {
	if db == nil || sealer == nil {
		return nil, errors.New("the gateway store needs a database and a sealer")
	}
	s := &Store{db: db, sealer: sealer, audit: audit, listing: newListingPrices()}
	s.listing.fetch = s.fetchListing
	s.listing.warn = s.fail
	return s, nil
}

// fetchListing asks a provider for its models with the key its row carries, so it reads nothing from
// the database and cannot run inside a transaction.
func (s *Store) fetchListing(ctx context.Context, p providerRow) ([]Listed, string) {
	key, err := s.openKey(p.Name, p.SealedKey)
	if err != nil {
		return nil, "the provider's key could not be opened"
	}
	return askForModels(ctx, p.BaseURL, key, p.AllowPrivate)
}

func (s *Store) fail(op string, err error) {
	if s.OnError != nil {
		s.OnError(op, err)
	}
}

func (s *Store) event(ctx context.Context, by, action, target, outcome, detail string) {
	if s.audit == nil {
		return
	}
	s.audit.Record(ctx, server.AuditEvent{Actor: by, Action: action, Target: target, Outcome: outcome, Detail: detail})
}

func (s *Store) record(ctx context.Context, by, action, target, detail string) {
	s.event(ctx, by, action, target, "ok", detail)
}

// deny records a change that was refused. The detail is the refusal, which describes the input
// and never repeats it, so it is safe in the trail.
func (s *Store) deny(ctx context.Context, by, action, target string, err error) {
	s.event(ctx, by, action, target, "denied", err.Error())
}

// Health reports whether the tables can be read. It does not open the stored keys: one provider
// whose key is damaged must not take the whole server out of rotation, and start-up already
// refuses a key that no configured master key can open (see Unreadable).
func (s *Store) Health(ctx context.Context) error {
	var n int64
	if err := s.db.WithContext(ctx).Model(&providerRow{}).Count(&n).Error; err != nil {
		return fmt.Errorf("read the providers: %w", err)
	}
	return nil
}

var (
	nameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	aliasRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/@+-]{0,199}$`)
)

func providerPurpose(name string) string { return "gateway.provider:" + name }

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// checkKey refuses a value that cannot be an API key. The messages describe the problem and
// never repeat what was given.
func checkKey(key string) error {
	switch {
	case len(key) < 8 || len(key) > 2048:
		return invalid("the API key must be 8 to 2048 characters")
	case strings.HasPrefix(strings.ToLower(key), "bearer "):
		return invalid("give the key itself, without the word Bearer")
	}
	for _, r := range key {
		if r > unicode.MaxASCII || unicode.IsSpace(r) || unicode.IsControl(r) {
			return invalid("the API key must be printable characters with no spaces")
		}
	}
	return nil
}

func hintOf(key string) string {
	if len(key) < 16 {
		return ""
	}
	return key[len(key)-4:]
}

// NewProvider is what an administrator gives to register a provider.
type NewProvider struct {
	Name         string
	Kind         Kind
	BaseURL      string
	APIKey       string
	AllowPrivate bool
	// AllowAllModels lets a caller name any model of this provider as provider/model or provider:model,
	// priced by the catalog, then the provider's own listing, then DefaultPrice, then CeilingPrice.
	AllowAllModels bool
	DefaultPrice   *Card
	CeilingPrice   *Card
}

// Provider is a registered provider as the admin API lists it. It never carries the key, the
// sealed value, or anything that could be turned back into either.
type Provider struct {
	ID           uint   `json:"id"`
	Name         string `json:"name"`
	Kind         Kind   `json:"kind"`
	BaseURL      string `json:"base_url"`
	Enabled      bool   `json:"enabled"`
	AllowPrivate bool   `json:"allow_private"`
	AllowAll     bool   `json:"allow_all_models"`
	DefaultPrice *Card  `json:"default_price"`
	CeilingPrice *Card  `json:"ceiling_price"`
	// PricesFromListing is true when the provider's kind states model prices in its list of models, so
	// a pass-through model the catalog lacks is priced from that list before the default and ceiling.
	PricesFromListing bool      `json:"prices_from_listing"`
	KeySet            bool      `json:"key_set"`
	KeyHint           string    `json:"key_hint"`
	SealedUnder       string    `json:"sealed_under"`
	NeedsRotation     bool      `json:"needs_rotation"`
	Models            int       `json:"models"`
	CreatedBy         string    `json:"created_by"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func (s *Store) providerOf(r providerRow, models int) Provider {
	p := Provider{ID: r.ID, Name: r.Name, Kind: Kind(r.Kind), BaseURL: r.BaseURL, Enabled: r.Enabled, AllowPrivate: r.AllowPrivate,
		AllowAll: r.AllowAllModels, DefaultPrice: cardFromColumns(r.DefaultInput, r.DefaultOutput, r.DefaultCacheRead, r.DefaultCacheWrite),
		CeilingPrice:      cardFromColumns(r.CeilingInput, r.CeilingOutput, r.CeilingCacheRead, r.CeilingCacheWrite),
		PricesFromListing: ReportsPrices(Kind(r.Kind)),
		KeySet:            r.SealedKey != "", KeyHint: r.KeyHint, Models: models, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if r.SealedKey != "" {
		if id, err := seal.KeyID(r.SealedKey); err == nil {
			p.SealedUnder = id
			p.NeedsRotation = id != s.sealer.CurrentID()
		}
	}
	return p
}

// checkProvider validates a provider's name, kind and base URL together, and returns the base
// URL as it is stored.
func checkProvider(name string, kind Kind, baseURL string, allowPrivate bool) (string, error) {
	switch {
	case !nameRE.MatchString(name):
		return "", invalid("the name must be lower-case letters, digits and hyphens, and start with a letter or digit, up to 63 characters")
	case !ValidKind(kind):
		return "", invalid("the kind must be one of %v", Kinds())
	}
	url, err := ValidateBaseURL(baseURL, allowPrivate)
	if err != nil {
		return "", invalid("%s", err)
	}
	return url, nil
}

// checkKeyRule asks whether a provider has the key it needs. A key is required unless the
// provider is private, where a local model server commonly has none. newKey is what a request
// supplies and stored says whether one is already sealed, so a change that leaves the key alone
// is judged by the key that is there.
func checkKeyRule(newKey string, stored, allowPrivate bool) error {
	if newKey != "" {
		return checkKey(newKey)
	}
	if !stored && !allowPrivate {
		return invalid("an API key is required unless the provider is marked private")
	}
	return nil
}

// CreateProvider registers a provider and seals its key. The key is not returned and cannot
// be read back by anyone: replacing it is the only way to change it.
func (s *Store) CreateProvider(ctx context.Context, in NewProvider, by string) (Provider, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.APIKey = strings.TrimSpace(in.APIKey)
	baseURL, err := checkProvider(in.Name, in.Kind, in.BaseURL, in.AllowPrivate)
	if err != nil {
		return Provider{}, err
	}
	if err := checkKeyRule(in.APIKey, false, in.AllowPrivate); err != nil {
		return Provider{}, err
	}
	now := time.Now().UTC()
	row := providerRow{Name: in.Name, Kind: string(in.Kind), BaseURL: baseURL, Enabled: true, AllowPrivate: in.AllowPrivate,
		AllowAllModels: in.AllowAllModels, CreatedBy: clip(by, 200), CreatedAt: now, UpdatedAt: now}
	if err := checkFallbackCards(in.DefaultPrice, in.CeilingPrice); err != nil {
		return Provider{}, err
	}
	row.DefaultInput, row.DefaultOutput, row.DefaultCacheRead, row.DefaultCacheWrite = priceColumns(in.DefaultPrice)
	row.CeilingInput, row.CeilingOutput, row.CeilingCacheRead, row.CeilingCacheWrite = priceColumns(in.CeilingPrice)
	if in.APIKey != "" {
		if row.SealedKey, err = s.sealer.Seal(providerPurpose(in.Name), []byte(in.APIKey)); err != nil {
			return Provider{}, fmt.Errorf("seal the key: %w", err)
		}
		row.KeyHint = hintOf(in.APIKey)
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		if database.IsDuplicate(err) {
			return Provider{}, fmt.Errorf("%w: a provider named %q", ErrConflict, in.Name)
		}
		return Provider{}, fmt.Errorf("write the provider: %w", err)
	}
	s.record(ctx, by, "gateway.provider.create", in.Name, "kind="+string(in.Kind))
	return s.providerOf(row, 0), nil
}

// Providers lists every provider, oldest first, with how many models each has.
func (s *Store) Providers(ctx context.Context) ([]Provider, error) {
	var rows []providerRow
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the providers: %w", err)
	}
	var counts []struct {
		ProviderID uint
		N          int
	}
	if err := s.db.WithContext(ctx).Model(&modelRow{}).Select("provider_id, count(*) as n").Group("provider_id").Scan(&counts).Error; err != nil {
		return nil, fmt.Errorf("count the models: %w", err)
	}
	per := map[uint]int{}
	for _, c := range counts {
		per[c.ProviderID] = c.N
	}
	out := make([]Provider, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.providerOf(r, per[r.ID]))
	}
	return out, nil
}

// ProviderPatch changes a provider. A nil field is left alone.
type ProviderPatch struct {
	Enabled      *bool
	BaseURL      *string
	AllowPrivate *bool
	APIKey       *string
	// AllowAllModels turns pass-through on or off. The two prices are replaced when a card is
	// given and removed when the matching Clear flag is set.
	AllowAllModels    *bool
	DefaultPrice      *Card
	ClearDefaultPrice bool
	CeilingPrice      *Card
	ClearCeilingPrice bool
}

// UpdateProvider changes a provider and returns it. The fields are checked together as they
// would be after the change, so marking a provider not private is refused while its base URL
// is still a private one. The row is locked for the length of the change, because the whole
// row is written back: without it a change made beside this one would be undone.
//
// A stored key goes only where it was stored to go. Nobody can read it back, so a change of
// address that kept it would let an administrator, or whoever holds their session, have it
// sent to a host of their own.
func (s *Store) UpdateProvider(ctx context.Context, id uint, p ProviderPatch, by string) (Provider, error) {
	var out Provider
	var changed []string
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		changed = changed[:0]
		var row providerRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read the provider: %w", err)
		}
		if p.Enabled != nil && *p.Enabled != row.Enabled {
			row.Enabled = *p.Enabled
			changed = append(changed, fmt.Sprintf("enabled=%t", row.Enabled))
		}
		if p.AllowPrivate != nil && *p.AllowPrivate != row.AllowPrivate {
			row.AllowPrivate = *p.AllowPrivate
			changed = append(changed, fmt.Sprintf("allow_private=%t", row.AllowPrivate))
		}
		if p.AllowAllModels != nil && *p.AllowAllModels != row.AllowAllModels {
			row.AllowAllModels = *p.AllowAllModels
			changed = append(changed, fmt.Sprintf("allow_all_models=%t", row.AllowAllModels))
		}
		if err := checkFallbackCards(p.DefaultPrice, p.CeilingPrice); err != nil {
			return err
		}
		if p.ClearDefaultPrice || p.DefaultPrice != nil {
			row.DefaultInput, row.DefaultOutput, row.DefaultCacheRead, row.DefaultCacheWrite = priceColumns(p.DefaultPrice)
			changed = append(changed, "default_price")
		}
		if p.ClearCeilingPrice || p.CeilingPrice != nil {
			row.CeilingInput, row.CeilingOutput, row.CeilingCacheRead, row.CeilingCacheWrite = priceColumns(p.CeilingPrice)
			changed = append(changed, "ceiling_price")
		}
		oldURL := row.BaseURL
		if p.BaseURL != nil {
			row.BaseURL = *p.BaseURL
		}
		key := ""
		if p.APIKey != nil {
			key = strings.TrimSpace(*p.APIKey)
		}
		baseURL, err := checkProvider(row.Name, Kind(row.Kind), row.BaseURL, row.AllowPrivate)
		if err != nil {
			return err
		}
		if key == "" && row.SealedKey != "" && !sameOrigin(oldURL, baseURL) {
			if p.APIKey == nil || !row.AllowPrivate {
				return invalid("the stored API key belongs to the old address: give the key for the new one in the same change")
			}
			row.SealedKey, row.KeyHint = "", ""
			changed = append(changed, "key cleared")
		}
		if err := checkKeyRule(key, row.SealedKey != "", row.AllowPrivate); err != nil {
			return err
		}
		if baseURL != oldURL {
			changed = append(changed, "base_url")
		}
		row.BaseURL = baseURL
		if key != "" {
			sealed, err := s.sealer.Seal(providerPurpose(row.Name), []byte(key))
			if err != nil {
				return fmt.Errorf("seal the key: %w", err)
			}
			row.SealedKey, row.KeyHint = sealed, hintOf(key)
			changed = append(changed, "key")
		}
		row.UpdatedAt = time.Now().UTC()
		if err := tx.Save(&row).Error; err != nil {
			return fmt.Errorf("write the provider: %w", err)
		}
		var n int64
		if err := tx.Model(&modelRow{}).Where("provider_id = ?", id).Count(&n).Error; err != nil {
			return fmt.Errorf("count the models: %w", err)
		}
		out = s.providerOf(row, int(n))
		return nil
	})
	if err != nil {
		return Provider{}, err
	}
	for _, c := range changed {
		if c == "key" || c == "base_url" || strings.HasPrefix(c, "allow_private") {
			s.listing.invalidate(id)
			break
		}
	}
	if len(changed) > 0 {
		s.record(ctx, by, "gateway.provider.update", out.Name, strings.Join(changed, ","))
	}
	return out, nil
}

// DeleteProvider removes a provider and its models. Spend already recorded against them
// is kept by name, not by id, so it outlives them.
func (s *Store) DeleteProvider(ctx context.Context, id uint, by string) error {
	var name string
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var row providerRow
		if err := tx.First(&row, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read the provider: %w", err)
		}
		name = row.Name
		if err := tx.Delete(&modelRow{}, "provider_id = ?", id).Error; err != nil {
			return fmt.Errorf("delete the models: %w", err)
		}
		return tx.Delete(&providerRow{}, "id = ?", id).Error
	})
	if err != nil {
		return err
	}
	s.listing.invalidate(id)
	s.record(ctx, by, "gateway.provider.delete", name, "")
	return nil
}

// openKey returns a provider's API key in the clear. It is for the code that makes the upstream
// request and holds the key for the length of that call: nothing that answers an administrator
// calls it. It takes the sealed key and not a provider's id, so the key is always the one read
// in the same row as the address it is about to be sent to. A provider with no key, such as a
// local model server, returns "".
func (s *Store) openKey(provider, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	plain, err := s.sealer.Open(providerPurpose(provider), sealed)
	if err != nil {
		return "", fmt.Errorf("open the key of provider %s: %w", provider, err)
	}
	return string(plain), nil
}

// RotateKeys reseals every key under the current master key, in one transaction, so a key that
// cannot be opened leaves every row as it was. The rows are locked, so a key replaced while this
// runs is not put back to the one it replaced. It reports how many it moved and is harmless to
// run again.
func (s *Store) RotateKeys(ctx context.Context, by string) (int, error) {
	moved := 0
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		moved = 0
		var rows []providerRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("id").Find(&rows).Error; err != nil {
			return fmt.Errorf("read the providers: %w", err)
		}
		for _, r := range rows {
			if r.SealedKey == "" {
				continue
			}
			need, err := s.sealer.NeedsRotation(r.SealedKey)
			if err != nil {
				return fmt.Errorf("provider %s: %w", r.Name, err)
			}
			if !need {
				continue
			}
			sealed, err := s.sealer.Reseal(providerPurpose(r.Name), r.SealedKey)
			if err != nil {
				return fmt.Errorf("provider %s: %w", r.Name, err)
			}
			if err := tx.Model(&providerRow{}).Where("id = ?", r.ID).Update("sealed_key", sealed).Error; err != nil {
				return fmt.Errorf("write provider %s: %w", r.Name, err)
			}
			moved++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.record(ctx, by, "gateway.key.rotate", s.sealer.CurrentID(), fmt.Sprintf("%d keys", moved))
	return moved, nil
}

// NewModel is what an administrator gives to allow a model.
type NewModel struct {
	ProviderID      uint
	Alias           string
	UpstreamModel   string
	Enabled         bool
	Price           *Card
	MaxOutputTokens *int
}

// ModelInfo is a model as the admin API lists it, with the price it would be held to and the
// SDK's own price beside it, so an administrator can see what they are overriding.
type ModelInfo struct {
	ID              uint      `json:"id"`
	ProviderID      uint      `json:"provider_id"`
	Provider        string    `json:"provider"`
	Kind            Kind      `json:"kind"`
	Alias           string    `json:"alias"`
	UpstreamModel   string    `json:"upstream_model"`
	Enabled         bool      `json:"enabled"`
	ProviderEnabled bool      `json:"provider_enabled"`
	Price           *Card     `json:"price"`
	Catalog         *Card     `json:"catalog"`
	Effective       Effective `json:"effective"`
	MaxOutputTokens *int      `json:"max_output_tokens"`
	Callable        bool      `json:"callable"`
	CreatedBy       string    `json:"created_by"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func adminCard(r modelRow) *Card {
	return cardFromColumns(r.PriceInput, r.PriceOutput, r.PriceCacheRead, r.PriceCacheWrite)
}

// cardFromColumns is the card four nullable price columns hold, or nil when the pair a price
// needs is not both there.
func cardFromColumns(in, out, cacheRead, cacheWrite *float64) *Card {
	if in == nil || out == nil {
		return nil
	}
	c := Card{Input: *in, Output: *out}
	if cacheRead != nil {
		c.CacheRead = *cacheRead
	}
	if cacheWrite != nil {
		c.CacheWrite = *cacheWrite
	}
	return &c
}

// checkFallbackCards refuses a provider's default or ceiling price that cannot be a price.
func checkFallbackCards(cards ...*Card) error {
	for _, c := range cards {
		if c == nil {
			continue
		}
		if err := c.Check(); err != nil {
			return invalid("%s", err)
		}
	}
	return nil
}

func modelInfo(r modelRow, p providerRow) ModelInfo {
	admin := adminCard(r)
	eff := ResolvePrice(Kind(p.Kind), r.UpstreamModel, admin)
	info := ModelInfo{ID: r.ID, ProviderID: r.ProviderID, Provider: p.Name, Kind: Kind(p.Kind), Alias: r.Alias, UpstreamModel: r.UpstreamModel,
		Enabled: r.Enabled, ProviderEnabled: p.Enabled, Price: admin, Effective: eff, MaxOutputTokens: r.MaxOutputTokens,
		Callable: r.Enabled && p.Enabled && eff.Card != nil, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if c, ok := Catalog(Kind(p.Kind), r.UpstreamModel); ok {
		info.Catalog = &c
	}
	return info
}

func checkModel(alias, upstream string, max *int) error {
	switch {
	case upstream == "" || len(upstream) > 200 || strings.ContainsFunc(upstream, unicode.IsControl):
		return invalid("the upstream model must be 1 to 200 printable characters")
	case !aliasRE.MatchString(alias):
		return invalid("the alias must be lower-case letters, digits and . _ : / @ + -, up to 200 characters")
	case max != nil && (*max < 1 || *max > 10_000_000):
		return invalid("max_output_tokens must be from 1 to 10000000")
	}
	return nil
}

func priceColumns(c *Card) (in, out, cr, cw *float64) {
	if c == nil {
		return nil, nil, nil, nil
	}
	i, o, r, w := c.Input, c.Output, c.CacheRead, c.CacheWrite
	return &i, &o, &r, &w
}

// CreateModel allows a model. With no alias the alias is "kind:upstream", lower-cased, which is
// what the command line asks for by default.
func (s *Store) CreateModel(ctx context.Context, in NewModel, by string) (ModelInfo, error) {
	in.UpstreamModel = strings.TrimSpace(in.UpstreamModel)
	if in.Price != nil {
		if err := in.Price.Check(); err != nil {
			return ModelInfo{}, invalid("%s", err)
		}
	}
	var out ModelInfo
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var p providerRow
		if err := tx.First(&p, "id = ?", in.ProviderID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return invalid("there is no provider %d", in.ProviderID)
			}
			return fmt.Errorf("read the provider: %w", err)
		}
		alias := strings.ToLower(strings.TrimSpace(in.Alias))
		if alias == "" {
			alias = strings.ToLower(p.Kind + ":" + in.UpstreamModel)
		}
		if err := checkModel(alias, in.UpstreamModel, in.MaxOutputTokens); err != nil {
			return err
		}
		now := time.Now().UTC()
		row := modelRow{ProviderID: p.ID, Alias: alias, UpstreamModel: in.UpstreamModel, Enabled: in.Enabled, MaxOutputTokens: in.MaxOutputTokens,
			CreatedBy: clip(by, 200), CreatedAt: now, UpdatedAt: now}
		row.PriceInput, row.PriceOutput, row.PriceCacheRead, row.PriceCacheWrite = priceColumns(in.Price)
		if err := tx.Create(&row).Error; err != nil {
			if database.IsDuplicate(err) {
				return fmt.Errorf("%w: a model with the alias %q", ErrConflict, alias)
			}
			return fmt.Errorf("write the model: %w", err)
		}
		out = modelInfo(row, p)
		return nil
	})
	if err != nil {
		return ModelInfo{}, err
	}
	s.record(ctx, by, "gateway.model.create", out.Alias, "price="+out.Effective.Source)
	return out, nil
}

// Models lists every model with its provider and effective price, by alias.
func (s *Store) Models(ctx context.Context) ([]ModelInfo, error) {
	var rows []modelRow
	if err := s.db.WithContext(ctx).Order("alias").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the models: %w", err)
	}
	var provs []providerRow
	if err := s.db.WithContext(ctx).Find(&provs).Error; err != nil {
		return nil, fmt.Errorf("read the providers: %w", err)
	}
	byID := map[uint]providerRow{}
	for _, p := range provs {
		byID[p.ID] = p
	}
	out := make([]ModelInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, modelInfo(r, byID[r.ProviderID]))
	}
	return out, nil
}

// ModelPatch changes a model. A nil field is left alone; ClearPrice and ClearMaxOutput remove
// what is set, since a nil pointer cannot say "none".
type ModelPatch struct {
	Enabled         *bool
	UpstreamModel   *string
	Price           *Card
	ClearPrice      bool
	MaxOutputTokens *int
	ClearMaxOutput  bool
}

// UpdateModel changes a model and returns it. Setting a price and clearing it in one request
// is refused: it has no meaning.
func (s *Store) UpdateModel(ctx context.Context, id uint, p ModelPatch, by string) (ModelInfo, error) {
	if p.Price != nil && p.ClearPrice {
		return ModelInfo{}, invalid("give a price or clear it, not both")
	}
	if p.MaxOutputTokens != nil && p.ClearMaxOutput {
		return ModelInfo{}, invalid("give max_output_tokens or clear it, not both")
	}
	if p.Price != nil {
		if err := p.Price.Check(); err != nil {
			return ModelInfo{}, invalid("%s", err)
		}
	}
	var out ModelInfo
	var changed []string
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		changed = changed[:0]
		var row modelRow
		if err := tx.First(&row, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read the model: %w", err)
		}
		var prov providerRow
		if err := tx.First(&prov, "id = ?", row.ProviderID).Error; err != nil {
			return fmt.Errorf("read the provider: %w", err)
		}
		if p.Enabled != nil && *p.Enabled != row.Enabled {
			row.Enabled = *p.Enabled
			changed = append(changed, fmt.Sprintf("enabled=%t", row.Enabled))
		}
		if p.UpstreamModel != nil {
			row.UpstreamModel = strings.TrimSpace(*p.UpstreamModel)
			changed = append(changed, "upstream_model")
		}
		switch {
		case p.Price != nil:
			row.PriceInput, row.PriceOutput, row.PriceCacheRead, row.PriceCacheWrite = priceColumns(p.Price)
			changed = append(changed, "price")
		case p.ClearPrice:
			row.PriceInput, row.PriceOutput, row.PriceCacheRead, row.PriceCacheWrite = nil, nil, nil, nil
			changed = append(changed, "price cleared")
		}
		switch {
		case p.MaxOutputTokens != nil:
			row.MaxOutputTokens = p.MaxOutputTokens
			changed = append(changed, "max_output_tokens")
		case p.ClearMaxOutput:
			row.MaxOutputTokens = nil
			changed = append(changed, "max_output_tokens cleared")
		}
		if err := checkModel(row.Alias, row.UpstreamModel, row.MaxOutputTokens); err != nil {
			return err
		}
		row.UpdatedAt = time.Now().UTC()
		if err := tx.Save(&row).Error; err != nil {
			return fmt.Errorf("write the model: %w", err)
		}
		out = modelInfo(row, prov)
		return nil
	})
	if err != nil {
		return ModelInfo{}, err
	}
	if len(changed) > 0 {
		s.record(ctx, by, "gateway.model.update", out.Alias, strings.Join(changed, ","))
	}
	return out, nil
}

// DeleteModel removes a model.
func (s *Store) DeleteModel(ctx context.Context, id uint, by string) error {
	var alias string
	err := s.db.Transact(ctx, func(tx *gorm.DB) error {
		var row modelRow
		if err := tx.First(&row, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("read the model: %w", err)
		}
		alias = row.Alias
		return tx.Delete(&modelRow{}, "id = ?", id).Error
	})
	if err != nil {
		return err
	}
	s.record(ctx, by, "gateway.model.delete", alias, "")
	return nil
}
