package device

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/login"
	"github.com/nitpick-oss/nitpick/internal/server"
)

func randomText(t *testing.T, prefix string) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return prefix + hex.EncodeToString(b)
}

func writeKeyFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "issuer")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type recordedAudit struct {
	mu     sync.Mutex
	events []server.AuditEvent
	next   server.Auditor
}

func (r *recordedAudit) Record(ctx context.Context, e server.AuditEvent) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
	r.next.Record(ctx, e)
}

func (r *recordedAudit) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, _ := json.Marshal(r.events)
	return string(b)
}

func (r *recordedAudit) has(action, outcome string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e.Action == action && e.Outcome == outcome {
			return true
		}
	}
	return false
}

type seenRequest struct {
	method, path, auth, contentType, body, rawQuery string
}

// fakeInvestigation stands in for the Investigation server.
type fakeInvestigation struct {
	ts      *httptest.Server
	issuer  string
	minted  string
	status  int
	reply   string
	delay   time.Duration
	expires time.Time

	mu   sync.Mutex
	seen []seenRequest
}

func newFakeInvestigation(t *testing.T) *fakeInvestigation {
	t.Helper()
	f := &fakeInvestigation{issuer: randomText(t, "inv_issuer_"), minted: randomText(t, "inv_"), status: http.StatusCreated, expires: time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)}
	f.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, seenRequest{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(b), r.URL.RawQuery})
		status, reply, delay := f.status, f.reply, f.delay
		f.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if reply == "" && status == http.StatusCreated {
			reply = `{"id":"7b1c2a3e-0000-4000-8000-000000000001","key":"` + f.minted + `","expires_at":"` + f.expires.Format(time.RFC3339) + `","scopes":["ingest"],"name":"x"}`
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeInvestigation) requests() []seenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seenRequest(nil), f.seen...)
}

type invSite struct {
	*site
	fake  *fakeInvestigation
	logs  *syncBuffer
	audit *recordedAudit
	file  string
}

func withInvestigation(t *testing.T, db *databasetest.Sub, f *fakeInvestigation, days int) *invSite {
	t.Helper()
	logs := &syncBuffer{}
	file := writeKeyFile(t, f.issuer+"\n", 0o600)
	rec := &recordedAudit{}
	s := newSite(t, db.DB, siteOptions{
		days:          days,
		investigation: Investigation{URL: f.ts.URL, IssuerKeyFile: file},
		log:           slog.New(slog.NewTextHandler(logs, nil)),
		audit:         rec,
	})
	rec.next = s.store
	return &invSite{site: s, fake: f, logs: logs, audit: rec, file: file}
}

func (s *invSite) signIn(t *testing.T) (int, polled) {
	t.Helper()
	got := s.start("nitpick login", "laptop-01")
	ana := s.browser().signIn("ana", "staff")
	if code, body := s.approve(ana, got.UserCode, true); code != http.StatusOK {
		t.Fatalf("approve = %d %s", code, body)
	}
	return s.poll(got.DeviceCode)
}

func eachInvestigation(t *testing.T, f func(*fakeInvestigation), fn func(t *databasetest.Sub, s *invSite)) {
	t.Helper()
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		fake := newFakeInvestigation(t.T)
		if f != nil {
			f(fake)
		}
		fn(t, withInvestigation(t.T, t, fake, 30))
	})
}

