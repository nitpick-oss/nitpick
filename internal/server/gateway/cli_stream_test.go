package gateway

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/llm"
	llms "github.com/nocturnium/llm-go-sdk/v6"
)

// gapRecorder sits between the caller and the gateway the way a proxy does, and notes when each piece of the
// answer arrived. A proxy closes a response that has been silent for its limit, so the longest gap between
// two pieces is the number that decides whether it would have.
type gapRecorder struct {
	mu    sync.Mutex
	times []time.Time
}

func (g *gapRecorder) longestGap(from time.Time) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	last, longest := from, time.Duration(0)
	for _, at := range g.times {
		if d := at.Sub(last); d > longest {
			longest = d
		}
		last = at
	}
	return longest
}

func newGapProxy(tb testing.TB, target string, via http.RoundTripper) (*httptest.Server, *gapRecorder) {
	tb.Helper()
	u, err := url.Parse(target)
	if err != nil {
		tb.Fatal(err)
	}
	rec := &gapRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := http.NewRequestWithContext(r.Context(), r.Method, u.String()+r.URL.Path, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out.Header = r.Header.Clone()
		resp, err := via.RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				rec.mu.Lock()
				rec.times = append(rec.times, time.Now())
				rec.mu.Unlock()
				_, _ = w.Write(buf[:n])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			}
			if err != nil {
				return
			}
		}
	}))
	tb.Cleanup(srv.Close)
	return srv, rec
}

func TestTheRealClientGetsItsAnswerFromAModelThatReasonsInSilenceAndNoGapOutlastsAProxy(t *testing.T) {
	withKeepAlive(t, 40*time.Millisecond)
	const quiet = 700 * time.Millisecond
	eachGateway(t, quietThenAnswer(quiet), cheap, func(t *databasetest.Sub, g *gwSite) {
		proxy, rec := newGapProxy(t, g.ts.URL, g.anon.Transport)
		ctx := llm.WithGateway(t.Context(), llm.GatewayRoute{Server: proxy.URL, Token: g.secret})
		spec := config.ModelSpec{Provider: "nitpick", Model: gatewayModel, MaxTokens: 100}
		client, err := llm.BuildContext(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		resp, err := client.LLM.GenerateContent(ctx, []llms.Message{{Role: llms.RoleUser, Content: "think"}})
		if err != nil {
			t.Fatalf("a call to a model that reasons for %v: %v", quiet, err)
		}
		if resp.Content != "done" {
			t.Errorf("answer = %q, want the one the model gave after it had reasoned", resp.Content)
		}
		if resp.Usage.Cost == nil || *resp.Usage.Cost != 0.002 {
			t.Errorf("usage = %+v, want the 0.002 the gateway charged", resp.Usage)
		}
		if took := time.Since(start); took < quiet {
			t.Fatalf("the call took %v, so the model was not silent for %v and the test measured nothing", took, quiet)
		}
		if gap := rec.longestGap(start); gap > quiet/3 {
			t.Errorf("the longest silence on the connection was %v of a %v wait: a proxy with a limit under that would have cut it", gap, quiet)
		}
		// The client has what it asked for at [DONE], and the gateway settles as its handler ends.
		for deadline := time.Now().Add(5 * time.Second); count(t, g.rig, "gateway_ledger") == 0 && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
		rep, _ := g.rig.store.UsageReport(bg, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "")
		if rep.Calls != 1 || rep.TotalUSD != 0.002 || rep.Estimated != 0 {
			t.Errorf("ledger = %+v, want one call settled from its usage", rep)
		}
	})
}
