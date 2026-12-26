package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

// listedModel is the model the stand-in provider prices, and the price it states, which is
// $0.40 in and $1.60 out per million tokens, written as OpenRouter writes it: dollars per token, as strings.
const listedModel = "acme/listed-model-1"

var listedCard = Card{Input: 0.4, Output: 1.6}

func orModels(entries ...string) string {
	return `{"data":[` + strings.Join(entries, ",") + `]}`
}

func orModel(id, prompt, completion string) string {
	return fmt.Sprintf(`{"id":%q,"name":"x","context_length":8192,"pricing":{"prompt":%q,"completion":%q}}`, id, prompt, completion)
}

var goodListing = orModels(orModel(listedModel, "0.0000004", "0.0000016"), orModel("other/model", "0.000001", "0.000002"))

// listingServer stands in for a provider's /models. Each knob may be changed between calls.
type listingServer struct {
	*httptest.Server
	hits   atomic.Int64
	mu     sync.Mutex
	status int
	body   string
	delay  time.Duration
	auths  []string
}

func newListingServer(tb testing.TB, body string) *listingServer {
	tb.Helper()
	ls := &listingServer{status: 200, body: body}
	ls.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/models") {
			http.NotFound(w, r)
			return
		}
		ls.hits.Add(1)
		ls.mu.Lock()
		status, body, delay := ls.status, ls.body, ls.delay
		ls.auths = append(ls.auths, r.Header.Get("Authorization"))
		ls.mu.Unlock()
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		// An error page that repeats the caller's credentials, as a careless provider's might.
		if status >= 400 {
			_, _ = w.Write([]byte("denied for " + r.Header.Get("Authorization")))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	tb.Cleanup(ls.Close)
	return ls
}

func (ls *listingServer) set(status int, body string, delay time.Duration) {
	ls.mu.Lock()
	ls.status, ls.body, ls.delay = status, body, delay
	ls.mu.Unlock()
}

func (ls *listingServer) requests() int { return int(ls.hits.Load()) }

// logs collects what the store reports.
type logs struct {
	mu   sync.Mutex
	list []string
}

func (l *logs) add(s string) {
	l.mu.Lock()
	l.list = append(l.list, s)
	l.mu.Unlock()
}

func (l *logs) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.list...)
}

