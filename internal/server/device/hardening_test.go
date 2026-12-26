package device

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/access"
)

// people is a directory a test changes as it goes.
type people struct {
	mu    sync.Mutex
	entry server.DirectoryEntry
	err   error
	asked []string
}

func (p *people) Lookup(_ context.Context, provider, name string) (server.DirectoryEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, provider+" "+name)
	return p.entry, p.err
}

func (p *people) set(e server.DirectoryEntry, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.entry, p.err = e, err
}

var active = server.DirectoryEntry{Governed: true, Known: true, Active: true, Generation: 3}

func TestAGrantApprovedBeforeDisableMintsNothing(t *testing.T) {
	disabled, deleted, revoked := active, active, active
	disabled.Active = false
	deleted.Known = false
	revoked.Generation++
	for name, since := range map[string]server.DirectoryEntry{"disabled": disabled, "deleted": deleted, "sessions revoked": revoked} {
		t.Run(name, func(t *testing.T) {
			dir := &people{entry: active}
			eachSite(t, siteOptions{directory: dir}, func(t *databasetest.Sub, s *site) {
				dir.set(active, nil)
				got := s.start("nitpick login", "h")
				if code, body := s.approve(s.browser().signIn("ana", "staff"), got.UserCode, true); code != http.StatusOK {
					t.Fatalf("approve = %d %s", code, body)
				}
				dir.set(since, nil)
				if code, p := s.poll(got.DeviceCode); code != http.StatusBadRequest || p.Error != "access_denied" || len(p.Tokens) != 0 {
					t.Errorf("redeem = %d %+v, want access_denied", code, p)
				}
				if toks, _ := s.store.Tokens(bg); len(toks) != 0 {
					t.Errorf("%d tokens were made for someone who may not use the server", len(toks))
				}
				// It is over: the approval does not wait for the person to be let back in.
				dir.set(active, nil)
				if _, p := s.poll(got.DeviceCode); p.Error != "expired_token" {
					t.Errorf("a later poll = %+v, want the grant gone", p)
				}
			})
		})
	}
}

func TestAnApproverWhoCannotBeLookedUpGetsNoTokenUntilTheyCan(t *testing.T) {
	dir := &people{}
	eachSite(t, siteOptions{directory: dir}, func(t *databasetest.Sub, s *site) {
		dir.set(active, nil)
		got := s.start("nitpick login", "h")
		s.approve(s.browser().signIn("ana", "staff"), got.UserCode, true)
		dir.set(server.DirectoryEntry{}, errors.New("the directory is down"))
		if code, p := s.poll(got.DeviceCode); code != http.StatusInternalServerError || len(p.Tokens) != 0 {
			t.Fatalf("redeem with no directory = %d %+v", code, p)
		}
		dir.set(active, nil)
		if code, p := s.poll(got.DeviceCode); code != http.StatusOK || len(p.Tokens) != 2 {
			t.Errorf("the retry = %d %+v", code, p)
		}
	})
}

// minted records what the tokens were asked for with.
type minted struct {
	Minter
	mu   sync.Mutex
	reqs []access.NewTokenRequest
}

func (m *minted) CreateToken(ctx context.Context, req access.NewTokenRequest, by string) (access.Token, string, error) {
	m.mu.Lock()
	m.reqs = append(m.reqs, req)
	m.mu.Unlock()
	return m.Minter.CreateToken(ctx, req, by)
}

func TestATokenCarriesWhoApprovedItInThePartsADirectoryIsAskedBy(t *testing.T) {
	var rec *minted
	eachSite(t, siteOptions{minter: func(st *access.Store) Minter {
		rec = &minted{Minter: st}
		return rec
	}}, func(t *databasetest.Sub, s *site) {
		got := s.start("nitpick login", "h")
		s.approve(s.browser().signIn("ana", "staff"), got.UserCode, true)
		if code, p := s.poll(got.DeviceCode); code != http.StatusOK {
			t.Fatalf("redeem = %d %+v", code, p)
		}
		for _, req := range rec.reqs {
			if req.OwnerProvider != "fake" || req.OwnerSubject != "ana" || req.OwnerDirectoryKey != "" || req.Owner != "fake:ana" {
				t.Errorf("the token was asked for with %+v", req)
			}
		}
		if len(rec.reqs) != 2 {
			t.Errorf("%d tokens asked for, want 2", len(rec.reqs))
		}
	})
	dir := &people{entry: active}
	c := &Component{directory: dir}
	if ok, err := c.approverActive(bg, grant{Provider: "oidc", Subject: "issuer|1", DirectoryKey: "ana@example.com", Generation: 3}); err != nil || !ok || dir.asked[0] != "oidc ana@example.com" {
		t.Errorf("ok = %v, %v, asked %v, want the directory's own name for them", ok, err, dir.asked)
	}
	if ok, _ := c.approverActive(bg, grant{ApprovedBy: "fake:ana"}); ok {
		t.Error("an approval that does not say who gave it was honoured")
	}
}

