package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

func modelsAnswer(body string) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func listOf(tb testing.TB, s *site, providerID uint) (int, Listing, string) {
	tb.Helper()
	code, out := s.admin().send("GET", fmt.Sprintf("%s/providers/%d/models", base, providerID), nil)
	var l Listing
	if code == http.StatusOK {
		if err := json.Unmarshal([]byte(out), &l); err != nil {
			tb.Fatalf("the list is not JSON: %v\n%s", err, out)
		}
	}
	return code, l, out
}

func privateProvider(tb testing.TB, s *site, name string, kind Kind, url string) Provider {
	tb.Helper()
	p, err := s.rig.store.CreateProvider(bg, NewProvider{Name: name, Kind: kind, BaseURL: url, APIKey: liveKey, AllowPrivate: true}, "root")
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

func ids(l Listing) []string {
	out := make([]string, 0, len(l.Models))
	for _, m := range l.Models {
		out = append(out, m.ID)
	}
	return out
}

func TestTheModelsAProviderListsAreOffered(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, modelsAnswer(`{"data":[{"id":"zeta"},{"id":"alpha","name":"Alpha One","context_length":128000},{"id":"alpha"},{"id":""}]}`))
		p := privateProvider(t, s, "mine", KindCustom, up.URL+"/v1")
		code, l, out := listOf(t, s, p.ID)
		if code != http.StatusOK || l.Source != ListedLive || l.Note != "" {
			t.Fatalf("%d %s", code, out)
		}
		if got := strings.Join(ids(l), ","); got != "alpha,zeta" {
			t.Errorf("the models are %q, want the two named ones once each and sorted", got)
		}
		if l.Models[0].Name != "Alpha One" || l.Models[0].ContextLength != 128000 {
			t.Errorf("the provider's name and context length were dropped: %+v", l.Models[0])
		}
		if up.paths[0] != "/v1/models" {
			t.Errorf("the provider was asked at %q", up.paths[0])
		}
	})
}

func TestTheProvidersKeyIsSentToTheProviderAndNeverBackToTheAdministrator(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, modelsAnswer(`{"data":[{"id":"m"}]}`))
		p := privateProvider(t, s, "mine", KindCustom, up.URL+"/v1")
		_, _, out := listOf(t, s, p.ID)
		if up.auth[0] != "Bearer "+liveKey {
			t.Errorf("the provider was not given its key: %q", up.auth[0])
		}
		if strings.Contains(out, liveKey) || strings.Contains(out, "9f3a77c1") {
			t.Errorf("the key is in the answer: %s", out)
		}
	})
}

func TestAModelAProviderAlreadyServesIsMarkedAndSortedLast(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, modelsAnswer(`{"data":[{"id":"a"},{"id":"b"},{"id":"c"}]}`))
		p := privateProvider(t, s, "mine", KindCustom, up.URL+"/v1")
		if _, err := s.rig.store.CreateModel(bg, NewModel{ProviderID: p.ID, UpstreamModel: "a", Enabled: true, Price: cheap}, "root"); err != nil {
			t.Fatal(err)
		}
		_, l, _ := listOf(t, s, p.ID)
		if strings.Join(ids(l), ",") != "b,c,a" || !l.Models[2].Added || l.Models[0].Added {
			t.Errorf("the models are %+v, want the added one marked and last", l.Models)
		}
	})
}

