package gateway

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

var (
	defaultCard = &Card{Input: 0.3, Output: 0.9}
	ceilingCard = &Card{Input: 60, Output: 120}
)

// openProvider registers a pass-through provider of the given kind and fallback prices.
func openProvider(tb testing.TB, r *rig, name string, kind Kind, def, ceil *Card) Provider {
	tb.Helper()
	p, err := r.store.CreateProvider(bg, NewProvider{Name: name, Kind: kind, BaseURL: SuggestedBaseURL(kind), APIKey: liveKey,
		AllowAllModels: true, DefaultPrice: def, CeilingPrice: ceil}, "root")
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

func TestAPassThroughNameIsRoutedByItsProviderPrefixAndPricedByTheFirstRuleThatHasAPrice(t *testing.T) {
	cases := []struct {
		name         string
		kind         Kind
		model        string
		def, ceiling *Card
		wantSource   string
		wantCard     *Card
		wantErr      error
	}{
		{name: "the catalog wins over both fallbacks", kind: KindOpenAI, model: "gpt-4o", def: defaultCard, ceiling: ceilingCard,
			wantSource: SourceCatalog, wantCard: &Card{Input: 2.50, Output: 10, CacheRead: 1.25}},
		{name: "the default price wins over the ceiling", kind: KindOpenRouter, model: "acme/unpriced-model-1", def: defaultCard, ceiling: ceilingCard,
			wantSource: SourceProviderDefault, wantCard: defaultCard},
		{name: "the ceiling prices what nothing else does", kind: KindOpenRouter, model: "acme/unpriced-model-1", ceiling: ceilingCard,
			wantSource: SourceCeiling, wantCard: ceilingCard},
		{name: "no price at all refuses the call", kind: KindOpenRouter, model: "acme/unpriced-model-1", wantErr: ErrUnpriced},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eachRig(t, func(t *databasetest.Sub, r *rig) {
				p := openProvider(t, r, "gw", tc.kind, tc.def, tc.ceiling)
				got, err := r.store.Resolve(bg, "gw/"+tc.model)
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
				if got.UpstreamModel != tc.model || got.ProviderID != p.ID || got.Alias != "gw/"+tc.model || got.MaxOutputTokens != 0 {
					t.Errorf("route = %+v, want upstream %q on provider %d", got, tc.model, p.ID)
				}
			})
		})
	}
}

func TestADefinedAliasWinsOverPassThroughEvenWhenItsNameLooksLikeAPrefix(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		open := openProvider(t, r, "gw", KindOpenRouter, defaultCard, nil)
		other := mustProvider(t, r, "other", KindOpenRouter)
		if _, err := r.store.CreateModel(bg, NewModel{ProviderID: other.ID, Alias: "gw/qwen", UpstreamModel: "real-upstream", Enabled: true, Price: &Card{Input: 5, Output: 6}}, "root"); err != nil {
			t.Fatal(err)
		}
		got, err := r.store.Resolve(bg, "gw/qwen")
		if err != nil {
			t.Fatal(err)
		}
		if got.ProviderID != other.ID || got.UpstreamModel != "real-upstream" || got.PriceSource != SourceAdmin {
			t.Errorf("route = %+v, want the defined model on provider %d and not pass-through on %d", got, other.ID, open.ID)
		}
	})
}

func TestAPassThroughNameWithNoMatchingPrefixIsNoSuchModel(t *testing.T) {
	cases := []struct{ name, model string }{
		{"a bare name has no prefix", "qwen3.8-27b"},
		{"a prefix that names no provider", "nobody/qwen"},
		{"a prefix with nothing after it", "gw/"},
		{"a provider that does not allow all models", "closed/qwen"},
		{"an upstream with a control character", "gw/qw\nen"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eachRig(t, func(t *databasetest.Sub, r *rig) {
				openProvider(t, r, "gw", KindOpenRouter, defaultCard, nil)
				mustProvider(t, r, "closed", KindOpenRouter)
				if _, err := r.store.Resolve(bg, tc.model); !errors.Is(err, ErrNoSuchModel) {
					t.Errorf("err = %v, want ErrNoSuchModel", err)
				}
			})
		})
	}
}

