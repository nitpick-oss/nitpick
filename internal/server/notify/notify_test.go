package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
)

func testSealer(t *testing.T) *seal.Sealer {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 1)
	}
	k, err := seal.NewKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	s, err := seal.New(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestValidateTargetURLBlocksPrivateAndNonHTTPSAddresses(t *testing.T) {
	bad := []string{
		"",
		"http://hooks.example.com/notify",
		"https://user:pass@hooks.example.com/notify",
		"https://localhost/hook",
		"https://127.0.0.1/hook",
		"https://169.254.169.254/latest/meta-data",
		"https://10.0.0.5/hook",
		"https://service.default.svc/hook",
		"https://internal.cluster.local/hook",
	}
	for _, u := range bad {
		if err := ValidateTargetURL(u, false); !errors.Is(err, ErrInvalid) {
			t.Errorf("ValidateTargetURL(%q) = %v, want ErrInvalid", u, err)
		}
	}
	if err := ValidateTargetURL("https://hooks.slack.com/services/T00/B00/XXX", false); err != nil {
		t.Errorf("valid HTTPS URL rejected: %v", err)
	}
}

func TestFormatPayloadSignPayloadMatchRepoAndSSRFClient(t *testing.T) {
	if !MatchRepo("", "acme/api") || !MatchRepo("acme/*", "ACME/web") || !MatchRepo("acme/api", "acme/api") {
		t.Error("expected matching repo filter to return true")
	}
	if MatchRepo("acme/*", "other/api") || MatchRepo("acme/api", "acme/web") {
		t.Error("expected non-matching repo filter to return false")
	}

	body := []byte(`{"event":"review.high_risk"}`)
	sig1 := SignPayload("secret-a", 1700000000, body)
	sig2 := SignPayload("secret-b", 1700000000, body)
	if !strings.HasPrefix(sig1, "sha256=") || len(sig1) != len("sha256=")+64 || sig1 == sig2 {
		t.Fatalf("unexpected signatures: %q vs %q", sig1, sig2)
	}

	ev := Event{Type: EventReviewHighRisk, Repo: "acme/api", Title: "Critical finding", Summary: "1 critical", URL: "https://hub.example.com/ui/insights/reviews/r1"}
	for _, f := range Formats {
		raw, err := FormatPayload(f, ev)
		if err != nil {
			t.Fatalf("FormatPayload(%s): %v", f, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("FormatPayload(%s) invalid JSON: %v", f, err)
		}
	}

	// SSRF-hardened production client must refuse connecting to a local loopback test server.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	client := newSafeClient(false)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL, strings.NewReader("{}"))
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("production SSRF-hardened client connected to loopback httptest server")
	}
}

func TestStoreCRUDSealsSecretsAndRefusesSecretsWithoutMasterKey(t *testing.T) {
	sealer := testSealer(t)
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()

		// Without sealer, secret storage is refused while URL-only Slack target works.
		noSeal := NewStore(t.DB, nil)
		if _, err := noSeal.CreateTarget(ctx, TargetInput{
			Name:   "signed",
			Format: FormatWebhook,
			URL:    "https://hooks.example.com/a",
			Secret: "whsec_test_1234",
			Events: []string{EventReviewHighRisk},
		}, "admin"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected ErrInvalid when setting secret without sealer, got %v", err)
		}

		store := NewStore(t.DB, sealer)
		repoFilter := "acme/*"
		created, err := store.CreateTarget(ctx, TargetInput{
			Name:       "ops-webhook",
			Format:     FormatWebhook,
			URL:        "https://hooks.example.com/events",
			Secret:     "whsec_super_secret_9876",
			Events:     []string{EventReviewHighRisk, EventReviewIncomplete},
			RepoFilter: &repoFilter,
		}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if !created.SecretSet || created.SecretHint != "9876" || !created.Enabled {
			t.Fatalf("created = %+v", created)
		}
		if _, err := store.CreateTarget(ctx, TargetInput{
			Name:   "ops-webhook",
			Format: FormatSlack,
			URL:    "https://hooks.slack.com/services/a/b/c",
			Events: []string{EventReviewHighRisk},
		}, "alice"); !errors.Is(err, ErrDuplicateName) {
			t.Fatalf("duplicate name err = %v, want ErrDuplicateName", err)
		}

		disabled := false
		updated, err := store.UpdateTarget(ctx, created.ID, TargetInput{Name: "ops-webhook-2", URL: "https://hooks.example.com/events2", Enabled: &disabled})
		if err != nil || updated.Enabled || updated.RepoFilter != "acme/*" {
			t.Fatalf("updated = %+v, err = %v", updated, err)
		}
		if err := store.DeleteTarget(ctx, created.ID); err != nil {
			t.Fatalf("DeleteTarget: %v", err)
		}
	})
}

