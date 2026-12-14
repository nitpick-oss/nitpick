package gateway

import (
	"math"
	"strings"
	"testing"
)

func f(v float64) *float64 { return &v }

func TestTheCatalogPricesAKnownModelAndLeavesAnUnknownOneUnknown(t *testing.T) {
	c, ok := Catalog(KindOpenAI, "gpt-4o")
	if !ok || c.Input != 2.50 || c.Output != 10.00 || c.CacheRead != 1.25 {
		t.Fatalf("Catalog(openai, gpt-4o) = %+v %v, want the SDK's card", c, ok)
	}
	if c, ok := Catalog(KindOpenAI, "gpt-not-a-real-model"); ok || c != (Card{}) {
		t.Errorf("an unknown model was priced: %+v %v", c, ok)
	}
	// A custom endpoint is any OpenAI-compatible server, so the model name proves nothing
	// about the price even when it matches one the SDK knows.
	if _, ok := Catalog(KindCustom, "gpt-4o"); ok {
		t.Error("a custom endpoint was priced from the catalog")
	}
	for _, k := range []Kind{KindOpenRouter, KindOllama} {
		if _, ok := Catalog(k, "anything"); ok {
			t.Errorf("%s has no catalog entries and was priced", k)
		}
	}
}

func TestAnAdministratorsCardBeatsTheCatalogAndTheCatalogBeatsNothing(t *testing.T) {
	admin := &Card{Input: 1, Output: 2}
	got := ResolvePrice(KindOpenAI, "gpt-4o", admin)
	if got.Source != SourceAdmin || got.Card == nil || *got.Card != *admin {
		t.Fatalf("with an admin card: %+v, want the admin's", got)
	}
	// The result is a copy: changing it must not change the card the store holds.
	got.Card.Input = 99
	if admin.Input != 1 {
		t.Error("the effective card aliases the stored one")
	}
	if got := ResolvePrice(KindOpenAI, "gpt-4o", nil); got.Source != SourceCatalog || got.Card == nil || got.Card.Input != 2.50 {
		t.Errorf("with no admin card: %+v, want the catalog's", got)
	}
	got = ResolvePrice(KindOpenRouter, "acme/unpriced-model-1", nil)
	if got.Source != SourceNone || got.Card != nil {
		t.Errorf("a model nobody priced: %+v, want none", got)
	}
}

func TestAZeroPriceIsAStatementAndNoPriceIsNot(t *testing.T) {
	zero := &Card{}
	got := ResolvePrice(KindOllama, "llama3", zero)
	if got.Source != SourceAdmin || got.Card == nil {
		t.Fatalf("an explicit zero card = %+v, want it used: a model on your own hardware costs nothing a token", got)
	}
	if got := ResolvePrice(KindOllama, "llama3", nil); got.Card != nil {
		t.Errorf("no card at all was priced as free: %+v", got)
	}
}