func TestAPassThroughProviderThatIsTurnedOffIsModelOffAndTurningOffAllowAllModelsIsNoSuchModel(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		p := openProvider(t, r, "gw", KindOpenRouter, defaultCard, nil)
		off, on := false, true
		if _, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{Enabled: &off}, "root"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.Resolve(bg, "gw/qwen"); !errors.Is(err, ErrModelOff) {
			t.Errorf("a provider that is off: err = %v, want ErrModelOff", err)
		}
		if _, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{Enabled: &on, AllowAllModels: &off}, "root"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.Resolve(bg, "gw/qwen"); !errors.Is(err, ErrNoSuchModel) {
			t.Errorf("pass-through off: err = %v, want ErrNoSuchModel", err)
		}
	})
}

func TestAPassThroughUpstreamKeepsTheCallersCaseWhileThePrefixIsMatchedWithoutIt(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		openProvider(t, r, "gw", KindOpenRouter, defaultCard, nil)
		got, err := r.store.Resolve(bg, "  GW/Z-AI/GLM-5.3-Flash ")
		if err != nil {
			t.Fatal(err)
		}
		if got.UpstreamModel != "Z-AI/GLM-5.3-Flash" || got.Alias != "gw/z-ai/glm-5.3-flash" {
			t.Errorf("route = %+v", got)
		}
	})
}

func TestProviderFallbackPricesAreCheckedStoredPatchedAndCleared(t *testing.T) {
	eachRig(t, func(t *databasetest.Sub, r *rig) {
		bad := &Card{Input: -1, Output: 1}
		if _, err := r.store.CreateProvider(bg, NewProvider{Name: "gw", Kind: KindOpenRouter, BaseURL: SuggestedBaseURL(KindOpenRouter), APIKey: liveKey, DefaultPrice: bad}, "root"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("a negative default price: err = %v, want ErrInvalid", err)
		}
		p := openProvider(t, r, "gw", KindOpenRouter, defaultCard, nil)
		if !p.AllowAll || p.DefaultPrice == nil || *p.DefaultPrice != *defaultCard || p.CeilingPrice != nil {
			t.Fatalf("created = %+v", p)
		}
		if _, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{CeilingPrice: bad}, "root"); !errors.Is(err, ErrInvalid) {
			t.Errorf("a negative ceiling: err = %v, want ErrInvalid", err)
		}
		p, err := r.store.UpdateProvider(bg, p.ID, ProviderPatch{CeilingPrice: ceilingCard, ClearDefaultPrice: true}, "root")
		if err != nil || p.DefaultPrice != nil || p.CeilingPrice == nil || *p.CeilingPrice != *ceilingCard {
			t.Fatalf("patched = %+v %v", p, err)
		}
		got, err := r.store.Resolve(bg, "gw/qwen")
		if err != nil || got.PriceSource != SourceCeiling {
			t.Errorf("after clearing the default, route = %+v %v, want the ceiling", got, err)
		}
	})
}

