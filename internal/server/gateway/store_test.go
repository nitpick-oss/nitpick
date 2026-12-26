package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
)

var bg = context.Background()

func models() []any {
	return append(append(access.Models(), server.Models()...), Models()...)
}

const liveKey = "sk-live-9f3a77c1-THE-ADMINS-PROVIDER-KEY-7781"

func newSealer(t *testing.T, previous ...seal.Key) (*seal.Sealer, seal.Key) {
	t.Helper()
	text, err := seal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	k, err := seal.ParseKey(text)
	if err != nil {
		t.Fatal(err)
	}
	s, err := seal.New(k, previous...)
	if err != nil {
		t.Fatal(err)
	}
	return s, k
}

type rig struct {
	db    *database.DB
	acc   *access.Store
	store *Store
	key   seal.Key
}

func newRig(t *testing.T, db *database.DB) *rig {
	t.Helper()
	sealer, key := newSealer(t)
	acc := access.NewStore(db)
	st, err := NewStore(db, sealer, acc)
	if err != nil {
		t.Fatal(err)
	}
	// A test never reaches a provider's real address for its prices. One that needs a listing points
	// the provider at a stand-in and puts fetchListing back, as listed() does.
	st.listing.fetch = func(context.Context, providerRow) ([]Listed, string) {
		return nil, "the test has no network"
	}
	return &rig{db: db, acc: acc, store: st, key: key}
}

func eachRig(t *testing.T, fn func(t *databasetest.Sub, r *rig)) {
	t.Helper()
	databasetest.Each(t, models(), func(t *databasetest.Sub) { fn(t, newRig(t.T, t.DB)) })
}

func mustProvider(tb testing.TB, r *rig, name string, kind Kind) Provider {
	tb.Helper()
	p, err := r.store.CreateProvider(bg, NewProvider{Name: name, Kind: kind, BaseURL: SuggestedBaseURL(kind), APIKey: liveKey}, "password:root")
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

// everything the database holds for the gateway and the audit trail, as one string.
func dump(tb testing.TB, r *rig) string {
	tb.Helper()
	var b strings.Builder
	for _, table := range []string{"gateway_providers", "gateway_models", "audit_events"} {
		var rows []map[string]any
		if err := r.db.WithContext(bg).Table(table).Order("id").Find(&rows).Error; err != nil {
			tb.Fatal(err)
		}
		for _, row := range rows {
			// Sorted, so two dumps of the same data are the same string and can be compared.
			keys := make([]string, 0, len(row))
			for k := range row {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				v := row[k]
				if raw, ok := v.([]byte); ok {
					v = string(raw)
				}
				fmt.Fprintf(&b, "%s.%s=%v\n", table, k, v)
			}
		}
	}
	return b.String()
}

func events(tb testing.TB, r *rig) []access.Event {
	tb.Helper()
	got, _, err := r.acc.Events(bg, access.EventQuery{Limit: 200})
	if err != nil {
		tb.Fatal(err)
	}
	return got
}

func TestAProvidersKeyIsSealedInTheDatabaseAndInEveryAnswerAndEveryAuditEvent(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "openai-main", KindOpenAI)
		if !p.KeySet || p.KeyHint != liveKey[len(liveKey)-4:] || p.SealedUnder != r.key.ID() || p.NeedsRotation {
			t.Fatalf("provider = %+v", p)
		}
		got, err := r.store.OpenKey(bg, p.ID)
		if err != nil || got != liveKey {
			t.Fatalf("OpenKey = %q, %v, want the key back", got, err)
		}

		// Nothing the database holds, or any audit event, contains the key or most of it.
		all := dump(t, r)
		for _, leak := range []string{liveKey, liveKey[:20], liveKey[8:30]} {
			if strings.Contains(all, leak) {
				t.Errorf("the database or the audit trail contains %q", leak)
			}
		}
		if !strings.Contains(all, "v1."+r.key.ID()+".") {
			t.Error("the stored key is not in the sealed form")
		}

		// And no answer the admin API builds carries it.
		listed, _ := r.store.Providers(bg)
		raw, _ := json.Marshal(append(listed, p))
		for _, leak := range []string{liveKey, liveKey[:20], "v1." + r.key.ID()} {
			if strings.Contains(string(raw), leak) {
				t.Errorf("the provider JSON contains %q: %s", leak, raw)
			}
		}
		if es := events(t, r); len(es) == 0 || es[0].Action != "gateway.provider.create" || es[0].Actor != "password:root" || es[0].Outcome != "ok" {
			t.Errorf("audit = %+v", es)
		}
	})
}