// from starts a sign-in as a client a proxy says is at addr.
func (s *site) from(addr string) int {
	s.t.Helper()
	req, _ := http.NewRequest("POST", s.ts.URL+"/v1/device/code", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("X-Forwarded-For", addr)
	resp, err := s.c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode == http.StatusTooManyRequests && out.Error != "slow_down" {
		s.t.Errorf("a 429 said %q", out.Error)
	}
	return resp.StatusCode
}

func TestOneAddressCannotFillThePendingSignIns(t *testing.T) {
	var mu sync.Mutex
	var offset time.Duration
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return time.Now().UTC().Add(offset)
	}
	eachSite(t, siteOptions{trust: true, clock: clock}, func(t *databasetest.Sub, s *site) {
		for i := range MaxPerAddress {
			if code := s.from("203.0.113.7"); code != http.StatusOK {
				t.Fatalf("sign-in %d = %d", i, code)
			}
		}
		for range 3 {
			if code := s.from("203.0.113.7"); code != http.StatusTooManyRequests {
				t.Errorf("one more from the same address = %d, want 429", code)
			}
		}
		if n, _ := s.st.Count(bg, codeKind+":"); n != MaxPerAddress {
			t.Errorf("%d sign-ins are pending, want %d", n, MaxPerAddress)
		}
		if code := s.from("203.0.113.8"); code != http.StatusOK {
			t.Errorf("another address = %d, want 200", code)
		}
		mu.Lock()
		offset = CodeTTL + time.Second
		mu.Unlock()
		if code := s.from("203.0.113.7"); code != http.StatusOK {
			t.Errorf("the same address after the window = %d, want 200", code)
		}
		mu.Lock()
		offset = 0
		mu.Unlock()
	})
	t.Run("a header no proxy wrote", func(t *testing.T) {
		eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
			for range MaxPerAddress {
				s.from("203.0.113.7")
			}
			if code := s.from("203.0.113.99"); code != http.StatusTooManyRequests {
				t.Errorf("a client that made up an address = %d, want 429", code)
			}
		})
	})
}

func TestLongApproverNamesStillGetUniqueTokenNames(t *testing.T) {
	for name, g := range map[string]grant{
		"a long issuer":      {Hostname: "laptop", ApprovedBy: "oidc:https://login.example.com/" + strings.Repeat("a", 200) + "|ana"},
		"a multibyte host":   {Hostname: strings.Repeat("é", 30), ApprovedBy: "saml:" + strings.Repeat("ü", 100)},
		"three-byte letters": {Hostname: strings.Repeat("世", 20), ApprovedBy: "oidc:" + strings.Repeat("界", 60)},
		"short":              {Hostname: "h", ApprovedBy: "password:ana"},
	} {
		first, second := tokenName(g, "device:code:"+strings.Repeat("0", 52)+"aaaaaaaaaaaa"), tokenName(g, "device:code:"+strings.Repeat("0", 52)+"aaaaaaaaaaab")
		if first == second || !strings.HasSuffix(first, " aaaaaaaaaaaa") {
			t.Errorf("%s: two sign-ins are named %q and %q", name, first, second)
		}
		if len(first) > maxTokenName || !utf8.ValidString(first) || !strings.HasPrefix(first, "device "+g.Hostname[:1]) {
			t.Errorf("%s: %q is %d bytes, want at most %d whole characters", name, first, len(first), maxTokenName)
		}
	}
	long := strings.Repeat("a", 180)
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		ana := s.browser().signIn(long, "staff")
		for i := range 2 {
			got := s.start("nitpick login", "laptop")
			s.approve(ana, got.UserCode, true)
			if code, p := s.poll(got.DeviceCode); code != http.StatusOK || len(p.Tokens) != 2 {
				t.Errorf("sign-in %d by someone with a long name = %d %+v", i, code, p)
			}
		}
	})
	if got := label(strings.Repeat("世", 10), 10); len(got) != 9 || !utf8.ValidString(got) {
		t.Errorf("label cut to %q, %d bytes, want 3 whole characters", got, len(got))
	}
}
