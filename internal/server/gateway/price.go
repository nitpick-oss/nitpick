package gateway

import (
	"errors"
	"fmt"
	"math"
	"runtime/debug"

	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// Card is a model's price in US dollars per million tokens. It is the SDK's own shape,
// reduced to the four rates a cap needs.
type Card struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

// maxRate is the most a million tokens can cost before the figure is taken for a typing
// mistake, such as dollars per token entered where dollars per million were asked for in
// the other direction. The dearest model today is a small fraction of it.
const maxRate = 100_000.0

// Where a price came from, for the hub to show and for the ledger to keep.
const (
	SourceAdmin   = "admin"
	SourceCatalog = "catalog"
	SourceNone    = "none"

	// SourceProviderDefault and SourceCeiling price a pass-through call. The ledger column that
	// keeps the source is 16 characters wide, which "provider_default" fills exactly.
	SourceProviderDefault = "provider_default"
	SourceCeiling         = "ceiling"
	// SourceProviderListing is the price the provider states for the model in its own list of models.
	SourceProviderListing = "provider_listing"
	// SourceSDKEstimate is the SDK's best-effort price for a model it has no exact card for. It is
	// the last resort, used only when the administrator set neither a default nor a ceiling.
	SourceSDKEstimate = "sdk_estimate"
)

// Effective is the price a request is held to, and where it came from.
type Effective struct {
	Source string `json:"source"`
	Card   *Card  `json:"card"`
}

func cardOf(p llms.Pricing) Card {
	return Card{Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite}
}

// Catalog is the SDK's price for a model, and false when the SDK has none. A model the
// catalog lacks is unknown and not free: the SDK returns false for it rather than a zero,
// and so does this. A custom endpoint has no entry because the SDK keys its prices by provider
// name and has no provider called "custom"; a test holds that, so a future SDK that added one
// would fail it and not start pricing arbitrary endpoints from the catalog.
func Catalog(kind Kind, upstream string) (Card, bool) {
	p, ok := llms.ModelTokenPricing(llms.Provider(kind), upstream)
	if !ok {
		return Card{}, false
	}
	return cardOf(*p), true
}

// ResolvePrice picks the price for a model: the administrator's card when they set one, else
// the SDK's catalog, else the SDK's best-effort estimate, else none. A model with no price is not callable, because a dollar cap
// has nothing to count it with. The administrator's card wins over the catalog so that a
// negotiated rate, or a catalog entry that has moved, can be corrected without a release.
func ResolvePrice(kind Kind, upstream string, admin *Card) Effective {
	if admin != nil {
		c := *admin
		return Effective{Source: SourceAdmin, Card: &c}
	}
	if c, ok := Catalog(kind, upstream); ok {
		return Effective{Source: SourceCatalog, Card: &c}
	}
	if c, ok := EstimateFromSDK(kind, upstream); ok {
		return Effective{Source: SourceSDKEstimate, Card: &c}
	}
	return Effective{Source: SourceNone}
}

// ResolvePassThroughPrice prices a model nobody defined, so the administrator has not seen it. The
// first rule that has a price wins: the catalog for that kind and model, the price the provider lists
// for that model, the provider's default price, then its ceiling, a deliberately high fixed rate that
// over-counts so that a cap holds. Last, when the administrator set neither, the SDK's best-effort
// price (a normalized name, or the same model under another provider at the highest rate). With none
// of them there is no price, and the caller refuses the call and does not skip the cap. listed is nil
// when the provider states no usable price for the model.
func ResolvePassThroughPrice(kind Kind, upstream string, listed, def, ceiling *Card) Effective {
	if c, ok := Catalog(kind, upstream); ok {
		return Effective{Source: SourceCatalog, Card: &c}
	}
	for _, rule := range []struct {
		source string
		card   *Card
	}{{SourceProviderListing, listed}, {SourceProviderDefault, def}, {SourceCeiling, ceiling}} {
		if rule.card != nil {
			c := *rule.card
			return Effective{Source: rule.source, Card: &c}
		}
	}
	if c, ok := EstimateFromSDK(kind, upstream); ok {
		return Effective{Source: SourceSDKEstimate, Card: &c}
	}
	return Effective{Source: SourceNone}
}

// EstimateFromSDK is the SDK's best-effort price for a model, and false when it has no credible one.
// It matches more loosely than Catalog: case, a vendor prefix, a date or "-latest" suffix, and the same
// model sold by another provider (the highest of their rates, so an estimate over-counts). It does not
// apply a long-context tier, so a request above a tier threshold can be under-counted. It is an
// estimate and never a price the administrator chose, which is why it ranks below every other rule.
func EstimateFromSDK(kind Kind, upstream string) (Card, bool) {
	p, _, ok := llms.LookupPricing(llms.Provider(kind), upstream)
	if !ok || !(p.Input > 0 && p.Output > 0) {
		return Card{}, false
	}
	return cardOf(p), true
}

// CatalogCovers reports whether the SDK prices any model of this kind, so the hub can say
// beforehand that every model of a kind will need an administrator's price.
func CatalogCovers(kind Kind) bool {
	prefix := string(kind) + ":"
	for key := range llms.DefaultPricing {
		if len(key) > len(prefix) && key[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// CatalogVersion is the SDK release the catalog prices come from. The SDK dates none of
// its prices, so the version is the only thing the hub can say about how old they are.
func CatalogVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, d := range info.Deps {
		if d.Path == "github.com/nocturnium/llm-go-sdk/v6" {
			if d.Replace != nil && d.Replace.Version != "" {
				return d.Replace.Version
			}
			return d.Version
		}
	}
	return ""
}

var errPrice = errors.New("a price needs both an input and an output rate, in dollars per million tokens")

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// Check refuses a card that cannot be a price: a missing pair, a negative or non-finite rate,
// or one so large it is a mistake. A rate of zero is allowed, because a model run on your own
// hardware does cost nothing per token, and that is a statement an administrator may make.
func (c Card) Check() error {
	for name, v := range map[string]float64{"input": c.Input, "output": c.Output, "cache_read": c.CacheRead, "cache_write": c.CacheWrite} {
		if !finite(v) || v < 0 {
			return fmt.Errorf("the %s rate must be zero or more", name)
		}
		if v > maxRate {
			return fmt.Errorf("the %s rate is over $%.0f per million tokens, which is a mistake", name, maxRate)
		}
	}
	return nil
}

// checkAdminCard validates the card a request carries. Input and Output are required, as
// pointers on the wire so that "not given" is told apart from zero.
func checkAdminCard(in, out, cacheRead, cacheWrite *float64) (*Card, error) {
	if in == nil && out == nil && cacheRead == nil && cacheWrite == nil {
		return nil, nil
	}
	if in == nil || out == nil {
		return nil, errPrice
	}
	c := Card{Input: *in, Output: *out}
	if cacheRead != nil {
		c.CacheRead = *cacheRead
	}
	if cacheWrite != nil {
		c.CacheWrite = *cacheWrite
	}
	if err := c.Check(); err != nil {
		return nil, err
	}
	return &c, nil
}