func TestTheModelListingNamesPassThroughProvidersButNeverAPassThroughModel(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		open := openProvider(t, g.rig, "gw", KindOpenRouter, defaultCard, nil)
		off := openProvider(t, g.rig, "gw-off", KindOpenRouter, defaultCard, nil)
		no := false
		if _, err := g.rig.store.UpdateProvider(bg, off.ID, ProviderPatch{Enabled: &no}, "root"); err != nil {
			t.Fatal(err)
		}
		// A call through the prefix must not make its name appear in the listing either.
		g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"model": "gw/qwen/qwen3.8-27b"}))

		code, body, _ := g.send("GET", "/v1/gateway/models", g.secret, nil)
		if code != 200 {
			t.Fatalf("models = %d %s", code, body)
		}
		var out struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Open []PassThrough `json:"allow_all_models"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Data) != 1 || out.Data[0].ID != gatewayModel {
			t.Errorf("data = %+v, want only the defined %s", out.Data, gatewayModel)
		}
		if len(out.Open) != 1 || out.Open[0] != (PassThrough{Provider: open.Name, Prefix: "gw/"}) {
			t.Errorf("allow_all_models = %+v, want only the provider that is on", out.Open)
		}
		if strings.Contains(body, "qwen") {
			t.Errorf("the listing names a pass-through model: %s", body)
		}
	})
}

func TestAPassThroughCallIsForwardedUnderTheUpstreamNameAndLedgeredWithTheRuleThatPricedIt(t *testing.T) {
	cases := []struct {
		name       string
		def, ceil  *Card
		wantSource string
		wantUSD    float64
	}{
		// 1000 input and 500 output tokens: default 0.3 and 0.9, ceiling 60 and 120, per million.
		{"default price", defaultCard, nil, SourceProviderDefault, 0.00075},
		{"ceiling", nil, ceilingCard, SourceCeiling, 0.12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eachGateway(t, answers(1000, 500, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
				in := NewProvider{Name: "gw", Kind: KindCustom, BaseURL: g.up.URL + "/v1", APIKey: liveKey, AllowPrivate: true,
					AllowAllModels: true, DefaultPrice: tc.def, CeilingPrice: tc.ceil}
				if _, err := g.rig.store.CreateProvider(bg, in, "root"); err != nil {
					t.Fatal(err)
				}
				code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"model": "gw/some/new-model"}))
				if code != 200 {
					t.Fatalf("chat = %d %s", code, body)
				}
				var sent map[string]any
				_ = json.Unmarshal([]byte(g.up.bodies[0]), &sent)
				if sent["model"] != "some/new-model" {
					t.Errorf("the upstream was sent model %v, want some/new-model", sent["model"])
				}
				var src string
				g.rig.db.WithContext(bg).Table("gateway_ledger").Select("price_source").Scan(&src)
				if src != tc.wantSource {
					t.Errorf("price source = %q, want %q", src, tc.wantSource)
				}
				rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
				if rep.TotalUSD != tc.wantUSD {
					t.Errorf("charged $%v, want $%v", rep.TotalUSD, tc.wantUSD)
				}
			})
		})
	}
}

func TestAPassThroughCallWithNoPriceIsRefusedAs403AndNeverReachesTheProvider(t *testing.T) {
	eachGateway(t, answers(10, 10, ""), cheap, func(t *databasetest.Sub, g *gwSite) {
		openProvider(t, g.rig, "gw", KindOpenRouter, nil, nil)
		code, body, _ := g.post("/v1/gateway/chat/completions", g.secret, chatBody("x", map[string]any{"model": "gw/acme/unpriced-model-1"}))
		if code != 403 || !strings.Contains(body, `"model_unpriced"`) {
			t.Errorf("an unpriced pass-through call = %d %s", code, body)
		}
		if g.up.count() != 0 {
			t.Errorf("a refused call reached the provider %d times", g.up.count())
		}
	})
}

func TestAPassThroughNameWrittenWithAColonIsRoutedLikeOneWrittenWithASlash(t *testing.T) {
	for _, tc := range []struct{ asked, upstream string }{
		{"gw:qwen/qwen3.8-27b:free", "qwen/qwen3.8-27b:free"},
		{"gw:qwen/qwen3.8-27b", "qwen/qwen3.8-27b"},
		{"gw/qwen/qwen3.8-27b", "qwen/qwen3.8-27b"},
		{"GW:Z-AI/GLM-5.3-Flash", "Z-AI/GLM-5.3-Flash"},
		{"gw:llama3:8b", "llama3:8b"},
	} {
		t.Run(tc.asked, func(t *testing.T) {
			eachRig(t, func(t *databasetest.Sub, r *rig) {
				kind := KindOpenRouter
				if strings.Contains(tc.asked, "llama3") {
					kind = KindTogether // a colon is only part of the name where it is not a variant
				}
				p := openProvider(t, r, "gw", kind, defaultCard, nil)
				got, err := r.store.Resolve(bg, tc.asked)
				if err != nil {
					t.Fatal(err)
				}
				if got.UpstreamModel != tc.upstream || got.ProviderID != p.ID {
					t.Errorf("route = %+v, want upstream %q on provider %d", got, tc.upstream, p.ID)
				}
			})
		})
	}
	for _, asked := range []string{"gw", "gw:", "gw/", ":model", "other:model"} {
		eachRig(t, func(t *databasetest.Sub, r *rig) {
			openProvider(t, r, "gw", KindOpenRouter, defaultCard, nil)
			if _, err := r.store.Resolve(bg, asked); !errors.Is(err, ErrNoSuchModel) {
				t.Errorf("Resolve(%q) err = %v, want ErrNoSuchModel", asked, err)
			}
		})
	}
}