func TestASignInReturnsTheInvestigationKeyWithItsAddressAndSendsExactlyOneRequest(t *testing.T) {
	eachInvestigation(t, nil, func(t *databasetest.Sub, s *invSite) {
		code, p := s.signIn(t.T)
		if code != http.StatusOK || len(p.Tokens) != 3 {
			t.Fatalf("poll = %d %+v", code, p)
		}
		var got *struct {
			Component string     `json:"component"`
			Role      string     `json:"role"`
			Name      string     `json:"name"`
			Secret    string     `json:"secret"`
			ExpiresAt *time.Time `json:"expires_at"`
		}
		for i := range p.Tokens {
			if p.Tokens[i].Component == "investigation" {
				got = &p.Tokens[i]
			}
		}
		if got == nil || got.Secret != s.fake.minted || got.ExpiresAt == nil || !got.ExpiresAt.Equal(s.fake.expires) {
			t.Fatalf("investigation entry = %+v", got)
		}
		reqs := s.fake.requests()
		if len(reqs) != 1 {
			t.Fatalf("investigation was asked %d times, want 1", len(reqs))
		}
		r := reqs[0]
		if r.method != http.MethodPost || r.path != "/v1/keys" || r.rawQuery != "" || r.contentType != "application/json" {
			t.Errorf("request = %+v", r)
		}
		if r.auth != "Bearer "+s.fake.issuer {
			t.Errorf("Authorization = %q, want the issuer key as a bearer", r.auth)
		}
		if strings.Contains(r.body, s.fake.issuer) {
			t.Errorf("the issuer key is in the request body: %s", r.body)
		}
		var body map[string]any
		dec := json.NewDecoder(strings.NewReader(r.body))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"name": "nitpick login: fake:ana on nitpick login", "expires_in_days": json.Number("30"), "scopes": []any{"ingest"}}
		if len(body) != len(want) || body["name"] != want["name"] || body["expires_in_days"] != want["expires_in_days"] || len(body["scopes"].([]any)) != 1 || body["scopes"].([]any)[0] != "ingest" {
			t.Errorf("body = %s, want %v", r.body, want)
		}
	})
}

func TestTheInvestigationEntryCarriesItsAddress(t *testing.T) {
	eachInvestigation(t, nil, func(t *databasetest.Sub, s *invSite) {
		got := s.start("nitpick login", "laptop-01")
		ana := s.browser().signIn("ana", "staff")
		s.approve(ana, got.UserCode, true)
		_, body := s.anon("/v1/device/token", map[string]string{"device_code": got.DeviceCode})
		var raw struct {
			Tokens []map[string]any `json:"tokens"`
		}
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatal(err)
		}
		for _, e := range raw.Tokens {
			if e["component"] == "investigation" {
				if e["url"] != s.fake.ts.URL {
					t.Errorf("url = %v, want %s", e["url"], s.fake.ts.URL)
				}
				return
			}
			if _, has := e["url"]; has {
				t.Errorf("a token of this server carries a url: %v", e)
			}
		}
		t.Fatalf("no investigation entry in %s", body)
	})
}

func TestWhenInvestigationFailsTheOtherTokensAreStillReturnedAndNothingSecretIsRecorded(t *testing.T) {
	huge := `{"key":"` + strings.Repeat("a", investigationMaxReply) + `"}`
	cases := map[string]struct {
		set    func(*fakeInvestigation)
		status string
	}{
		"500":       {func(f *fakeInvestigation) { f.status = 500; f.reply = "boom {issuer}" }, "500"},
		"403":       {func(f *fakeInvestigation) { f.status = 403; f.reply = `{"error":"{issuer}"}` }, "403"},
		"401":       {func(f *fakeInvestigation) { f.status = 401 }, "401"},
		"429":       {func(f *fakeInvestigation) { f.status = 429 }, "429"},
		"garbage":   {func(f *fakeInvestigation) { f.reply = "not json {issuer}" }, "201"},
		"no key":    {func(f *fakeInvestigation) { f.reply = `{"id":"x"}` }, "201"},
		"oversized": {func(f *fakeInvestigation) { f.reply = huge }, "201"},
		"timeout":   {func(f *fakeInvestigation) { f.delay = 3 * time.Second }, "0"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			eachInvestigation(t, func(f *fakeInvestigation) {
				tc.set(f)
				f.reply = strings.ReplaceAll(f.reply, "{issuer}", f.issuer)
			}, func(t *databasetest.Sub, s *invSite) {
				s.comp.invClient.Timeout = 200 * time.Millisecond
				code, p := s.signIn(t.T)
				if code != http.StatusOK || len(p.Tokens) != 2 || p.ApprovedBy != "fake:ana" {
					t.Fatalf("poll = %d %+v, want 200 with the two tokens of this server", code, p)
				}
				for _, tok := range p.Tokens {
					if tok.Component == "investigation" {
						t.Errorf("an investigation entry was returned: %+v", tok)
					}
				}
				if toks, _ := s.store.Tokens(bg); len(toks) != 2 {
					t.Errorf("tokens made = %d, want 2", len(toks))
				}
				logs := s.logs.String()
				if n := strings.Count(logs, "investigation key not made"); n != 1 || !strings.Contains(logs, "status="+tc.status) {
					t.Errorf("logs = %q, want one line with status=%s", logs, tc.status)
				}
				for _, secret := range []string{s.fake.issuer, s.fake.minted, "boom", "not json", strings.Repeat("a", 64)} {
					if strings.Contains(logs, secret) || strings.Contains(s.audit.text(), secret) {
						t.Errorf("%q reached the logs or the audit trail", secret[:min(len(secret), 12)])
					}
				}
				if !s.audit.has("device.investigation", "error") || !s.audit.has("device.redeem", "ok") {
					t.Errorf("audit = %s", s.audit.text())
				}
			})
		})
	}
}