func TestAShortKeyShowsNoHintBecauseFourCharactersWouldBeMostOfIt(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		short, err := r.store.CreateProvider(bg, NewProvider{Name: "short", Kind: KindOpenAI, BaseURL: SuggestedBaseURL(KindOpenAI), APIKey: "aaaaaaaaaaaa"}, "x")
		if err != nil || short.KeyHint != "" || !short.KeySet {
			t.Fatalf("a 12-character key: %+v %v, want a key set and no hint", short, err)
		}
		long := mustProvider(t, r, "long", KindOpenAI)
		if len(long.KeyHint) != 4 {
			t.Errorf("a long key's hint = %q, want 4 characters", long.KeyHint)
		}
	})
}

func TestAProviderIsRefusedForABadNameKindAddressOrKey(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		base := NewProvider{Name: "ok-name", Kind: KindOpenAI, BaseURL: "https://api.openai.com/v1", APIKey: liveKey}
		cases := map[string]func(*NewProvider){
			"an upper-case name":      func(p *NewProvider) { p.Name = "OpenAI" },
			"a name with a space":     func(p *NewProvider) { p.Name = "my provider" },
			"an empty name":           func(p *NewProvider) { p.Name = "" },
			"a long name":             func(p *NewProvider) { p.Name = strings.Repeat("a", 64) },
			"an unknown kind":         func(p *NewProvider) { p.Kind = "anthropic" },
			"plain http":              func(p *NewProvider) { p.BaseURL = "http://api.openai.com/v1" },
			"a private address":       func(p *NewProvider) { p.BaseURL = "https://10.0.0.5/v1" },
			"no base URL":             func(p *NewProvider) { p.BaseURL = "" },
			"no key":                  func(p *NewProvider) { p.APIKey = "" },
			"a key with a space":      func(p *NewProvider) { p.APIKey = "sk-live aaaaaaaaaaaa" },
			"a Bearer key":            func(p *NewProvider) { p.APIKey = "Bearer sk-live-aaaaaaaaaaaaaaaa" },
			"a key too short":         func(p *NewProvider) { p.APIKey = "short" },
			"a key with a newline":    func(p *NewProvider) { p.APIKey = "sk-live-aaaa\nbbbbbbbb" },
			"a key that is not ASCII": func(p *NewProvider) { p.APIKey = "sk-live-ключ-aaaaaaaa" },
		}
		for name, mutate := range cases {
			in := base
			mutate(&in)
			_, err := r.store.CreateProvider(bg, in, "x")
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: err = %v, want ErrInvalid", name, err)
				continue
			}
			if strings.Contains(err.Error(), in.APIKey) && in.APIKey != "" {
				t.Errorf("%s: the error repeats the key: %v", name, err)
			}
		}
		if ps, _ := r.store.Providers(bg); len(ps) != 0 {
			t.Errorf("a refused provider was kept: %+v", ps)
		}
	})
}

