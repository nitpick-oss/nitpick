package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"sync"
	"time"
)

// What a provider's own listing may be trusted with, and for how long.
const (
	// listingTTL is how long a fetched listing prices calls before it is fetched again. The actual
	// time is spread by listingJitter, so that providers added together do not all refresh together.
	listingTTL    = 15 * time.Minute
	listingJitter = 0.2
	// listingStaleGrace is how much longer an expired listing may still price calls when the fetch
	// that should have renewed it failed. Past it, the next rule applies.
	listingStaleGrace = time.Hour
	// listingRetryAfter is how long after a failed fetch the server leaves the provider alone, so a
	// provider that is down is asked once a minute and not once a call.
	listingRetryAfter = time.Minute
	// listingFetchTimeout bounds one fetch. A call that needs the price waits for it, so it is
	// shorter than the administrator's chooser, which waits on the same request for listTimeout.
	listingFetchTimeout = 8 * time.Second
	// maxListingEntries bounds the cache to this many providers. The oldest is dropped for a new one.
	maxListingEntries = 256
	// maxListingModels bounds the prices kept from one listing. A listing with more is not trusted.
	maxListingModels = 20000
	// maxListingRate is the most, in dollars per million tokens, that a price from a listing may
	// state for any one rate. It sits far under maxRate, which guards a price typed by a person, because
	// nobody checks a price read from a listing before it is used: the dearest model on any public
	// listing today is near $600 per million, so a figure over $5,000 is a unit mistake, not a price.
	maxListingRate = 5000.0
)

// ReportsPrices says whether a provider kind states the price of each model in its list of models.
// OpenRouter does. Other kinds are not guessed at: a kind is added here only once its listing is known
// to carry prices in a shape providerPrice reads.
func ReportsPrices(kind Kind) bool { return kind == KindOpenRouter }

// listingCard accepts a price from a listing only when it can be held to a cap. Input and output must
// both be above zero, because a zero in a listing more often means "ask the provider" than free, and
// every rate must be finite, not negative and under maxListingRate.
func listingCard(c Card) (Card, bool) {
	for _, v := range []float64{c.Input, c.Output, c.CacheRead, c.CacheWrite} {
		if !finite(v) || v < 0 || v > maxListingRate {
			return Card{}, false
		}
	}
	if c.Input <= 0 || c.Output <= 0 {
		return Card{}, false
	}
	return Card{Input: tidy(c.Input), Output: tidy(c.Output), CacheRead: tidy(c.CacheRead), CacheWrite: tidy(c.CacheWrite)}, true
}

// tidy drops the noise a per-token price gains when it is multiplied up to dollars per million, so that
// a listed $0.40 is held at $0.40 and not at $0.39999999999999997. It keeps six decimals, a millionth of
// a dollar per million tokens, which is finer than any provider prices.
func tidy(v float64) float64 { return math.Round(v*1e6) / 1e6 }

// priceTable keeps the usable prices of a list of models. The second result is empty when there is at
// least one, and otherwise says why the listing cannot price a call.
func priceTable(models []Listed) (map[string]Card, string) {
	if len(models) > maxListingModels {
		return nil, "the provider's listing names more models than this server keeps prices for"
	}
	out := make(map[string]Card, len(models))
	for _, m := range models {
		if m.Price == nil {
			continue
		}
		if c, ok := listingCard(*m.Price); ok {
			out[m.ID] = c
		}
	}
	if len(out) == 0 {
		return nil, "the provider's listing carried no price this server can use"
	}
	return out, ""
}

// listingEntry is what is known about one provider's listing.
type listingEntry struct {
	// print says which key, address and kind the entry was fetched with. An entry whose print is not
	// the provider's now is dropped, so a fetch that was in flight when the provider was edited cannot
	// leave a price from the old configuration behind.
	print  string
	models map[string]Card
	// expires is when the prices stop being fresh. They may still be used until expires+grace when the
	// fetch that should renew them fails.
	expires time.Time
	// retry is the earliest time to fetch again after a failure.
	retry time.Time
	// warned is true once an unusable listing has been logged, and is cleared by a good one.
	warned bool
}

type listingFlight struct {
	print string
	done  chan struct{}
}

// listingPrices keeps each provider's listing prices in memory. It is the only way a price from a
// listing reaches a call: a lookup that finds a fresh entry does no network, one that does not makes a
// single request however many calls are waiting, and a failed request is never a price.
type listingPrices struct {
	mu      sync.Mutex
	entries map[uint]*listingEntry
	flights map[uint]*listingFlight

	ttl, grace, retryAfter, timeout time.Duration
	now                             func() time.Time
	// jitter returns d moved by up to listingJitter either way.
	jitter func(d time.Duration) time.Duration
	// fetch asks the provider for its models. It must not touch the database in a transaction.
	fetch func(ctx context.Context, p providerRow) ([]Listed, string)
	// warn reports an unusable listing. It is called without the lock held.
	warn func(op string, err error)
}

