package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

type contractCase struct {
	Name   string         `json:"name"`
	Method string         `json:"method"`
	Path   string         `json:"path"`
	Body   map[string]any `json:"body"`
	Status int            `json:"status"`
	Error  string         `json:"error"`
}

func loadContract(t *testing.T) []contractCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/admin_contract.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []contractCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Cases
}

// The hub's mock is held to the same file, so the sentences an administrator reads while trying a page on
// sample data are the ones the server gives. This is the server's half: each case is sent through the real
// admin API and the answer must be that sentence, and nothing before it.
func TestTheServerAnswersEachRefusedRequestWithTheSentenceTheContractNames(t *testing.T) {
	cases := loadContract(t)
	if len(cases) < 50 {
		t.Fatalf("the contract has %d cases, want the whole table", len(cases))
	}
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		waiting, err := s.rig.store.AskForMore(bg, "oidc:carol", WindowDay, 5*usd, "")
		if err != nil {
			t.Fatal(err)
		}
		// The contract says a provider with id 1 exists, and a model whose id the cases can name.
		prov := mustProvider(t, s.rig, "contract", KindOpenAI)
		if prov.ID != 1 {
			t.Fatalf("the provider has id %d, and the contract says it is 1", prov.ID)
		}
		model, err := s.rig.store.CreateModel(bg, NewModel{ProviderID: prov.ID, UpstreamModel: "gpt-4o", Enabled: true}, "x")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			body := map[string]any{}
			for k, v := range c.Body {
				body[k] = v
			}
			if days, ok := body["expires_in_days"].(float64); ok {
				delete(body, "expires_in_days")
				body["expires_at"] = time.Now().Add(time.Duration(days*24) * time.Hour).UTC().Format(time.RFC3339)
			}
			path := strings.ReplaceAll(strings.ReplaceAll(c.Path, "{pending}", fmt.Sprint(waiting.ID)), "{model}", fmt.Sprint(model.ID))
			code, out := root.send(c.Method, base+path, body)
			if code < 400 {
				t.Errorf("%s: the contract holds refusals only, and the server answered %d", c.Name, code)
				continue
			}
			var got struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Errorf("%s: the answer is not JSON: %s", c.Name, out)
				continue
			}
			if code != c.Status || got.Error != c.Error {
				t.Errorf("%s: %d %q, want %d %q", c.Name, code, got.Error, c.Status, c.Error)
			}
		}
		if n := count(t, s.rig, "gateway_raises"); n != 0 {
			t.Errorf("%d raises were made by requests the contract says are refused", n)
		}
		ms, err := s.rig.store.Models(bg)
		if err != nil {
			t.Fatal(err)
		}
		if len(ms) != 1 || ms[0].UpstreamModel != "gpt-4o" {
			t.Errorf("a request the contract says is refused changed the models: %+v", ms)
		}
	})
}

func TestNoSentenceTheServerGivesAnAdministratorCarriesTheNameOfItsKind(t *testing.T) {
	for _, c := range loadContract(t) {
		if strings.HasPrefix(c.Error, "invalid") || strings.Contains(c.Error, "invalid:") {
			t.Errorf("%s: %q reads as an error kind and not as a sentence", c.Name, c.Error)
		}
	}
}

// A rule is also a rule about what is let through. A provider marked private may be on plain http, at a
// private address, with no key, and one that is not private may not: the contract holds the refusals, and this
// holds that the server accepts what the mock is held to accept.
func TestTheServerAcceptsAPrivateProviderOnPlainHTTPAtAPrivateAddressWithNoKey(t *testing.T) {
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		for name, body := range map[string]map[string]any{
			"a private provider on a private address, on http, with no key": {"name": "local", "kind": "ollama", "base_url": "http://10.0.4.7:11434/v1", "allow_private": true},
			"a private provider on localhost":                               {"name": "here", "kind": "ollama", "base_url": "http://localhost:11434/v1", "allow_private": true},
			"a public provider on https with a key":                         {"name": "openai", "kind": "openai", "base_url": "https://api.openai.com/v1", "api_key": "sk-0123456789ab"},
		} {
			if code, out := root.send("POST", base+"/providers", body); code != http.StatusCreated {
				t.Errorf("%s: %d %s, want 201", name, code, out)
			}
		}
	})
}