func TestAPrivateProviderNeedsNoKeyAndAPublicOneDoes(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		local, err := r.store.CreateProvider(bg, NewProvider{Name: "local", Kind: KindOllama, BaseURL: "http://localhost:11434/v1", AllowPrivate: true}, "x")
		if err != nil || local.KeySet || local.SealedUnder != "" || local.NeedsRotation {
			t.Fatalf("a keyless private provider: %+v %v", local, err)
		}
		if got, err := r.store.OpenKey(bg, local.ID); err != nil || got != "" {
			t.Errorf("OpenKey for a keyless provider = %q, %v, want empty and no error", got, err)
		}
		if _, err := r.store.CreateProvider(bg, NewProvider{Name: "cloud", Kind: KindOpenAI, BaseURL: SuggestedBaseURL(KindOpenAI)}, "x"); !errors.Is(err, ErrInvalid) {
			t.Errorf("a public provider with no key = %v, want ErrInvalid", err)
		}
	})
}

func TestTwoProvidersMayNotShareANameAndTheSecondIsAConflict(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		mustProvider(t, r, "dup", KindOpenAI)
		_, err := r.store.CreateProvider(bg, NewProvider{Name: "dup", Kind: KindGroq, BaseURL: SuggestedBaseURL(KindGroq), APIKey: liveKey}, "x")
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("a duplicate name = %v, want ErrConflict", err)
		}
	})
}

func TestUpdatingAProviderChangesOnlyWhatWasAskedAndSealsAReplacementKey(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "openai-main", KindOpenAI)
		off := false
		got, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{Enabled: &off}, "password:root")
		if err != nil || got.Enabled || got.BaseURL != p.BaseURL || got.KeyHint != p.KeyHint {
			t.Fatalf("disable = %+v %v", got, err)
		}
		if k, _ := r.store.OpenKey(bg, p.ID); k != liveKey {
			t.Errorf("disabling a provider changed its key to %q", k)
		}

		const next = "sk-live-REPLACEMENT-KEY-0000000000-abcd"
		got, err = r.store.UpdateProvider(bg, p.ID, ProviderPatch{APIKey: strPtr(next)}, "password:root")
		if err != nil || got.KeyHint != "abcd" {
			t.Fatalf("replace key = %+v %v", got, err)
		}
		if k, _ := r.store.OpenKey(bg, p.ID); k != next {
			t.Errorf("OpenKey = %q, want the replacement", k)
		}
		all := dump(t, r)
		if strings.Contains(all, liveKey) || strings.Contains(all, next) || strings.Contains(all, "REPLACEMENT") {
			t.Error("a key, old or new, is in the database or the audit trail")
		}

		moved, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{BaseURL: strPtr("https://eu.api.openai.com/v1/"), APIKey: strPtr(next)}, "password:root")
		if err != nil || moved.BaseURL != "https://eu.api.openai.com/v1" {
			t.Fatalf("move = %+v %v", moved, err)
		}

		var actions []string
		for _, e := range events(t, r) {
			actions = append(actions, e.Action+":"+e.Detail)
		}
		joined := strings.Join(actions, "|")
		for _, want := range []string{"gateway.provider.update:enabled=false", "gateway.provider.update:key", "gateway.provider.update:base_url"} {
			if !strings.Contains(joined, want) {
				t.Errorf("no audit event %q in %s", want, joined)
			}
		}
	})
}

func strPtr(s string) *string { return &s }

// OpenKey reads a provider's stored key as it is now. Only a test asks by id: a call opens the key
// its route carried.
func (s *Store) OpenKey(ctx context.Context, id uint) (string, error) {
	var row providerRow
	if err := s.db.WithContext(ctx).Where("id = ?", id).Take(&row).Error; err != nil {
		return "", err
	}
	return s.openKey(row.Name, row.SealedKey)
}

func TestAChangeThatChangesNothingWritesNoAuditEvent(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "quiet", KindOpenAI)
		before := len(events(t, r))
		on := true
		if _, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{Enabled: &on, BaseURL: strPtr(p.BaseURL)}, "x"); err != nil {
			t.Fatal(err)
		}
		if after := len(events(t, r)); after != before {
			t.Errorf("a no-op update wrote %d audit events", after-before)
		}
	})
}