// clock is a time the test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// listed registers a pass-through OpenRouter provider whose address is the stand-in, and makes the
// store's listing cache run on a clock the test moves, without jitter, and with a short fetch timeout.
func listed(tb testing.TB, r *rig, ls *listingServer, kind Kind, def, ceil *Card) (Provider, *clock, *logs) {
	tb.Helper()
	p, err := r.store.CreateProvider(bg, NewProvider{Name: "gw", Kind: kind, BaseURL: ls.URL + "/api/v1", APIKey: liveKey,
		AllowPrivate: true, AllowAllModels: true, DefaultPrice: def, CeilingPrice: ceil}, "root")
	if err != nil {
		tb.Fatal(err)
	}
	r.store.listing.fetch = r.store.fetchListing
	clk := &clock{t: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	logged := &logs{}
	r.store.listing.now = clk.now
	r.store.listing.jitter = func(d time.Duration) time.Duration { return d }
	r.store.listing.timeout = 300 * time.Millisecond
	r.store.OnError = func(op string, err error) { logged.add(op + ": " + err.Error()) }
	return p, clk, logged
}

func TestAPassThroughModelIsPricedFromTheProvidersListingOnlyWhenNothingBeforeItHasAPrice(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		body         string
		delay        time.Duration
		def, ceiling *Card
		wantSource   string
		wantCard     *Card
		wantErr      error
	}{
		{name: "the listed price wins over the default and the ceiling", status: 200, body: goodListing, def: defaultCard, ceiling: ceilingCard,
			wantSource: SourceProviderListing, wantCard: &listedCard},
		{name: "the listed price prices a call with no default and no ceiling", status: 200, body: goodListing,
			wantSource: SourceProviderListing, wantCard: &listedCard},
		{name: "a model the listing lacks falls to the default", status: 200, body: orModels(orModel("other/model", "0.000001", "0.000002")), def: defaultCard, ceiling: ceilingCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a model the listing lacks falls to the ceiling", status: 200, body: orModels(orModel("other/model", "0.000001", "0.000002")), ceiling: ceilingCard,
			wantSource: SourceCeiling, wantCard: ceilingCard},
		{name: "a model the listing lacks and no fallback is unpriced", status: 200, body: orModels(orModel("other/model", "0.000001", "0.000002")),
			wantErr: ErrUnpriced},
		{name: "an HTTP 500 falls to the default", status: 500, body: "", def: defaultCard, ceiling: ceilingCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "an HTTP 500 falls to the ceiling", status: 500, body: "", ceiling: ceilingCard,
			wantSource: SourceCeiling, wantCard: ceilingCard},
		{name: "an HTTP 500 and no fallback is unpriced and not free", status: 500, body: "", wantErr: ErrUnpriced},
		{name: "a refused key falls to the default", status: 401, body: "", def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a provider that is too slow falls to the default", status: 200, body: goodListing, delay: 2 * time.Second, def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a slow provider and no fallback is unpriced", status: 200, body: goodListing, delay: 2 * time.Second, wantErr: ErrUnpriced},
		{name: "a malformed listing falls to the default", status: 200, body: `{"data":[{"id":`, def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a listing that is not a list falls to the default", status: 200, body: `{"error":"nope"}`, def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a zero price is not a price", status: 200, body: orModels(orModel(listedModel, "0", "0")), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a zero output price is not a price", status: 200, body: orModels(orModel(listedModel, "0.000001", "0")), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a variable price of minus one is not a price", status: 200, body: orModels(orModel(listedModel, "-1", "-1")), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a negative price is not a price", status: 200, body: orModels(orModel(listedModel, "0.000001", "-0.000002")), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a price that is not a number is not a price", status: 200, body: orModels(orModel(listedModel, "NaN", "0.000002")), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "an infinite price is not a price", status: 200, body: orModels(orModel(listedModel, "Inf", "1e999")), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "an absurd price falls to the default", status: 200, body: orModels(orModel(listedModel, "0.01", "0.02")), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "an absurd price falls to the ceiling and is never used", status: 200, body: orModels(orModel(listedModel, "0.01", "0.02")), ceiling: ceilingCard,
			wantSource: SourceCeiling, wantCard: ceilingCard},
		{name: "an absurd cache price rejects the whole price", status: 200,
			body: orModels(`{"id":"` + listedModel + `","pricing":{"prompt":"0.000001","completion":"0.000002","input_cache_read":"0.5"}}`), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "a model with no pricing falls to the default", status: 200, body: orModels(`{"id":"` + listedModel + `"}`), def: defaultCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eachRig(t, func(t *databasetest.Sub, r *rig) {
				ls := newListingServer(t, tc.body)
				ls.set(tc.status, tc.body, tc.delay)
				listed(t, r, ls, KindOpenRouter, tc.def, tc.ceiling)
				got, err := r.store.Resolve(bg, "gw/"+listedModel)
				if tc.wantErr != nil {
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("err = %v, want %v", err, tc.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got.PriceSource != tc.wantSource || got.Price != *tc.wantCard {
					t.Errorf("priced %q %+v, want %q %+v", got.PriceSource, got.Price, tc.wantSource, *tc.wantCard)
				}
			})
		})
	}
}

func TestAListedPriceReadsTheCacheRatesAndIsConvertedToDollarsPerMillion(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		body := orModels(`{"id":"` + listedModel + `","pricing":{"prompt":"0.000003","completion":"0.000015","input_cache_read":"0.0000003","input_cache_write":"0.00000375"}}`)
		listed(t, r, newListingServer(t, body), KindOpenRouter, nil, nil)
		got, err := r.store.Resolve(bg, "gw/"+listedModel)
		if err != nil {
			t.Fatal(err)
		}
		want := Card{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}
		if got.PriceSource != SourceProviderListing || math.Abs(got.Price.Input-want.Input) > 1e-9 || math.Abs(got.Price.Output-want.Output) > 1e-9 ||
			math.Abs(got.Price.CacheRead-want.CacheRead) > 1e-9 || math.Abs(got.Price.CacheWrite-want.CacheWrite) > 1e-9 {
			t.Errorf("priced %q %+v, want %+v", got.PriceSource, got.Price, want)
		}
	})
}

func TestTheCatalogStillWinsOverTheListing(t *testing.T) {
	const name = "catalog/model"
	llms.DefaultPricing["openrouter:"+name] = llms.Pricing{Input: 7, Output: 8}
	t.Cleanup(func() { delete(llms.DefaultPricing, "openrouter:"+name) })
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		ls := newListingServer(t, orModels(orModel(name, "0.0000004", "0.0000016")))
		listed(t, r, ls, KindOpenRouter, defaultCard, ceilingCard)
		got, err := r.store.Resolve(bg, "gw/"+name)
		if err != nil {
			t.Fatal(err)
		}
		if got.PriceSource != SourceCatalog || got.Price.Input != 7 || got.Price.Output != 8 {
			t.Errorf("priced %q %+v, want the catalog's 7 and 8", got.PriceSource, got.Price)
		}
		if ls.requests() != 0 {
			t.Errorf("a model the catalog prices fetched the listing %d times", ls.requests())
		}
	})
}