func TestAPriceCardIsRefusedWhenItCannotBeAPrice(t *testing.T) {
	good := Card{Input: 1, Output: 2, CacheRead: 0.5, CacheWrite: 1.25}
	if err := good.Check(); err != nil {
		t.Fatalf("a good card was refused: %v", err)
	}
	for name, c := range map[string]Card{
		"a negative input":   {Input: -1, Output: 2},
		"a negative output":  {Input: 1, Output: -0.01},
		"a negative cache":   {Input: 1, Output: 2, CacheRead: -1},
		"not a number":       {Input: math.NaN(), Output: 2},
		"infinite":           {Input: 1, Output: math.Inf(1)},
		"a mistake of scale": {Input: 1_000_000, Output: 2},
		"a huge cache write": {Input: 1, Output: 2, CacheWrite: 200_000},
	} {
		if err := c.Check(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestAPriceOnTheWireNeedsBothRatesOrNone(t *testing.T) {
	if c, err := checkAdminCard(nil, nil, nil, nil); err != nil || c != nil {
		t.Errorf("no price = %v %v, want none and no error", c, err)
	}
	if _, err := checkAdminCard(f(1), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "input and an output") {
		t.Errorf("an input with no output = %v", err)
	}
	if _, err := checkAdminCard(nil, f(1), nil, nil); err == nil {
		t.Error("an output with no input was accepted")
	}
	if _, err := checkAdminCard(nil, nil, f(1), nil); err == nil {
		t.Error("a cache rate alone was accepted as a price")
	}
	c, err := checkAdminCard(f(0), f(0), nil, nil)
	if err != nil || c == nil || *c != (Card{}) {
		t.Errorf("an explicit zero price = %+v %v, want a zero card", c, err)
	}
	c, err = checkAdminCard(f(3), f(15), f(0.3), f(3.75))
	if err != nil || *c != (Card{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}) {
		t.Errorf("a full card = %+v %v", c, err)
	}
	if _, err := checkAdminCard(f(-1), f(1), nil, nil); err == nil {
		t.Error("a negative rate on the wire was accepted")
	}
}

func TestTheCatalogSaysWhichKindsItCoversAndWhichSDKItCameFrom(t *testing.T) {
	for _, k := range []Kind{KindOpenAI, KindDeepSeek, KindGroq, KindMistral, KindOpenRouter} {
		if !CatalogCovers(k) {
			t.Errorf("the catalog was said not to cover %s", k)
		}
	}
	for _, k := range []Kind{KindOllama, KindCustom} {
		if CatalogCovers(k) {
			t.Errorf("the catalog was said to cover %s, so its models would be callable unpriced", k)
		}
	}
	if v := CatalogVersion(); !strings.HasPrefix(v, "v") {
		t.Errorf("CatalogVersion = %q, want an SDK release such as v6.16.1: it is all the hub can say about how old a price is", v)
	}
}

func TestAModelTheCatalogLacksGetsTheSDKEstimateUnlessTheAdministratorSetAPrice(t *testing.T) {
	const dated = "openai/gpt-4o-mini-2024-07-18" // not an exact key; the SDK normalizes it
	if _, ok := Catalog(KindOpenRouter, dated); ok {
		t.Fatalf("%q is an exact catalog key now; pick another name for this test", dated)
	}
	def := &Card{Input: 7, Output: 8}
	ceil := &Card{Input: 70, Output: 80}

	got := ResolvePassThroughPrice(KindOpenRouter, dated, nil, nil, nil)
	if got.Source != SourceSDKEstimate || got.Card == nil || got.Card.Input <= 0 || got.Card.Output <= 0 {
		t.Fatalf("with nothing set: %+v, want a positive sdk_estimate", got)
	}
	if got := ResolvePassThroughPrice(KindOpenRouter, dated, nil, def, ceil); got.Source != SourceProviderDefault {
		t.Errorf("a default price must win over the estimate: %+v", got)
	}
	if got := ResolvePassThroughPrice(KindOpenRouter, dated, nil, nil, ceil); got.Source != SourceCeiling {
		t.Errorf("a ceiling must win over the estimate, so a cap holds: %+v", got)
	}
	listed := &Card{Input: 1, Output: 2}
	if got := ResolvePassThroughPrice(KindOpenRouter, dated, listed, nil, nil); got.Source != SourceProviderListing {
		t.Errorf("the provider's own listing must win over the estimate: %+v", got)
	}
	if got := ResolvePassThroughPrice(KindOpenRouter, "acme/unpriced-model-1", nil, nil, nil); got.Source != SourceNone || got.Card != nil {
		t.Errorf("a model with no credible match must stay unpriced: %+v", got)
	}
	if got := ResolvePrice(KindOpenRouter, dated, nil); got.Source != SourceSDKEstimate {
		t.Errorf("an alias with no card gets the estimate: %+v", got)
	}
	if got := ResolvePrice(KindOllama, "llama3", nil); got.Source != SourceNone {
		t.Errorf("a local model has no estimate: %+v", got)
	}
}

func TestAFreeSDKEntryIsNotAnEstimateSoACapIsNeverHeldToZero(t *testing.T) {
	// The SDK lists zai:glm-4.7-Flash as {} (free). Through the loose lookup that is a zero card,
	// and a zero card would let every call through a dollar cap, so it is not a price here.
	if c, ok := EstimateFromSDK(KindOpenRouter, "z-ai/glm-4.7-flash"); ok {
		t.Fatalf("a free SDK entry gave the estimate %+v, want none", c)
	}
}