// Each way a provider can fail to list its models is a different sentence, and each one falls back to the
// bundled list for the kind and says so. A fallback that said nothing would read as a live answer.
func TestAProviderThatCannotListItsModelsGivesTheBundledListAndSaysWhy(t *testing.T) {
	cases := []struct {
		name   string
		answer func(http.ResponseWriter, *http.Request, []byte)
		why    string
	}{
		{"it refuses the key", func(w http.ResponseWriter, _ *http.Request, _ []byte) { w.WriteHeader(401) }, "refused the key"},
		{"it has no such route", func(w http.ResponseWriter, _ *http.Request, _ []byte) { w.WriteHeader(404) }, "answered 404"},
		{"it answers an error", func(w http.ResponseWriter, _ *http.Request, _ []byte) { w.WriteHeader(500) }, "answered 500"},
		{"it answers something that is not a list", modelsAnswer(`<html>hello</html>`), "not in a form"},
		{"it answers an empty list", modelsAnswer(`{"data":[]}`), "not in a form"},
		{"it answers a list with no ids", modelsAnswer(`{"data":[{"name":"x"},{"id":" "}]}`), "not in a form"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eachSite(t, func(t *databasetest.Sub, s *site) {
				up := newUpstream(t, c.answer)
				p := privateProvider(t, s, "mine", KindOpenAI, up.URL+"/v1")
				code, l, out := listOf(t, s, p.ID)
				if code != http.StatusOK || l.Source != ListedCatalog || !strings.Contains(l.Note, c.why) {
					t.Fatalf("%d %s", code, out)
				}
				if len(l.Models) < 10 {
					t.Errorf("the bundled list for openai has %d models", len(l.Models))
				}
				for _, m := range l.Models {
					if m.Price == nil || m.PriceSource != SourceCatalog {
						t.Errorf("a bundled model has no catalog price: %+v", m)
					}
				}
			})
		})
	}
}

func TestAProviderThatCannotBeReachedGivesTheBundledList(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		// The server stays up and drops every connection, so no other listener can take the address and answer.
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}))
		defer dead.Close()
		p := privateProvider(t, s, "mine", KindGroq, dead.URL+"/v1")
		_, l, out := listOf(t, s, p.ID)
		if l.Source != ListedCatalog || !strings.Contains(l.Note, "could not be reached") || len(l.Models) == 0 {
			t.Errorf("%s", out)
		}
	})
}

// A kind with no bundled prices and a provider that cannot list is the one place the answer is empty,
// and it must say why, because an empty list with no reason reads as "this provider has no models".
func TestACustomProviderThatCannotListGivesAnEmptyListWithTheReason(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) { w.WriteHeader(404) })
		p := privateProvider(t, s, "mine", KindCustom, up.URL+"/v1")
		code, l, out := listOf(t, s, p.ID)
		if code != http.StatusOK || len(l.Models) != 0 || l.Source != ListedCatalog {
			t.Fatalf("%d %s", code, out)
		}
		if !strings.Contains(l.Note, "answered 404") || !strings.Contains(l.Note, "type the provider's name") {
			t.Errorf("the empty list does not say why: %q", l.Note)
		}
		if !strings.Contains(out, `"models":[]`) {
			t.Errorf("the list is not an empty array: %s", out)
		}
	})
}

func TestAProviderNotMarkedPrivateIsNotAskedForItsModelsAtAPrivateAddress(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, modelsAnswer(`{"data":[{"id":"m"}]}`))
		p := privateProvider(t, s, "mine", KindCustom, up.URL+"/v1")
		if err := s.rig.db.WithContext(bg).Table("gateway_providers").Where("id = ?", p.ID).Update("allow_private", false).Error; err != nil {
			t.Fatal(err)
		}
		_, l, out := listOf(t, s, p.ID)
		if up.count() != 0 {
			t.Errorf("a private address was reached (%d calls)", up.count())
		}
		if l.Source != ListedCatalog || !strings.Contains(l.Note, "could not be reached") {
			t.Errorf("%s", out)
		}
	})
}

func TestAProviderIsNeverFollowedThroughARedirectWhenItsModelsAreListed(t *testing.T) {
	var landed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		landed.Add(1)
		w.WriteHeader(200)
	}))
	defer target.Close()
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
		})
		p := privateProvider(t, s, "mine", KindOpenAI, up.URL+"/v1")
		_, l, _ := listOf(t, s, p.ID)
		if landed.Load() != 0 {
			t.Errorf("the provider's key followed a redirect (%d hits)", landed.Load())
		}
		if l.Source != ListedCatalog {
			t.Errorf("a redirect was taken for a list: %+v", l)
		}
	})
}

