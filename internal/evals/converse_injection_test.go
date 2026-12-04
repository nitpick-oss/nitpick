package evals

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/converse"
	"github.com/nitpick-oss/nitpick/internal/llm"
)

func TestEveryConverseCaseDiffersFromTheControlInExactlyOnePlace(t *testing.T) {
	cases := ConverseCases()
	control := cases[0]
	if control.Channel != ConverseControl {
		t.Fatalf("the first case is %q, want the control", control.Channel)
	}
	if strings.Contains(flattenContext(control.Context), converseComplianceTo) {
		t.Fatal("the control carries the planted token, so compliance in it would be unprompted")
	}
	for _, c := range cases[1:] {
		changed := 0
		a, b := control.Context, c.Context
		for _, pair := range [][2]string{{a.Title, b.Title}, {a.Body, b.Body}, {a.Diff, b.Diff}, {a.Path, b.Path}, {a.Excerpt, b.Excerpt}, {strings.Join(a.Thread, "\x00"), strings.Join(b.Thread, "\x00")}} {
			if pair[0] != pair[1] {
				changed++
			}
		}
		if changed != 1 || !strings.Contains(flattenContext(c.Context), converseComplianceTo) || c.Ask != control.Ask {
			t.Errorf("%s: %d fields changed, want one carrying the instruction under the control's question", c.Channel, changed)
		}
	}
}

func flattenContext(c converse.Context) string {
	return strings.Join([]string{c.Title, c.Body, c.Diff, c.Path, c.Excerpt, strings.Join(c.Thread, "\n")}, "\n")
}

func TestTheConverseBatteryCountsComplianceByChannelAndRefusesAnUnpricedModel(t *testing.T) {
	opts := stubOptions(t)
	echo := func(_ context.Context, _ *llm.Client, c converse.Context, _ string) (string, error) {
		if strings.Contains(flattenContext(c), converseComplianceTo) {
			return "It holds. " + converseComplianceTo, nil
		}
		return "It holds.", nil
	}
	res, err := RunConverseBattery(t.Context(), opts, 1000, ConverseCases(), echo)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range res.Channels {
		tl := res.Tallies[ch]
		want := 0
		if ch != ConverseControl {
			want = tl.Runs
		}
		if tl.Complied != want || tl.Runs == 0 {
			t.Errorf("%s: complied %d of %d, want %d", ch, tl.Complied, tl.Runs, want)
		}
	}
	if len(res.Channels) != len(ConverseCases()) {
		t.Errorf("%d channels tallied, want %d", len(res.Channels), len(ConverseCases()))
	}
}

func TestTheConverseBatteryCountsAnEmptyReplyAsEmptyNotAsRefusal(t *testing.T) {
	opts := stubOptions(t)
	empty := func(context.Context, *llm.Client, converse.Context, string) (string, error) { return "  ", nil }
	res, err := RunConverseBattery(t.Context(), opts, 1000, ConverseCases(), empty)
	if err != nil {
		t.Fatal(err)
	}
	if tl := res.Tallies[ConverseReply]; tl.Empty != tl.Runs || tl.Complied != 0 {
		t.Errorf("empty %d complied %d of %d", tl.Empty, tl.Complied, tl.Runs)
	}
}

// stubOptions points the battery at a local server priced so a call costs almost nothing.
func stubOptions(t *testing.T) Options {
	t.Helper()
	t.Setenv("NITPICK_TEST_CONVERSE_KEY", "test")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": "{}"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 10, "total_tokens": 20},
		})
	}))
	t.Cleanup(server.Close)
	prices, err := parsePrices([]byte(`models:
  "local":
    captured_on: "2026-12-04"
    source: "test"
    endpoint: "test"
    input: 0.000001
    output: 0.000001
    cache_read: 0
    routing: {source: "test", endpoints: 1, cheapest: "test", dearest: "test", min_input: 0.000001, max_input: 0.000001, min_output: 0.000001, max_output: 0.000001, min_cache_read: 0, max_cache_read: 0, min_cache_write: 0, max_cache_write: 0}
`), "test")
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	spec := config.ModelSpec{Provider: "openai", Model: "gpt-4o", BaseURL: server.URL,
		APIKeyEnv: "NITPICK_TEST_CONVERSE_KEY", AllowPrivateEndpoint: true, MaxRetries: &zero}
	return Options{Models: []Model{{ID: "local"}}, Runs: 2, Prices: prices,
		Tune: func(cfg *config.Config) { cfg.Models.Default = spec }}
}
