package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"gorm.io/gorm"
)

// Route is what the gateway needs to make one call: which upstream, what to call the model
// there, and what it costs. The key is carried sealed, as it was stored beside BaseURL, and
// opened only when the call is made. A key read again by then could be one an administrator
// has since given for another address.
type Route struct {
	ProviderID      uint
	Provider        string
	Kind            Kind
	BaseURL         string
	AllowPrivate    bool
	UpstreamModel   string
	Alias           string
	Price           Card
	PriceSource     string
	MaxOutputTokens int
	sealedKey       string
}

// Reasons a model cannot be called. Each is a different answer to the caller, so none is
// folded into another.
var (
	ErrNoSuchModel      = errors.New("there is no such model")
	ErrModelOff         = errors.New("that model is turned off")
	ErrUnpriced         = errors.New("that model has no price, so a spend cap cannot count it")
	ErrModelName        = errors.New("that model name cannot be passed through")
	ErrKeyUnreadable    = errors.New("the provider's key could not be opened")
	ErrNoKeyForProvider = errors.New("the provider has no key")
)

// Resolve finds the route for a model alias. A model that is off, whose provider is off, or that
// has no price is refused with the reason, so that a caller can tell a typing mistake from an
// administrator's decision.
func (s *Store) Resolve(ctx context.Context, alias string) (Route, error) {
	asked := strings.TrimSpace(alias)
	alias = strings.ToLower(asked)
	var m modelRow
	if err := s.db.WithContext(ctx).Where("alias = ?", alias).Take(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return s.resolvePassThrough(ctx, asked)
		}
		return Route{}, fmt.Errorf("read the model: %w", err)
	}
	var p providerRow
	if err := s.db.WithContext(ctx).Where("id = ?", m.ProviderID).Take(&p).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Route{}, ErrNoSuchModel
		}
		return Route{}, fmt.Errorf("read the provider: %w", err)
	}
	if !m.Enabled || !p.Enabled {
		return Route{}, ErrModelOff
	}
	eff := ResolvePrice(Kind(p.Kind), m.UpstreamModel, adminCard(m))
	if eff.Card == nil {
		return Route{}, ErrUnpriced
	}
	r := Route{ProviderID: p.ID, Provider: p.Name, Kind: Kind(p.Kind), BaseURL: p.BaseURL, AllowPrivate: p.AllowPrivate,
		UpstreamModel: m.UpstreamModel, Alias: m.Alias, Price: *eff.Card, PriceSource: eff.Source, sealedKey: p.SealedKey}
	if m.MaxOutputTokens != nil {
		r.MaxOutputTokens = *m.MaxOutputTokens
	}
	return r, nil
}

