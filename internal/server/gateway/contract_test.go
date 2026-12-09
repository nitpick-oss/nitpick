package gateway

import (
	"encoding/json"
	"fmt"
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
	if len(cases) < 20 {
		t.Fatalf("the contract has %d cases, want the whole table", len(cases))
	}
	eachSite(t, func(t *databasetest.Sub, s *site) {
		root := s.admin()
		waiting, err := s.rig.store.AskForMore(bg, "oidc:carol", WindowDay, 5*usd, "")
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
			path := strings.ReplaceAll(c.Path, "{pending}", fmt.Sprint(waiting.ID))
			code, out := root.send(c.Method, base+path, body)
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
	})
}

func TestNoSentenceTheServerGivesAnAdministratorCarriesTheNameOfItsKind(t *testing.T) {
	for _, c := range loadContract(t) {
		if strings.HasPrefix(c.Error, "invalid") || strings.Contains(c.Error, "invalid:") {
			t.Errorf("%s: %q reads as an error kind and not as a sentence", c.Name, c.Error)
		}
	}
}