func TestMarkingAProviderPublicWhileItsAddressIsPrivateIsRefusedAndChangesNothing(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		local, err := r.store.CreateProvider(bg, NewProvider{Name: "local", Kind: KindOllama, BaseURL: "http://localhost:11434/v1", AllowPrivate: true, APIKey: liveKey}, "x")
		if err != nil {
			t.Fatal(err)
		}
		no := false
		if _, err := r.store.UpdateProvider(bg, local.ID, ProviderPatch{AllowPrivate: &no}, "x"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("public with a private address = %v, want ErrInvalid", err)
		}
		again, _ := r.store.Providers(bg)
		if !again[0].AllowPrivate || again[0].BaseURL != "http://localhost:11434/v1" {
			t.Errorf("a refused update changed the provider: %+v", again[0])
		}
		// Taking the key from a provider that then loses its privacy would leave it keyless.
		keyless, _ := r.store.CreateProvider(bg, NewProvider{Name: "keyless", Kind: KindCustom, BaseURL: "http://10.0.0.5/v1", AllowPrivate: true}, "x")
		if _, err := r.store.UpdateProvider(bg, keyless.ID, ProviderPatch{AllowPrivate: &no, BaseURL: strPtr("https://api.example.com/v1")}, "x"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("a keyless provider made public = %v, want ErrInvalid (a public provider needs a key)", err)
		}
	})
}

func TestUpdatingOrDeletingWhatIsNotThereIsNotFound(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		on := true
		if _, err := r.store.UpdateProvider(bg, 999, ProviderPatch{Enabled: &on}, "x"); !errors.Is(err, ErrNotFound) {
			t.Errorf("update = %v", err)
		}
		if err := r.store.DeleteProvider(bg, 999, "x"); !errors.Is(err, ErrNotFound) {
			t.Errorf("delete = %v", err)
		}
		if _, err := r.store.UpdateModel(bg, 999, ModelPatch{Enabled: &on}, "x"); !errors.Is(err, ErrNotFound) {
			t.Errorf("update model = %v", err)
		}
		if err := r.store.DeleteModel(bg, 999, "x"); !errors.Is(err, ErrNotFound) {
			t.Errorf("delete model = %v", err)
		}
	})
}

func TestDeletingAProviderDeletesItsModelsAndLeavesOtherProvidersAlone(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		a := mustProvider(t, r, "a", KindOpenAI)
		b := mustProvider(t, r, "b", KindGroq)
		for _, in := range []NewModel{{ProviderID: a.ID, UpstreamModel: "gpt-4o", Enabled: true}, {ProviderID: a.ID, UpstreamModel: "gpt-4o-mini", Enabled: true}, {ProviderID: b.ID, UpstreamModel: "llama-3.3-70b-versatile", Enabled: true}} {
			if _, err := r.store.CreateModel(bg, in, "x"); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.store.DeleteProvider(bg, a.ID, "x"); err != nil {
			t.Fatal(err)
		}
		ms, _ := r.store.Models(bg)
		if len(ms) != 1 || ms[0].Provider != "b" {
			t.Fatalf("models after deleting a provider = %+v, want only b's", ms)
		}
		ps, _ := r.store.Providers(bg)
		if len(ps) != 1 || ps[0].Models != 1 {
			t.Fatalf("providers = %+v", ps)
		}
	})
}