// resolvePassThrough routes a name no alias row defines to the provider its prefix names, when that
// provider allows all models. The name after the first colon or slash goes upstream as the caller wrote it,
// because an upstream may be case-sensitive where aliases are not. The prefix is the only way to pick
// the provider: guessing from the bare name could send a caller's prompt to a provider they never
// meant, so a name with no matching prefix stays an unknown model.
func (s *Store) resolvePassThrough(ctx context.Context, asked string) (Route, error) {
	// The prefix ends at the first colon or slash: the nitpick CLI writes provider:model, an API caller
	// may write provider/model, and either way the rest, which may hold more of both, goes upstream.
	cut := strings.IndexAny(asked, ":/")
	if cut < 0 {
		return Route{}, ErrNoSuchModel
	}
	name, upstream := asked[:cut], asked[cut+1:]
	if upstream == "" || len(upstream) > 200 || strings.ContainsFunc(upstream, unicode.IsControl) {
		return Route{}, ErrNoSuchModel
	}
	var p providerRow
	if err := s.db.WithContext(ctx).Where("name = ? AND allow_all_models = ?", strings.ToLower(name), true).Take(&p).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Route{}, ErrNoSuchModel
		}
		return Route{}, fmt.Errorf("read the provider: %w", err)
	}
	if !p.Enabled {
		return Route{}, ErrModelOff
	}
	alias := strings.ToLower(asked)
	if err := checkPassThroughName(Kind(p.Kind), alias, upstream); err != nil {
		return Route{}, err
	}
	var listed *Card
	if _, inCatalog := Catalog(Kind(p.Kind), upstream); !inCatalog {
		// The read above is done and holds no transaction; a cache hit here does no network either.
		if c, ok := s.listing.price(ctx, p, upstream); ok {
			listed = &c
		}
	}
	eff := ResolvePassThroughPrice(Kind(p.Kind), upstream, listed,
		cardFromColumns(p.DefaultInput, p.DefaultOutput, p.DefaultCacheRead, p.DefaultCacheWrite),
		cardFromColumns(p.CeilingInput, p.CeilingOutput, p.CeilingCacheRead, p.CeilingCacheWrite))
	if eff.Card == nil {
		return Route{}, ErrUnpriced
	}
	return Route{ProviderID: p.ID, Provider: p.Name, Kind: Kind(p.Kind), BaseURL: p.BaseURL, AllowPrivate: p.AllowPrivate,
		UpstreamModel: upstream, Alias: alias, Price: *eff.Card, PriceSource: eff.Source, sealedKey: p.SealedKey}, nil
}

// maxLedgerModel is the width of the ledger's model column.
const maxLedgerModel = 200

// openRouterVariants are the model suffixes a pass-through name may carry to OpenRouter. Each is a
// model of its own with its own listed price. The others change what is charged for the model
// named before them: :online adds a search plugin billed per request, and :nitro, :floor and
// :exacto pick the endpoint, and so the rate.
var openRouterVariants = set("free", "extended")

// checkPassThroughName refuses a name that would be charged for more than the reservation can see, or
// that the ledger could not record. A call the ledger refuses has already been made and paid for.
func checkPassThroughName(kind Kind, alias, upstream string) error {
	if len(alias) > maxLedgerModel {
		return fmt.Errorf("%w: with its provider it is over %d characters", ErrModelName, maxLedgerModel)
	}
	if kind != KindOpenRouter {
		return nil
	}
	name := strings.ToLower(upstream)
	if strings.Contains(name, "@preset") {
		return fmt.Errorf("%w: a preset can turn on what a spend cap cannot see", ErrModelName)
	}
	for _, variant := range strings.Split(name, ":")[1:] {
		if !openRouterVariants[variant] {
			return fmt.Errorf("%w: the only suffixes sent on are: %s", ErrModelName, names(openRouterVariants))
		}
	}
	return nil
}

// PassThrough is a provider that takes any model name, shown in the model listing so a caller knows
// the prefix to write. The names it would take are not listed: they are not known.
type PassThrough struct {
	Provider string `json:"provider"`
	Prefix   string `json:"prefix"`
}

// PassThroughs lists the providers that are on and allow all models.
func (s *Store) PassThroughs(ctx context.Context) ([]PassThrough, error) {
	var rows []providerRow
	if err := s.db.WithContext(ctx).Where("allow_all_models = ? AND enabled = ?", true, true).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read the providers: %w", err)
	}
	out := make([]PassThrough, 0, len(rows))
	for _, r := range rows {
		out = append(out, PassThrough{Provider: r.Name, Prefix: r.Name + "/"})
	}
	return out, nil
}

// Callable is a model a caller may ask for, with the price it will be held to.
type Callable struct {
	Alias       string  `json:"alias"`
	Provider    string  `json:"provider"`
	PriceSource string  `json:"price_source"`
	InputUSD    float64 `json:"input_usd_per_million"`
	OutputUSD   float64 `json:"output_usd_per_million"`
}