func TestAGrantIsSpentOnceEvenWhenInvestigationRefuses(t *testing.T) {
	eachInvestigation(t, func(f *fakeInvestigation) { f.status = 500 }, func(t *databasetest.Sub, s *invSite) {
		got := s.start("nitpick login", "laptop-01")
		s.approve(s.browser().signIn("ana", "staff"), got.UserCode, true)
		if code, p := s.poll(got.DeviceCode); code != http.StatusOK || len(p.Tokens) != 2 {
			t.Fatalf("first poll = %d %+v", code, p)
		}
		if code, p := s.poll(got.DeviceCode); code != http.StatusBadRequest || p.Error != "expired_token" {
			t.Errorf("second poll = %d %+v, want expired_token", code, p)
		}
		if n := len(s.fake.requests()); n != 1 {
			t.Errorf("investigation was asked %d times, want 1", n)
		}
	})
}

func TestARedirectFromInvestigationIsNotFollowed(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(other.Close)
	eachInvestigation(t, nil, func(t *databasetest.Sub, s *invSite) {
		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/v1/keys", http.StatusTemporaryRedirect)
		}))
		t.Cleanup(redirector.Close)
		s.comp.inv.URL = redirector.URL
		code, p := s.signIn(t.T)
		if code != http.StatusOK || len(p.Tokens) != 2 {
			t.Fatalf("poll = %d %+v", code, p)
		}
		if hits.Load() != 0 {
			t.Errorf("the redirect target was reached %d times, and it would have carried the issuer key", hits.Load())
		}
	})
}

func TestTheIssuerKeyIsReadOnEachUseSoRotationNeedsNoRestart(t *testing.T) {
	eachInvestigation(t, nil, func(t *databasetest.Sub, s *invSite) {
		s.signIn(t.T)
		rotated := randomText(t.T, "inv_issuer_")
		if err := os.WriteFile(s.file, []byte(rotated), 0o600); err != nil {
			t.Fatal(err)
		}
		s.signIn(t.T)
		reqs := s.fake.requests()
		if len(reqs) != 2 || reqs[0].auth != "Bearer "+s.fake.issuer || reqs[1].auth != "Bearer "+rotated {
			t.Errorf("authorization headers = %q", []string{reqs[0].auth, reqs[len(reqs)-1].auth})
		}
	})
}

func TestAKeyFileThatGoesBadAfterStartDegradesTheSignInAndLeaksNothing(t *testing.T) {
	for name, bad := range map[string]func(path string) error{
		"removed": os.Remove,
		"emptied": func(p string) error { return os.WriteFile(p, nil, 0o600) },
		"opened": func(p string) error {
			mode := os.FileMode(0o600)
			mode |= mode>>3 | mode>>6
			return os.Chmod(p, mode)
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachInvestigation(t, nil, func(t *databasetest.Sub, s *invSite) {
				if err := bad(s.file); err != nil {
					t.Fatal(err)
				}
				code, p := s.signIn(t.T)
				if code != http.StatusOK || len(p.Tokens) != 2 {
					t.Fatalf("poll = %d %+v", code, p)
				}
				if n := len(s.fake.requests()); n != 0 {
					t.Errorf("investigation was asked %d times with no usable key", n)
				}
				if strings.Contains(s.logs.String(), s.fake.issuer) || strings.Contains(s.logs.String(), s.file) {
					t.Errorf("logs = %q", s.logs.String())
				}
			})
		})
	}
}