func TestAListedPriceIsHeldByTheSameEstimateAsAnyCard(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		listed(t, r, newListingServer(t, goodListing), KindOpenRouter, defaultCard, ceilingCard)
		got, err := r.store.Resolve(bg, "gw/"+listedModel)
		if err != nil {
			t.Fatal(err)
		}
		if got.Price.Estimate(4000, 2000, 1) != listedCard.Estimate(4000, 2000, 1) {
			t.Errorf("the reservation is %v, want the listed card's %v", got.Price.Estimate(4000, 2000, 1), listedCard.Estimate(4000, 2000, 1))
		}
		if got.Price.Estimate(4000, 2000, 1) <= 0 {
			t.Error("a listed price reserved nothing, so a cap would not hold")
		}
	})
}

func TestTheListingIsKeptSoACacheHitMakesNoRequestAndAnExpiredOneMakesOne(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		ls := newListingServer(t, goodListing)
		_, clk, _ := listed(t, r, ls, KindOpenRouter, defaultCard, nil)
		resolve := func() Route {
			t.Helper()
			got, err := r.store.Resolve(bg, "gw/"+listedModel)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		resolve()
		resolve()
		other, err := r.store.Resolve(bg, "gw/other/model")
		if err != nil || other.PriceSource != SourceProviderListing || other.Price != (Card{Input: 1, Output: 2}) {
			t.Fatalf("another listed model = %+v, %v", other, err)
		}
		if ls.requests() != 1 {
			t.Fatalf("%d requests for three calls inside the ttl, want 1", ls.requests())
		}
		clk.advance(listingTTL - time.Second)
		resolve()
		if ls.requests() != 1 {
			t.Fatalf("%d requests just before the ttl, want 1", ls.requests())
		}
		clk.advance(2 * time.Second)
		if got := resolve(); got.PriceSource != SourceProviderListing {
			t.Fatalf("priced %q after the ttl", got.PriceSource)
		}
		if ls.requests() != 2 {
			t.Fatalf("%d requests after the ttl, want 2", ls.requests())
		}
	})
}

func TestAFirstBurstOfCallsMakesOneRequest(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		ls := newListingServer(t, goodListing)
		ls.set(200, goodListing, 150*time.Millisecond)
		listed(t, r, ls, KindOpenRouter, defaultCard, nil)
		r.store.listing.timeout = 5 * time.Second
		const n = 24
		var wg sync.WaitGroup
		start := make(chan struct{})
		sources := make([]string, n)
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				got, err := r.store.Resolve(bg, "gw/"+listedModel)
				if err != nil {
					t.Error(err)
					return
				}
				sources[i] = got.PriceSource
			}()
		}
		close(start)
		wg.Wait()
		if ls.requests() != 1 {
			t.Errorf("%d concurrent first calls made %d requests, want 1", n, ls.requests())
		}
		for i, s := range sources {
			if s != SourceProviderListing {
				t.Errorf("call %d was priced %q, want every waiting call to get the listed price", i, s)
			}
		}
	})
}

func TestAFailedRefreshServesTheStalePriceForAnHourAndThenFallsBack(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		ls := newListingServer(t, goodListing)
		_, clk, logged := listed(t, r, ls, KindOpenRouter, defaultCard, nil)
		price := func() string {
			t.Helper()
			got, err := r.store.Resolve(bg, "gw/"+listedModel)
			if err != nil {
				t.Fatal(err)
			}
			return got.PriceSource
		}
		if s := price(); s != SourceProviderListing {
			t.Fatalf("first price %q", s)
		}
		ls.set(500, "", 0)
		clk.advance(listingTTL + time.Second)
		if s := price(); s != SourceProviderListing {
			t.Errorf("an expired listing whose refresh failed was priced %q, want the stale listed price", s)
		}
		if ls.requests() != 2 {
			t.Errorf("%d requests, want 2", ls.requests())
		}
		if s := price(); s != SourceProviderListing || ls.requests() != 2 {
			t.Errorf("right after a failure: priced %q with %d requests, want no new request", s, ls.requests())
		}
		clk.advance(listingRetryAfter + time.Second)
		price()
		if ls.requests() != 3 {
			t.Errorf("%d requests after the retry delay, want 3", ls.requests())
		}
		clk.advance(listingStaleGrace)
		if s := price(); s != SourceProviderDefault {
			t.Errorf("past the stale grace the price came from %q, want the default", s)
		}
		if len(logged.all()) != 1 {
			t.Errorf("an unusable listing was logged %d times, want once per provider: %v", len(logged.all()), logged.all())
		}
		ls.set(200, goodListing, 0)
		clk.advance(listingRetryAfter + time.Second)
		if s := price(); s != SourceProviderListing {
			t.Errorf("after the provider recovered the price came from %q", s)
		}
	})
}