// Callable lists the models that can be called now: on, with a provider that is on, and priced.
func (s *Store) Callable(ctx context.Context) ([]Callable, error) {
	all, err := s.Models(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Callable, 0, len(all))
	for _, m := range all {
		if !m.Callable || m.Effective.Card == nil {
			continue
		}
		out = append(out, Callable{Alias: m.Alias, Provider: m.Provider, PriceSource: m.Effective.Source,
			InputUSD: m.Effective.Card.Input, OutputUSD: m.Effective.Card.Output})
	}
	return out, nil
}

// Standing is where one person stands against each cap that applies to them.
type Standing struct {
	Scope     string    `json:"scope"`
	Window    Window    `json:"window"`
	LimitUSD  float64   `json:"limit_usd"`
	RaisedUSD float64   `json:"raised_usd"`
	SpentUSD  float64   `json:"spent_usd"`
	HeldUSD   float64   `json:"held_usd"`
	LeftUSD   float64   `json:"left_usd"`
	ResetsAt  time.Time `json:"resets_at"`
}

// Standings reports each cap that applies to a person: the server's, and their own or the default
// for each window. A person with no cap at all gets an empty list, which means no limit.
func (s *Store) Standings(ctx context.Context, subject string) ([]Standing, error) {
	return s.StandingsFor(ctx, Payer{Subject: subject})
}

// StandingsFor is Standings for a payer that may share its default budget.
func (s *Store) StandingsFor(ctx context.Context, payer Payer) ([]Standing, error) {
	if err := payer.valid(); err != nil {
		return nil, err
	}
	db := s.db.WithContext(ctx)
	var servers []budgetRow
	if err := db.Where("scope = ?", ScopeServer).Order("id").Find(&servers).Error; err != nil {
		return nil, fmt.Errorf("read the server budgets: %w", err)
	}
	applies, err := budgetsFor(db, servers, payer)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]Standing, 0, len(applies))
	for _, b := range applies {
		w := Window(b.Window)
		start, end, err := w.Bounds(now)
		if err != nil {
			return nil, err
		}
		scope, who := b.Scope, b.Subject
		if scope == ScopeDefault {
			scope, who = ScopePerson, payer.budgetSubject()
		}
		raised, err := sumRaises(db, scope, who, w, now)
		if err != nil {
			return nil, err
		}
		spent, held, err := sumSpend(db, scope, who, start, now)
		if err != nil {
			return nil, err
		}
		limit := Money(b.LimitMicro) + raised
		left := limit - spent - held
		if left < 0 {
			left = 0
		}
		out = append(out, Standing{Scope: scope, Window: w, LimitUSD: limit.Dollars(), RaisedUSD: raised.Dollars(),
			SpentUSD: spent.Dollars(), HeldUSD: held.Dollars(), LeftUSD: left.Dollars(), ResetsAt: end})
	}
	return out, nil
}

// upstreamClients are the two clients the gateway forwards calls with, built once and shared. A client
// per call would open a new connection and pay a new TLS handshake for every model call, and would leave
// each call's idle connections open until they time out. One per kind of provider keeps them in a pool.
var upstreamClients = [2]func() *http.Client{
	sync.OnceValue(func() *http.Client { return newUpstreamClient(false, callTimeout) }),
	sync.OnceValue(func() *http.Client { return newUpstreamClient(true, callTimeout) }),
}

// upstreamClient is the shared client for a provider that is, or is not, marked private.
func upstreamClient(allowPrivate bool) *http.Client {
	if allowPrivate {
		return upstreamClients[1]()
	}
	return upstreamClients[0]()
}

// newUpstreamClient makes the client a call is forwarded with. It never follows a redirect, because a
// redirect would carry the provider's key to a host the administrator did not choose, and it refuses to
// connect to a private address unless the provider is marked private, so a name that resolved to a public
// address when it was registered cannot later be turned on the network inside.
func newUpstreamClient(allowPrivate bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("the address %q is not host and port", address)
			}
			if ip := net.ParseIP(host); ip == nil || PrivateIP(ip) {
				return errors.New("the provider's name points at a private address, and the provider is not marked private")
			}
			return nil
		}
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
	}
	return &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