func TestRotatingTheMasterKeyMovesEveryKeyAndKeepsThemReadable(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		oldSealer, oldKey := newSealer(t.T)
		acc := access.NewStore(t.DB)
		old, _ := NewStore(t.DB, oldSealer, acc)
		for i := range 3 {
			if _, err := old.CreateProvider(bg, NewProvider{Name: fmt.Sprintf("p%d", i), Kind: KindOpenAI, BaseURL: SuggestedBaseURL(KindOpenAI), APIKey: fmt.Sprintf("%s-%d", liveKey, i)}, "x"); err != nil {
				t.Fatal(err)
			}
		}
		keyless, _ := old.CreateProvider(bg, NewProvider{Name: "keyless", Kind: KindOllama, BaseURL: "http://localhost:11434/v1", AllowPrivate: true}, "x")

		newSealer, newKey := newSealer(t.T, oldKey)
		fresh, _ := NewStore(t.DB, newSealer, acc)
		ps, _ := fresh.Providers(bg)
		for _, p := range ps {
			if p.KeySet && !p.NeedsRotation {
				t.Errorf("%s was not reported as needing rotation", p.Name)
			}
		}
		moved, err := fresh.RotateKeys(bg, "operator")
		if err != nil || moved != 3 {
			t.Fatalf("RotateKeys = %d, %v, want 3 (the keyless provider is not a key)", moved, err)
		}
		ps, _ = fresh.Providers(bg)
		for _, p := range ps {
			if p.NeedsRotation || (p.KeySet && p.SealedUnder != newKey.ID()) {
				t.Errorf("%s is still under the old key: %+v", p.Name, p)
			}
		}
		// The old key is no longer needed: a store that holds only the new one reads every key.
		onlyNew, _ := seal.New(newKey)
		readsNew, _ := NewStore(t.DB, onlyNew, acc)
		for i, p := range ps[:3] {
			if got, err := readsNew.OpenKey(bg, p.ID); err != nil || got != fmt.Sprintf("%s-%d", liveKey, i) {
				t.Errorf("%s after rotation = %q, %v", p.Name, got, err)
			}
		}
		if got, err := readsNew.OpenKey(bg, keyless.ID); err != nil || got != "" {
			t.Errorf("the keyless provider = %q, %v", got, err)
		}
		if again, err := fresh.RotateKeys(bg, "operator"); err != nil || again != 0 {
			t.Errorf("a second rotation = %d, %v, want 0", again, err)
		}
	})
}

func TestARotationThatCannotOpenOneKeyLeavesEveryRowAsItWas(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		oldSealer, oldKey := newSealer(t.T)
		acc := access.NewStore(t.DB)
		old, _ := NewStore(t.DB, oldSealer, acc)
		for i := range 3 {
			if _, err := old.CreateProvider(bg, NewProvider{Name: fmt.Sprintf("p%d", i), Kind: KindOpenAI, BaseURL: SuggestedBaseURL(KindOpenAI), APIKey: fmt.Sprintf("%s-%d", liveKey, i)}, "x"); err != nil {
				t.Fatal(err)
			}
		}
		// The last row is sealed under a key the new sealer was never given.
		strangerSealer, _ := newSealer(t.T)
		stranger, _ := strangerSealer.Seal(providerPurpose("p2"), []byte("sk-from-another-master-key"))
		if err := t.DB.WithContext(bg).Model(&providerRow{}).Where("name = ?", "p2").Update("sealed_key", stranger).Error; err != nil {
			t.Fatal(err)
		}

		newSealer, _ := newSealer(t.T, oldKey)
		fresh, _ := NewStore(t.DB, newSealer, acc)
		before := dump(t, &rig{db: t.DB})
		if _, err := fresh.RotateKeys(bg, "operator"); err == nil || !strings.Contains(err.Error(), "p2") {
			t.Fatalf("RotateKeys = %v, want an error naming p2", err)
		}
		if after := dump(t, &rig{db: t.DB}); after != before {
			t.Error("a failed rotation changed some rows: it must be all or none")
		}
	})
}