func TestAPriceTheProviderReportsIsOfferedButOnlyThePositiveOnes(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, modelsAnswer(`{"data":[
			{"id":"paid","pricing":{"prompt":"0.000003","completion":"0.000015","input_cache_read":"0.0000003","input_cache_write":"0.00000375"}},
			{"id":"embed","pricing":{"prompt":"0.0000001","completion":"0"}},
			{"id":"free","pricing":{"prompt":"0","completion":"0"}},
			{"id":"odd","pricing":{"prompt":"-1","completion":"x"}},
			{"id":"huge","pricing":{"prompt":"1","completion":"1"}},
			{"id":"none"}]}`))
		p := privateProvider(t, s, "or", KindOpenRouter, up.URL+"/v1")
		_, l, _ := listOf(t, s, p.ID)
		by := map[string]Listed{}
		for _, m := range l.Models {
			by[m.ID] = m
		}
		paid := by["paid"]
		if paid.Price == nil || paid.PriceSource != "provider" || paid.Price.Input < 2.99 || paid.Price.Input > 3.01 || paid.Price.Output < 14.99 || paid.Price.Output > 15.01 ||
			paid.Price.CacheRead < 0.29 || paid.Price.CacheRead > 0.31 || paid.Price.CacheWrite < 3.74 || paid.Price.CacheWrite > 3.76 {
			t.Errorf("the provider's price was not read as dollars per million: %+v", paid)
		}
		embed := by["embed"]
		if embed.Price == nil || embed.PriceSource != "provider" || embed.Price.Input < 0.09 || embed.Price.Input > 0.11 || embed.Price.Output != 0 {
			t.Errorf("an embedding model with zero completion rate was not priced: %+v", embed)
		}
		for _, id := range []string{"free", "odd", "huge", "none"} {
			if by[id].Price != nil || by[id].PriceSource != SourceNone {
				t.Errorf("%s was given a price it should not have: %+v", id, by[id])
			}
		}
	})
}

func TestACatalogPriceBeatsTheOneAProviderReports(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, modelsAnswer(`{"data":[{"id":"gpt-4o","pricing":{"prompt":"0.1","completion":"0.1"}}]}`))
		p := privateProvider(t, s, "mine", KindOpenAI, up.URL+"/v1")
		_, l, _ := listOf(t, s, p.ID)
		want, ok := Catalog(KindOpenAI, "gpt-4o")
		if !ok {
			t.Fatal("the catalog has no gpt-4o")
		}
		m := l.Models[0]
		if m.PriceSource != SourceCatalog || m.Price == nil || *m.Price != want {
			t.Errorf("%+v, want the catalog's %+v", m, want)
		}
	})
}

func TestListingAProvidersModelsNeedsAnAdministratorAndAnUnknownProviderIsNotFound(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, modelsAnswer(`{"data":[{"id":"m"}]}`))
		p := privateProvider(t, s, "mine", KindCustom, up.URL+"/v1")
		path := fmt.Sprintf("%s/providers/%d/models", base, p.ID)
		if code, _ := s.admin().send("GET", fmt.Sprintf("%s/providers/%d/models", base, p.ID+99), nil); code != http.StatusNotFound {
			t.Errorf("an unknown provider answered %d", code)
		}
		if code, _ := s.admin().send("GET", base+"/providers/0/models", nil); code != http.StatusNotFound {
			t.Errorf("provider 0 answered %d", code)
		}
		staff := s.browser().signIn("ana", "staff")
		if code, _ := staff.send("GET", path, nil); code != http.StatusForbidden {
			t.Errorf("a person who is not an administrator answered %d", code)
		}
		req, _ := http.NewRequest("GET", s.ts.URL+path, nil)
		resp, err := s.anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("an anonymous caller answered %d", resp.StatusCode)
		}
		if up.count() != 0 {
			t.Errorf("a refused caller made the server call the provider (%d calls)", up.count())
		}
	})
}

func TestAnOversizedListIsNotReadAndFallsBack(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		up := newUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			_, _ = w.Write([]byte(`{"data":[{"id":"m","name":"`))
			_, _ = w.Write([]byte(strings.Repeat("x", maxListBody+10)))
			_, _ = w.Write([]byte(`"}]}`))
		})
		p := privateProvider(t, s, "mine", KindOpenAI, up.URL+"/v1")
		_, l, _ := listOf(t, s, p.ID)
		if l.Source != ListedCatalog || !strings.Contains(l.Note, "could not be read") {
			t.Errorf("%+v", l.Note)
		}
	})
}