func TestAnInvestigationGrantThatCouldNeverWorkRefusesToStart(t *testing.T) {
	good := writeKeyFile(t, randomText(t, "k_"), 0o600)
	dir := t.TempDir()
	cases := map[string]Investigation{
		"plain http to a remote host": {URL: "http://investigation.example.com", IssuerKeyFile: good},
		"another scheme":              {URL: "ftp://investigation.example.com", IssuerKeyFile: good},
		"no host":                     {URL: "https://", IssuerKeyFile: good},
		"credentials in the address":  {URL: "https://u:p@investigation.example.com", IssuerKeyFile: good},
		"a query":                     {URL: "https://investigation.example.com?x=1", IssuerKeyFile: good},
		"no url":                      {IssuerKeyFile: good},
		"no key file":                 {URL: "https://investigation.example.com"},
		"missing file":                {URL: "https://investigation.example.com", IssuerKeyFile: filepath.Join(dir, "nope")},
		"empty file":                  {URL: "https://investigation.example.com", IssuerKeyFile: writeKeyFile(t, " \n", 0o600)},
		"two words":                   {URL: "https://investigation.example.com", IssuerKeyFile: writeKeyFile(t, "a b", 0o600)},
		"world readable":              {URL: "https://investigation.example.com", IssuerKeyFile: writeKeyFile(t, randomText(t, "k_"), 0o644)},
		"a directory":                 {URL: "https://investigation.example.com", IssuerKeyFile: dir},
	}
	for name, inv := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := CheckInvestigation(inv)
			if err == nil {
				t.Fatal("accepted")
			}
			if b, _ := os.ReadFile(inv.IssuerKeyFile); strings.TrimSpace(string(b)) != "" && strings.Contains(err.Error(), strings.TrimSpace(string(b))) {
				t.Errorf("the error carries the key: %v", err)
			}
		})
	}
	for name, u := range map[string]string{
		"https":          "https://investigation.example.com/",
		"loopback http":  "http://127.0.0.1:8080",
		"localhost http": "http://localhost:8080",
		"ipv6 loopback":  "http://[::1]:8080",
	} {
		t.Run("accepts "+name, func(t *testing.T) {
			if _, err := CheckInvestigation(Investigation{URL: u, IssuerKeyFile: good}); err != nil {
				t.Errorf("refused: %v", err)
			}
		})
	}
}

func TestTheInvestigationClientRefusesAPrivateAddressUnlessTheHostIsLoopback(t *testing.T) {
	f := newFakeInvestigation(t)
	c := newInvestigationClient("investigation.example.com", time.Second)
	resp, err := c.Get(f.ts.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("connected to a loopback address from a host that is not loopback")
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("the private address was reached %d times", n)
	}
	c = newInvestigationClient("127.0.0.1", time.Second)
	resp, err = c.Get(f.ts.URL)
	if err != nil {
		t.Fatalf("a literal loopback host was refused: %v", err)
	}
	_ = resp.Body.Close()
}

func TestAnOldClientStillSignsInWhenTheResponseCarriesTheInvestigationEntry(t *testing.T) {
	eachInvestigation(t, nil, func(t *databasetest.Sub, s *invSite) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c := login.NewClient()
		c.HTTP.Transport = s.ts.Client().Transport
		c.Wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		code, err := c.Start(ctx, s.ts.URL, "nitpick login", "laptop-01")
		if err != nil {
			t.Fatal(err)
		}
		s.approve(s.browser().signIn("ana", "staff"), code.UserCode, true)
		got, err := c.Poll(ctx, s.ts.URL, code)
		if err != nil {
			t.Fatalf("a client that knows no investigation component failed: %v", err)
		}
		creds := login.CredentialsFrom(s.ts.URL, got, time.Now())
		if creds.Notary == "" || creds.Insights == "" || creds.ExpiresAt == nil || creds.ApprovedBy != "fake:ana" {
			t.Errorf("credentials = %+v", creds)
		}
	})
}