func TestAModelGetsTheCatalogsPriceAnAdminsPriceOrNoneAndOnlyAPricedOneIsCallable(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		openai := mustProvider(t, r, "openai-main", KindOpenAI)
		router := mustProvider(t, r, "router", KindOpenRouter)

		cat, err := r.store.CreateModel(bg, NewModel{ProviderID: openai.ID, UpstreamModel: "gpt-4o", Enabled: true}, "x")
		if err != nil {
			t.Fatal(err)
		}
		if cat.Alias != "openai:gpt-4o" || cat.Effective.Source != SourceCatalog || cat.Effective.Card.Input != 2.50 || cat.Price != nil || cat.Catalog == nil || !cat.Callable {
			t.Errorf("a catalog model = %+v", cat)
		}

		none, err := r.store.CreateModel(bg, NewModel{ProviderID: router.ID, UpstreamModel: "Acme/Unpriced-Model-1", Enabled: true}, "x")
		if err != nil {
			t.Fatal(err)
		}
		if none.Alias != "openrouter:acme/unpriced-model-1" || none.UpstreamModel != "Acme/Unpriced-Model-1" {
			t.Errorf("the alias is lower-case and the upstream name keeps its case: %+v", none)
		}
		if none.Effective.Source != SourceNone || none.Effective.Card != nil || none.Callable {
			t.Errorf("an unpriced model = %+v, want it not callable: a cap cannot count what it cannot price", none)
		}

		priced, err := r.store.UpdateModel(bg, none.ID, ModelPatch{Price: &Card{Input: 0.1, Output: 0.4}}, "x")
		if err != nil || priced.Effective.Source != SourceAdmin || !priced.Callable || priced.Price.Output != 0.4 {
			t.Fatalf("after pricing = %+v %v", priced, err)
		}

		// The admin's card beats the catalog's, and the catalog's stays visible beside it.
		over, err := r.store.UpdateModel(bg, cat.ID, ModelPatch{Price: &Card{Input: 1.0, Output: 4.0}}, "x")
		if err != nil || over.Effective.Source != SourceAdmin || over.Effective.Card.Input != 1.0 || over.Catalog == nil || over.Catalog.Input != 2.50 {
			t.Fatalf("an override = %+v %v", over, err)
		}
		back, err := r.store.UpdateModel(bg, cat.ID, ModelPatch{ClearPrice: true}, "x")
		if err != nil || back.Effective.Source != SourceCatalog || back.Price != nil {
			t.Fatalf("clearing the override = %+v %v", back, err)
		}

		// A disabled provider or model is not callable even with a price.
		off := false
		if m, _ := r.store.UpdateModel(bg, cat.ID, ModelPatch{Enabled: &off}, "x"); m.Callable {
			t.Error("a disabled model is callable")
		}
		on := true
		_, _ = r.store.UpdateModel(bg, cat.ID, ModelPatch{Enabled: &on}, "x")
		_, _ = r.store.UpdateProvider(bg, openai.ID, ProviderPatch{Enabled: &off}, "x")
		ms, _ := r.store.Models(bg)
		for _, m := range ms {
			if m.Provider == "openai-main" && m.Callable {
				t.Errorf("a model of a disabled provider is callable: %+v", m)
			}
		}
	})
}

func TestAnExplicitZeroPriceIsKeptAsAZeroPriceAndNotAsNoPrice(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		local, _ := r.store.CreateProvider(bg, NewProvider{Name: "local", Kind: KindOllama, BaseURL: "http://localhost:11434/v1", AllowPrivate: true}, "x")
		m, err := r.store.CreateModel(bg, NewModel{ProviderID: local.ID, UpstreamModel: "llama3", Enabled: true, Price: &Card{}}, "x")
		if err != nil || m.Effective.Source != SourceAdmin || m.Effective.Card == nil || !m.Callable {
			t.Fatalf("a zero-priced model = %+v %v", m, err)
		}
		ms, _ := r.store.Models(bg)
		if ms[0].Price == nil || ms[0].Price.Input != 0 {
			t.Errorf("the zero price was lost on the way through the database: %+v", ms[0].Price)
		}
	})
}

func TestTwoAliasesThatDifferOnlyInCaseAreOneAliasOnBothEngines(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "openai-main", KindOpenAI)
		if _, err := r.store.CreateModel(bg, NewModel{ProviderID: p.ID, Alias: "Fast", UpstreamModel: "gpt-4o-mini", Enabled: true}, "x"); err != nil {
			t.Fatal(err)
		}
		_, err := r.store.CreateModel(bg, NewModel{ProviderID: p.ID, Alias: "FAST", UpstreamModel: "gpt-4o", Enabled: true}, "x")
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("FAST after Fast = %v, want ErrConflict: Postgres and MySQL must agree", err)
		}
	})
}