func TestEditingAProvidersKeyOrAddressDropsItsListing(t *testing.T) {
	newKey := "sk-live-NEW-KEY-aaaa-bbbb-cccc-1234"
	other := newListingServer(t, orModels(orModel(listedModel, "0.000002", "0.000004")))
	for _, tc := range []struct {
		name     string
		patch    func() ProviderPatch
		wantCard Card
		wantAuth string
	}{
		{"the key", func() ProviderPatch { return ProviderPatch{APIKey: &newKey} }, listedCard, "Bearer " + newKey},
		{"the base url", func() ProviderPatch { u := other.URL + "/api/v1"; return ProviderPatch{BaseURL: &u, APIKey: &newKey} }, Card{Input: 2, Output: 4}, "Bearer " + newKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachRig(t, func(t *databasetest.Sub, r *rig) {
				ls := newListingServer(t, goodListing)
				p, _, _ := listed(t, r, ls, KindOpenRouter, defaultCard, nil)
				if _, err := r.store.Resolve(bg, "gw/"+listedModel); err != nil {
					t.Fatal(err)
				}
				if _, err := r.store.Resolve(bg, "gw/"+listedModel); err != nil || ls.requests() != 1 {
					t.Fatalf("setup: %d requests, %v", ls.requests(), err)
				}
				otherBefore := other.requests()
				if _, err := r.store.UpdateProvider(bg, p.ID, tc.patch(), "root"); err != nil {
					t.Fatal(err)
				}
				if _, ok := r.store.listing.entries[p.ID]; ok {
					t.Error("the edited provider's entry is still cached")
				}
				got, err := r.store.Resolve(bg, "gw/"+listedModel)
				if err != nil || got.PriceSource != SourceProviderListing || got.Price != tc.wantCard {
					t.Fatalf("after the edit: %+v, %v, want the listed %+v", got, err, tc.wantCard)
				}
				server := ls
				if tc.name == "the base url" {
					server = other
					if other.requests() != otherBefore+1 || ls.requests() != 1 {
						t.Errorf("requests: old %d, new %d, want the new address asked once", ls.requests(), other.requests()-otherBefore)
					}
				} else if ls.requests() != 2 {
					t.Errorf("%d requests after the key changed, want 2", ls.requests())
				}
				server.mu.Lock()
				last := server.auths[len(server.auths)-1]
				server.mu.Unlock()
				if last != tc.wantAuth {
					t.Error("the refetch did not use the edited provider's current key")
				}
			})
		})
	}
}

func TestAKindThatReportsNoPricesNeverFetchesAListing(t *testing.T) {
	for _, kind := range []Kind{KindCustom, KindOpenAI, KindOllama, KindGroq, KindTogether} {
		t.Run(string(kind), func(t *testing.T) {
			if ReportsPrices(kind) {
				t.Fatalf("%s is expected to report no prices", kind)
			}
			eachRig(t, func(t *databasetest.Sub, r *rig) {
				ls := newListingServer(t, goodListing)
				listed(t, r, ls, kind, defaultCard, nil)
				got, err := r.store.Resolve(bg, "gw/not-in-any-catalog/"+listedModel)
				if err != nil || got.PriceSource != SourceProviderDefault {
					t.Fatalf("priced %+v, %v, want the default", got, err)
				}
				if ls.requests() != 0 {
					t.Errorf("a %s provider fetched its listing %d times", kind, ls.requests())
				}
			})
		})
	}
	if !ReportsPrices(KindOpenRouter) {
		t.Error("OpenRouter states prices and is expected to be read")
	}
}

func TestAnUnusableListingIsLoggedOncePerProviderAndNeverCarriesAKeyOrTheProvidersWords(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		ls := newListingServer(t, "")
		ls.set(500, "", 0)
		_, clk, logged := listed(t, r, ls, KindOpenRouter, defaultCard, nil)
		for range 4 {
			if _, err := r.store.Resolve(bg, "gw/"+listedModel); err != nil {
				t.Fatal(err)
			}
			clk.advance(listingRetryAfter + time.Second)
		}
		if ls.requests() != 4 {
			t.Errorf("%d requests, want one per retry window", ls.requests())
		}
		if len(logged.all()) != 1 {
			t.Fatalf("logged %d times, want once: %v", len(logged.all()), logged.all())
		}
		all := strings.Join(logged.all(), "\n")
		for _, secret := range []string{liveKey, "Bearer", "denied for"} {
			if strings.Contains(all, secret) {
				t.Errorf("the log carries %q: %s", secret, all)
			}
		}
		if !strings.Contains(all, "gw") {
			t.Errorf("the log does not name the provider: %s", all)
		}
	})
}