func newListingPrices() *listingPrices {
	return &listingPrices{
		entries: map[uint]*listingEntry{}, flights: map[uint]*listingFlight{},
		ttl: listingTTL, grace: listingStaleGrace, retryAfter: listingRetryAfter, timeout: listingFetchTimeout,
		now:    time.Now,
		jitter: spread,
	}
}

// spread moves d by up to listingJitter either way, so providers whose listings were fetched together
// do not all refresh together. If no random bytes are available the duration is left as it is.
func spread(d time.Duration) time.Duration {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return d
	}
	unit := float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53)
	return time.Duration(float64(d) * (1 + listingJitter*(2*unit-1)))
}

// printOf summarizes what a fetch for this provider depends on. The sealed key is hashed, so the print
// changes when the key is replaced and holds nothing that opens it.
func printOf(p providerRow) string {
	h := sha256.New()
	for _, part := range []string{p.Kind, p.BaseURL, p.SealedKey} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	if p.AllowPrivate {
		h.Write([]byte{1})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// invalidate drops what is kept for a provider, for after its key, address or kind changed.
func (l *listingPrices) invalidate(id uint) {
	l.mu.Lock()
	delete(l.entries, id)
	l.mu.Unlock()
}

// price is the listed price of one upstream model of a provider, and false when there is none to use:
// the kind states no prices, the model is not in the listing, or the listing cannot be had.
func (l *listingPrices) price(ctx context.Context, p providerRow, model string) (Card, bool) {
	if !ReportsPrices(Kind(p.Kind)) {
		return Card{}, false
	}
	print := printOf(p)
	if c, ok, settled := l.read(p.ID, print, model); settled {
		return c, ok
	}
	l.mu.Lock()
	f := l.flights[p.ID]
	if f == nil || f.print != print {
		f = &listingFlight{print: print, done: make(chan struct{})}
		l.flights[p.ID] = f
		go l.run(ctx, p, f)
	}
	l.mu.Unlock()
	select {
	case <-f.done:
	case <-ctx.Done():
		return Card{}, false
	}
	c, ok, _ := l.read(p.ID, print, model)
	return c, ok
}

// read answers from what is kept. settled is true when no fetch is needed: the entry is fresh, or the
// last fetch failed a moment ago and the provider is being left alone.
func (l *listingPrices) read(id uint, print, model string) (c Card, ok, settled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[id]
	if e != nil && e.print != print {
		delete(l.entries, id)
		e = nil
	}
	if e == nil {
		return Card{}, false, false
	}
	now := l.now()
	hasData := e.models != nil
	settled = (hasData && now.Before(e.expires)) || now.Before(e.retry)
	if !hasData || !now.Before(e.expires.Add(l.grace)) {
		return Card{}, false, settled
	}
	c, ok = e.models[model]
	return c, ok, settled
}

// run makes the one request a flight stands for, on a context of its own so that the call that started
// it going away does not fail the calls that wait on it.
func (l *listingPrices) run(ctx context.Context, p providerRow, f *listingFlight) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.timeout)
	defer cancel()
	models, why := l.fetch(ctx, p)
	var table map[string]Card
	if why == "" {
		table, why = priceTable(models)
	}
	var report error
	l.mu.Lock()
	if l.flights[p.ID] != f {
		// A newer fetch, for the provider as it is now, replaced this one. Its answer is the one kept.
		l.mu.Unlock()
		close(f.done)
		return
	}
	delete(l.flights, p.ID)
	now := l.now()
	e := l.entries[p.ID]
	if e == nil || e.print != f.print {
		l.makeRoom(p.ID)
		e = &listingEntry{print: f.print}
		l.entries[p.ID] = e
	}
	if why == "" {
		e.models, e.expires, e.retry, e.warned = table, now.Add(l.jitter(l.ttl)), time.Time{}, false
	} else {
		e.retry = now.Add(l.retryAfter)
		if !e.warned {
			e.warned = true
			report = errors.New("provider " + p.Name + ": " + why + "; its models are priced by the next rule")
		}
	}
	l.mu.Unlock()
	if report != nil && l.warn != nil {
		l.warn("read the price listing", report)
	}
	close(f.done)
}

// makeRoom drops the entry that expires first when the cache is full. The caller holds the lock.
func (l *listingPrices) makeRoom(keep uint) {
	if len(l.entries) < maxListingEntries {
		return
	}
	var oldest uint
	var at time.Time
	first := true
	for id, e := range l.entries {
		if id == keep {
			continue
		}
		if first || e.expires.Before(at) {
			oldest, at, first = id, e.expires, false
		}
	}
	delete(l.entries, oldest)
}