func TestAModelIsRefusedForABadAliasUpstreamPriceOrLimit(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "openai-main", KindOpenAI)
		ten := 10
		zero, huge := 0, 99_999_999
		for name, in := range map[string]NewModel{
			"no upstream":         {ProviderID: p.ID, UpstreamModel: "", Enabled: true},
			"a control character": {ProviderID: p.ID, UpstreamModel: "gpt\n4o", Enabled: true},
			"a space in alias":    {ProviderID: p.ID, Alias: "my model", UpstreamModel: "gpt-4o", Enabled: true},
			"an alias with a ?":   {ProviderID: p.ID, Alias: "m?x", UpstreamModel: "gpt-4o", Enabled: true},
			"no such provider":    {ProviderID: 999, UpstreamModel: "gpt-4o", Enabled: true},
			"a negative price":    {ProviderID: p.ID, UpstreamModel: "gpt-4o", Enabled: true, Price: &Card{Input: -1, Output: 1}},
			"a zero token limit":  {ProviderID: p.ID, UpstreamModel: "gpt-4o", Enabled: true, MaxOutputTokens: &zero},
			"a huge token limit":  {ProviderID: p.ID, UpstreamModel: "gpt-4o", Enabled: true, MaxOutputTokens: &huge},
		} {
			if _, err := r.store.CreateModel(bg, in, "x"); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: err = %v, want ErrInvalid", name, err)
			}
		}
		if _, err := r.store.CreateModel(bg, NewModel{ProviderID: p.ID, UpstreamModel: "gpt-4o", Enabled: true, MaxOutputTokens: &ten}, "x"); err != nil {
			t.Errorf("a good model was refused: %v", err)
		}
		if ms, _ := r.store.Models(bg); len(ms) != 1 {
			t.Errorf("refused models were kept: %d models", len(ms))
		}
	})
}

func TestAModelPatchRefusesAContradictionAndKeepsWhatItDoesNotMention(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "openai-main", KindOpenAI)
		five := 5
		m, _ := r.store.CreateModel(bg, NewModel{ProviderID: p.ID, UpstreamModel: "gpt-4o", Enabled: true, Price: &Card{Input: 1, Output: 2}, MaxOutputTokens: &five}, "x")
		if _, err := r.store.UpdateModel(bg, m.ID, ModelPatch{Price: &Card{Input: 1, Output: 1}, ClearPrice: true}, "x"); !errors.Is(err, ErrInvalid) {
			t.Errorf("a price and a clear together = %v", err)
		}
		if _, err := r.store.UpdateModel(bg, m.ID, ModelPatch{MaxOutputTokens: &five, ClearMaxOutput: true}, "x"); !errors.Is(err, ErrInvalid) {
			t.Errorf("a limit and a clear together = %v", err)
		}
		off := false
		got, err := r.store.UpdateModel(bg, m.ID, ModelPatch{Enabled: &off}, "x")
		if err != nil || got.Enabled || got.Price == nil || got.Price.Input != 1 || got.MaxOutputTokens == nil || *got.MaxOutputTokens != 5 {
			t.Fatalf("a patch that names only enabled changed other fields: %+v %v", got, err)
		}
		cleared, _ := r.store.UpdateModel(bg, m.ID, ModelPatch{ClearMaxOutput: true}, "x")
		if cleared.MaxOutputTokens != nil {
			t.Errorf("the limit was not cleared: %v", *cleared.MaxOutputTokens)
		}
	})
}

