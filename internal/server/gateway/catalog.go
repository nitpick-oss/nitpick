package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	llms "github.com/nocturnium/llm-go-sdk/v6"
	"gorm.io/gorm"
)

// Where a list of models came from.
const (
	ListedLive    = "live"
	ListedCatalog = "catalog"
)

// maxListBody bounds what a provider may answer to a list of its models. The largest public lists run
// to a few hundred kilobytes, and a provider that sends more is not sending a list.
const maxListBody = 8 << 20

// listTimeout bounds the call that lists a provider's models. An administrator is waiting on it.
const listTimeout = 15 * time.Second

// Listed is a model a provider offers, for an administrator to pick from. It is a suggestion and not
// a grant: adding it still goes through the same checks as a name typed by hand.
type Listed struct {
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	ContextLength int    `json:"context_length,omitempty"`
	// Price is what the catalog charges for the model, or what the provider says it charges when the
	// catalog has none. It is nil when neither is known, and the model then needs a price of the
	// administrator's before anyone can call it.
	Price *Card `json:"price"`
	// PriceSource says which: "catalog", "provider", or "none".
	PriceSource string `json:"price_source"`
	// Added is true when this provider already serves the model.
	Added bool `json:"added"`
}

// Listing is a provider's models and where they came from. Note says, in a sentence, why the list is
// the bundled one when it is, or that it is empty and why.
type Listing struct {
	Source string   `json:"source"`
	Note   string   `json:"note,omitempty"`
	Models []Listed `json:"models"`
}

// ListModels lists the models of a provider. It asks the provider first, with the provider's own key
// and through the client the gateway forwards calls with, so a private address and a redirect are
// refused here exactly as they are there. When the provider cannot be asked, or does not answer with
// a list, the SDK's bundled prices for that kind are listed instead and the note says why. A kind the
// SDK does not know and a provider that cannot be asked give an empty list and the reason, and the
// administrator may still type a name.
func (s *Store) ListModels(ctx context.Context, providerID uint) (Listing, error) {
	var p providerRow
	if err := s.db.WithContext(ctx).First(&p, "id = ?", providerID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Listing{}, ErrNotFound
		}
		return Listing{}, fmt.Errorf("read the provider: %w", err)
	}
	added, err := s.addedUpstreams(ctx, providerID)
	if err != nil {
		return Listing{}, err
	}
	kind := Kind(p.Kind)
	key, err := s.openKey(p.Name, p.SealedKey)
	if err != nil {
		s.fail("open a provider key to list its models", err)
		return s.bundled(kind, added, "the provider's key could not be opened, so this is the bundled list"), nil
	}
	live, why := askForModels(ctx, p.BaseURL, key, p.AllowPrivate)
	if why != "" {
		return s.bundled(kind, added, why), nil
	}
	out := Listing{Source: ListedLive, Models: make([]Listed, 0, len(live))}
	for _, m := range live {
		m.Added = added[m.ID]
		if c, ok := Catalog(kind, m.ID); ok {
			m.Price, m.PriceSource = &c, SourceCatalog
		}
		out.Models = append(out.Models, m)
	}
	sortListed(out.Models)
	return out, nil
}

// bundled is the SDK's list for a kind: every model it has a price for. It names no context length,
// because the price table has none.
func (s *Store) bundled(kind Kind, added map[string]bool, why string) Listing {
	prefix := string(kind) + ":"
	out := Listing{Source: ListedCatalog, Note: why, Models: []Listed{}}
	for key := range llms.DefaultPricing {
		id, ok := strings.CutPrefix(key, prefix)
		if !ok || id == "" {
			continue
		}
		m := Listed{ID: id, PriceSource: SourceNone, Added: added[id]}
		if c, ok := Catalog(kind, id); ok {
			m.Price, m.PriceSource = &c, SourceCatalog
		}
		out.Models = append(out.Models, m)
	}
	if len(out.Models) == 0 {
		out.Note = why + "; the catalog has no models for this kind, so type the provider's name for the model"
	}
	sortListed(out.Models)
	return out
}

func sortListed(ms []Listed) {
	sort.Slice(ms, func(i, j int) bool {
		if ms[i].Added != ms[j].Added {
			return !ms[i].Added
		}
		return ms[i].ID < ms[j].ID
	})
}