func TestAListingPriceAcceptsUpToTheBoundAndNothingBeyondIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Card
		ok   bool
	}{
		{"a usual price", Card{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}, true},
		{"the bound itself", Card{Input: maxListingRate, Output: maxListingRate}, true},
		{"just over the bound", Card{Input: maxListingRate + 0.01, Output: 1}, false},
		{"over the bound in the output", Card{Input: 1, Output: maxListingRate * 2}, false},
		{"over the bound in a cache rate", Card{Input: 1, Output: 1, CacheWrite: maxListingRate + 1}, false},
		{"a zero input", Card{Input: 0, Output: 1}, false},
		{"a zero output", Card{Input: 1, Output: 0}, false},
		{"a negative cache rate", Card{Input: 1, Output: 1, CacheRead: -0.1}, false},
		{"a NaN", Card{Input: math.NaN(), Output: 1}, false},
		{"an infinity", Card{Input: 1, Output: math.Inf(1)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := listingCard(tc.c); ok != tc.ok {
				t.Errorf("listingCard(%+v) = %v, want %v", tc.c, ok, tc.ok)
			}
		})
	}
	if maxListingRate >= maxRate {
		t.Errorf("the bound for a listed price, %v, is not under the bound for a typed one, %v", maxListingRate, maxRate)
	}
}

func TestTheListingCacheHoldsAtMostAFixedNumberOfProviders(t *testing.T) {
	l := newListingPrices()
	l.fetch = func(_ context.Context, _ providerRow) ([]Listed, string) {
		return []Listed{{ID: "m", Price: &Card{Input: 1, Output: 1}}}, ""
	}
	for id := uint(1); id <= maxListingEntries+40; id++ {
		if _, ok := l.price(bg, providerRow{ID: id, Name: "p", Kind: string(KindOpenRouter), BaseURL: "http://x"}, "m"); !ok {
			t.Fatalf("provider %d was not priced", id)
		}
	}
	if len(l.entries) > maxListingEntries {
		t.Errorf("%d providers cached, want at most %d", len(l.entries), maxListingEntries)
	}
}

func TestAListedPriceIsLedgeredAsProviderListingAndChargedAtTheListedRate(t *testing.T) {
	eachGateway(t, func(tb testing.TB) *upstream {
		tb.Helper()
		return newUpstream(tb, func(w http.ResponseWriter, r *http.Request, body []byte) {
			if strings.HasSuffix(r.URL.Path, "/models") {
				_, _ = w.Write([]byte(goodListing))
				return
			}
			chatAnswer(1000, 500, "")(w, r, body)
		})
	}, cheap, func(t *databasetest.Sub, g *gwSite) {
		in := NewProvider{Name: "gw", Kind: KindOpenRouter, BaseURL: g.up.URL + "/v1", APIKey: liveKey, AllowPrivate: true,
			AllowAllModels: true, CeilingPrice: ceilingCard}
		if _, err := g.rig.store.CreateProvider(bg, in, "root"); err != nil {
			t.Fatal(err)
		}
		g.rig.store.listing.fetch = g.rig.store.fetchListing
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"model": "gw/" + listedModel}))
		if code != 200 {
			t.Fatalf("chat = %d %s", code, body)
		}
		var src string
		g.rig.db.WithContext(bg).Table("gateway_ledger").Select("price_source").Scan(&src)
		if src != SourceProviderListing {
			t.Errorf("price source = %q, want %q", src, SourceProviderListing)
		}
		// 1000 input and 500 output tokens at $0.40 and $1.60 per million.
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if math.Abs(rep.TotalUSD-0.0012) > 1e-9 {
			t.Errorf("charged $%v, want $0.0012", rep.TotalUSD)
		}
	})
}

func TestTheProviderViewSaysWhetherItsKindStatesPrices(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		or := mustProvider(t, r, "or", KindOpenRouter)
		oa := mustProvider(t, r, "oa", KindOpenAI)
		if !or.PricesFromListing || oa.PricesFromListing {
			t.Errorf("prices_from_listing: openrouter %v, openai %v", or.PricesFromListing, oa.PricesFromListing)
		}
	})
}