func TestDeletingAModelRemovesItAndTheAuditTrailKeepsWhoDidIt(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := mustProvider(t, r, "openai-main", KindOpenAI)
		m, _ := r.store.CreateModel(bg, NewModel{ProviderID: p.ID, UpstreamModel: "gpt-4o", Enabled: true}, "x")
		if err := r.store.DeleteModel(bg, m.ID, "password:root"); err != nil {
			t.Fatal(err)
		}
		if ms, _ := r.store.Models(bg); len(ms) != 0 {
			t.Errorf("the model is still there: %+v", ms)
		}
		var found bool
		for _, e := range events(t, r) {
			if e.Action == "gateway.model.delete" && e.Target == "openai:gpt-4o" && e.Actor == "password:root" {
				found = true
			}
		}
		if !found {
			t.Error("no audit event for the deletion")
		}
	})
}

func TestTheStoreIsHealthyWithAWorkingKeyAndSaysSoOnlyThen(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		if err := r.store.Health(bg); err != nil {
			t.Fatalf("Health = %v", err)
		}
		if _, err := NewStore(nil, r.store.sealer, nil); err == nil {
			t.Error("a store with no database was made")
		}
		if _, err := NewStore(r.db, nil, nil); err == nil {
			t.Error("a store with no sealer was made")
		}
	})
}

func TestASealedKeyCopiedToAnotherProvidersRowDoesNotOpenThere(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		a, err := r.store.CreateProvider(bg, NewProvider{Name: "a", Kind: KindOpenAI, BaseURL: SuggestedBaseURL(KindOpenAI), APIKey: liveKey + "-a"}, "x")
		if err != nil {
			t.Fatal(err)
		}
		b := mustProvider(t, r, "b", KindOpenAI)
		var rowA providerRow
		if err := r.db.WithContext(bg).First(&rowA, "id = ?", a.ID).Error; err != nil {
			t.Fatal(err)
		}
		// Someone with write access to the table, and no master key, copies one provider's
		// sealed key over another's. The second provider must not start answering with the first's key.
		if err := r.db.WithContext(bg).Model(&providerRow{}).Where("id = ?", b.ID).Update("sealed_key", rowA.SealedKey).Error; err != nil {
			t.Fatal(err)
		}
		got, err := r.store.OpenKey(bg, b.ID)
		if err == nil || got != "" {
			t.Fatalf("a key copied between rows opened as %q, %v", got, err)
		}
		if strings.Contains(err.Error(), liveKey) {
			t.Errorf("the error repeats a key: %v", err)
		}
		if k, err := r.store.OpenKey(bg, a.ID); err != nil || k != liveKey+"-a" {
			t.Errorf("the original no longer opens: %q %v", k, err)
		}
	})
}

func TestProvidersSealedUnderAnUnknownKeyAreListedByName(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		acc := access.NewStore(t.DB)
		otherSealer, otherKey := newSealer(t.T)
		other, _ := NewStore(t.DB, otherSealer, acc)
		for _, n := range []string{"p1", "p2"} {
			if _, err := other.CreateProvider(bg, NewProvider{Name: n, Kind: KindOpenAI, BaseURL: SuggestedBaseURL(KindOpenAI), APIKey: liveKey}, "x"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := other.CreateProvider(bg, NewProvider{Name: "local", Kind: KindOllama, BaseURL: "http://localhost:11434/v1", AllowPrivate: true}, "x"); err != nil {
			t.Fatal(err)
		}
		mine, _ := newSealer(t.T)
		st, _ := NewStore(t.DB, mine, acc)
		lost, err := st.Unreadable(bg)
		if err != nil || len(lost) != 2 || !strings.Contains(lost[0], "p1") || !strings.Contains(lost[1], "p2") || !strings.Contains(lost[0], otherKey.ID()) {
			t.Fatalf("Unreadable = %v, %v, want p1 and p2 with the key id, and not the keyless provider", lost, err)
		}
		if ok, _ := other.Unreadable(bg); len(ok) != 0 {
			t.Errorf("the store that holds the key reported %v", ok)
		}
	})
}