func (s *Store) addedUpstreams(ctx context.Context, providerID uint) (map[string]bool, error) {
	var names []string
	if err := s.db.WithContext(ctx).Model(&modelRow{}).Where("provider_id = ?", providerID).Pluck("upstream_model", &names).Error; err != nil {
		return nil, fmt.Errorf("read the provider's models: %w", err)
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out, nil
}

// askForModels asks a provider for its models at {base_url}/models, which every OpenAI-compatible
// provider serves. The second result is empty on success and otherwise a sentence an administrator can
// read: it says what happened and never repeats what the provider said, which may be an error page.
func askForModels(ctx context.Context, baseURL, key string, allowPrivate bool) ([]Listed, string) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if err != nil {
		return nil, "the provider's address could not be used, so this is the bundled list"
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "nitpick-gateway")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := upstreamClient(allowPrivate).Do(req)
	if err != nil {
		return nil, "the provider could not be reached, so this is the bundled list"
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, "the provider refused the key when asked for its models, so this is the bundled list"
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, "the provider has no list of its models to give (it answered " + strconv.Itoa(resp.StatusCode) + "), so this is the bundled list"
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxListBody+1))
	if err != nil || len(raw) > maxListBody {
		return nil, "the provider's list of models could not be read, so this is the bundled list"
	}
	models, ok := parseModels(raw)
	if !ok {
		return nil, "the provider's list of models was not in a form this server reads, so this is the bundled list"
	}
	return models, ""
}

// parseModels reads the list an OpenAI-compatible provider returns: {"data":[{"id":...}]}. Some
// providers add a name, a context length and a price per token, and OpenRouter does all three; they
// are read where they are present and never required. An answer with no usable id is not a list, so
// an upstream that returns something else is not mistaken for a provider with no models.
func parseModels(raw []byte) ([]Listed, bool) {
	var body struct {
		Data []struct {
			ID            string          `json:"id"`
			Name          string          `json:"name"`
			ContextLength json.Number     `json:"context_length"`
			Pricing       json.RawMessage `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || len(body.Data) == 0 {
		return nil, false
	}
	seen := map[string]bool{}
	out := make([]Listed, 0, len(body.Data))
	for _, d := range body.Data {
		id := strings.TrimSpace(d.ID)
		if id == "" || len(id) > 200 || seen[id] {
			continue
		}
		seen[id] = true
		m := Listed{ID: id, Name: shown(d.Name, id), PriceSource: SourceNone}
		if n, err := d.ContextLength.Int64(); err == nil && n > 0 && n <= 1<<31 {
			m.ContextLength = int(n)
		}
		if c, ok := providerPrice(d.Pricing); ok {
			m.Price, m.PriceSource = &c, "provider"
		}
		out = append(out, m)
	}
	return out, len(out) > 0
}

// shown keeps a display name only when it says more than the id does, and bounds it.
func shown(name, id string) string {
	name = strings.TrimSpace(name)
	if name == id || len(name) > 120 {
		return ""
	}
	return name
}

// providerPrice reads the price OpenRouter and some others report: dollars per token, as strings. It
// returns false for a missing, free or unreadable one, because a price the provider will not state is
// not a price of zero, and a model that reports zero is more often "see the provider" than free.
func providerPrice(raw json.RawMessage) (Card, bool) {
	if len(raw) == 0 {
		return Card{}, false
	}
	var p struct {
		Prompt          string `json:"prompt"`
		Completion      string `json:"completion"`
		InputCacheRead  string `json:"input_cache_read"`
		InputCacheWrite string `json:"input_cache_write"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return Card{}, false
	}
	in, err1 := strconv.ParseFloat(p.Prompt, 64)
	out, err2 := strconv.ParseFloat(p.Completion, 64)
	if err1 != nil || err2 != nil || !finite(in) || !finite(out) || in <= 0 || out < 0 {
		return Card{}, false
	}
	c := Card{Input: in * 1e6, Output: out * 1e6}
	if p.InputCacheRead != "" {
		if r, err := strconv.ParseFloat(p.InputCacheRead, 64); err == nil && finite(r) && r > 0 {
			c.CacheRead = r * 1e6
		}
	}
	if p.InputCacheWrite != "" {
		if w, err := strconv.ParseFloat(p.InputCacheWrite, 64); err == nil && finite(w) && w > 0 {
			c.CacheWrite = w * 1e6
		}
	}
	if c.Check() != nil {
		return Card{}, false
	}
	return c, true
}