func TestDispatcherSignsWebhookDeliversFormatsAndRecordsDeliveries(t *testing.T) {
	var (
		mu       sync.Mutex
		received []struct {
			event string
			ts    string
			sig   string
			body  []byte
		}
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, struct {
			event string
			ts    string
			sig   string
			body  []byte
		}{
			event: r.Header.Get("X-Nitpick-Event"),
			ts:    r.Header.Get("X-Nitpick-Timestamp"),
			sig:   r.Header.Get("X-Nitpick-Signature-256"),
			body:  body,
		})
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer ts.Close()

	db := databasetest.One(t, Models())
	store := NewStore(db, testSealer(t))
	store.allowPrivate = true
	disp := NewDispatcher(store, nil)
	defer disp.Close()

	ctx := context.Background()
	const secret = "whsec_test_signing_key"
	rf := "acme/*"
	tgt, err := store.CreateTarget(ctx, TargetInput{
		Name:       "signed-json",
		Format:     FormatWebhook,
		URL:        ts.URL + "/hook",
		Secret:     secret,
		Events:     []string{EventReviewHighRisk},
		RepoFilter: &rf,
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	// Test delivery works synchronously and records a delivery entry.
	del, err := disp.SendTest(ctx, tgt.ID, "https://hub.example.com")
	if err != nil || !del.OK || del.StatusCode != http.StatusAccepted {
		t.Fatalf("SendTest = (%+v, %v)", del, err)
	}

	// Non-matching repo is ignored; matching repo is delivered asynchronously.
	disp.Emit(Event{Type: EventReviewHighRisk, Repo: "other/repo", Title: "Ignored"})
	disp.Emit(Event{Type: EventReviewHighRisk, Repo: "acme/api", Title: "High risk PR", Summary: "2 critical findings"})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 {
		t.Fatalf("received %d requests, want 2 (1 test + 1 matching emit)", len(received))
	}
	for i, r := range received {
		tsNum, err := strconv.ParseInt(r.ts, 10, 64)
		if err != nil {
			t.Fatalf("req %d invalid timestamp %q", i, r.ts)
		}
		wantSig := SignPayload(secret, tsNum, r.body)
		if r.sig != wantSig {
			t.Errorf("req %d sig = %q, want %q", i, r.sig, wantSig)
		}
	}

	// Verify Slack, Discord, and Teams payload formats marshal cleanly.
	ev := Event{Type: EventReviewIncomplete, Repo: "acme/api", Title: "Incomplete review", Summary: "2 files unread", URL: "https://hub.example.com/ui/insights/reviews/r1"}
	for _, f := range []string{FormatSlack, FormatDiscord, FormatTeams} {
		raw, err := FormatPayload(f, ev)
		if err != nil {
			t.Fatalf("FormatPayload(%s): %v", f, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("FormatPayload(%s) invalid JSON: %v", f, err)
		}
		if !strings.Contains(string(raw), "Incomplete review") {
			t.Errorf("FormatPayload(%s) missing title: %s", f, raw)
		}
	}

	// Delivery log has both recorded deliveries.
	deliveries, err := store.ListDeliveries(ctx, tgt.ID, 10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("ListDeliveries = (%d, %v), want 2", len(deliveries), err)
	}
}
