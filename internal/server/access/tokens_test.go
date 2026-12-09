package access

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

func tokenStore(t *databasetest.Sub) *Store {
	s := NewStore(t.DB)
	s.AllowTokens(map[string][]string{"insights": {"write", "read"}, "notary": {"authoritative", "provisional", "read"}})
	return s
}

func sumOf(secret string) [32]byte { return sha256.Sum256([]byte(secret)) }

func TestATokenIsKeptAsAHashAndItsSecretIsGivenOnceAndFindsItsOwnComponentOnly(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		tok, secret, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "ci", Role: "write"}, "oidc:root")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(secret, SecretPrefix) || len(secret) < len(SecretPrefix)+43 {
			t.Errorf("secret = %q, want the prefix and 256 bits", secret)
		}
		if tok.Hint != secret[len(secret)-4:] {
			t.Errorf("hint = %q, want the last four characters of the secret", tok.Hint)
		}
		var raw []tokenRow
		if err := t.DB.WithContext(bg).Find(&raw).Error; err != nil {
			t.Fatal(err)
		}
		if len(raw) != 1 || strings.Contains(raw[0].Hash, secret) || raw[0].Hash != hashOf(secret) {
			t.Errorf("the table holds %+v, want one row holding the hash and not the secret", raw)
		}

		got, ok, err := s.LookupToken(bg, "insights", sumOf(secret))
		if err != nil || !ok || got.Name != "ci" || got.Role != "write" {
			t.Errorf("lookup = %+v, %v, %v, want the token", got, ok, err)
		}
		// A lookup that fails is not a lookup that found nothing: the error is checked, so
		// "not found" cannot be a query that broke.
		if _, ok, err := s.LookupToken(bg, "notary", sumOf(secret)); ok || err != nil {
			t.Errorf("an insights token looked up for the notary = %v, %v, want not found and no error", ok, err)
		}
		if _, ok, err := s.LookupToken(bg, "insights", sumOf(secret+"x")); ok || err != nil {
			t.Errorf("a different secret = %v, %v, want not found and no error", ok, err)
		}
	})
}

func TestATokenThatCouldNeverMeanWhatItSaysIsRefused(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		for name, req := range map[string]NewTokenRequest{
			"a component with no tokens": {Component: "scim", Name: "x", Role: "write"},
			"a role of another one":      {Component: "insights", Name: "x", Role: "authoritative"},
			"no name":                    {Component: "insights", Role: "write"},
			"a long name":                {Component: "insights", Name: strings.Repeat("a", 101), Role: "write"},
			"a control character":        {Component: "insights", Name: "a\nb", Role: "write"},
			"a negative expiry":          {Component: "insights", Name: "x", Role: "write", ExpiresInDays: -1},
			"an expiry past the limit":   {Component: "insights", Name: "x", Role: "write", ExpiresInDays: MaxExpiryDays + 1},
		} {
			if _, _, err := s.CreateToken(bg, req, "x"); !errors.Is(err, ErrInvalidToken) {
				t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
			}
		}
		if ts, _ := s.Tokens(bg); len(ts) != 0 {
			t.Errorf("a refused token was kept: %+v", ts)
		}
	})
}

func TestTwoTokensOfOneComponentCannotShareANameButTwoComponentsCan(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		if _, _, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "ci", Role: "write"}, "x"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "ci", Role: "read"}, "x"); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("a second insights token named ci = %v, want ErrInvalidToken", err)
		}
		if _, _, err := s.CreateToken(bg, NewTokenRequest{Component: "notary", Name: "ci", Role: "read"}, "x"); err != nil {
			t.Errorf("the same name for another component was refused: %v", err)
		}
	})
}

func TestARevokedTokenIsNotFoundAndRevokingTwiceIsNotFound(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		tok, secret, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "ci", Role: "write"}, "x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.RevokeToken(bg, tok.ID); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.LookupToken(bg, "insights", sumOf(secret)); ok || err != nil {
			t.Errorf("a revoked token = %v, %v, want not found and no error", ok, err)
		}
		if _, err := s.RevokeToken(bg, tok.ID); !errors.Is(err, ErrNoSuchToken) {
			t.Errorf("revoking twice = %v, want ErrNoSuchToken", err)
		}
	})
}

func TestATokenPastItsExpiryIsNotFoundAndOneWithTimeLeftIs(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		_, live, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "live", Role: "write", ExpiresInDays: 30}, "x")
		if err != nil {
			t.Fatal(err)
		}
		_, old, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "old", Role: "write", ExpiresInDays: 1}, "x")
		if err != nil {
			t.Fatal(err)
		}
		past := time.Now().UTC().Add(-time.Minute)
		if err := t.DB.WithContext(bg).Model(&tokenRow{}).Where("name = ?", "old").Update("expires_at", past).Error; err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.LookupToken(bg, "insights", sumOf(old)); ok || err != nil {
			t.Errorf("an expired token = %v, %v, want not found and no error", ok, err)
		}
		if _, ok, err := s.LookupToken(bg, "insights", sumOf(live)); !ok || err != nil {
			t.Errorf("a token with time left = %v, %v, want found", ok, err)
		}
	})
}

func TestUsingATokenRecordsWhenAtMostOnceAMinute(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		tok, secret, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "ci", Role: "write"}, "x")
		if err != nil {
			t.Fatal(err)
		}
		if tok.LastUsedAt != nil {
			t.Fatalf("a new token says it was used: %v", tok.LastUsedAt)
		}
		if _, ok, _ := s.LookupToken(bg, "insights", sumOf(secret)); !ok {
			t.Fatal("the token was not found")
		}
		first := lastUsed(t, s)
		if first == nil {
			t.Fatal("a use was not recorded")
		}
		if _, ok, _ := s.LookupToken(bg, "insights", sumOf(secret)); !ok {
			t.Fatal("the token was not found the second time")
		}
		if again := lastUsed(t, s); again == nil || !again.Equal(*first) {
			t.Errorf("a second use inside a minute rewrote the time: %v then %v", first, again)
		}
		// A use more than a minute later is written.
		old := first.Add(-2 * time.Minute)
		if err := t.DB.WithContext(bg).Model(&tokenRow{}).Where("id = ?", tok.ID).Update("last_used_at", old).Error; err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := s.LookupToken(bg, "insights", sumOf(secret)); !ok {
			t.Fatal("the token was not found the third time")
		}
		if later := lastUsed(t, s); later == nil || !later.After(old.Add(time.Minute)) {
			t.Errorf("a use after a minute was not recorded: %v", later)
		}
	})
}

func lastUsed(t *databasetest.Sub, s *Store) *time.Time {
	t.Helper()
	ts, err := s.Tokens(bg)
	if err != nil || len(ts) != 1 {
		t.Fatalf("tokens = %+v, %v", ts, err)
	}
	return ts[0].LastUsedAt
}

func TestTheServerKeepsNoMoreTokensThanTheLimit(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		rows := make([]tokenRow, 0, MaxTokens)
		for i := 0; i < MaxTokens; i++ {
			n := strings.Repeat("a", 3) + string(rune('A'+i/26)) + string(rune('a'+i%26))
			rows = append(rows, tokenRow{Component: "insights", Name: n, Role: "read", Hash: hashOf(n), Hint: "abcd", CreatedAt: time.Now().UTC()})
		}
		if err := t.DB.WithContext(bg).Session(&gorm.Session{}).CreateInBatches(rows, 50).Error; err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "one-too-many", Role: "read"}, "x"); !errors.Is(err, ErrTooManyTokens) {
			t.Errorf("a token past the limit = %v, want ErrTooManyTokens", err)
		}
	})
}

func TestATokenIsItsOwnOwnerUnlessASignInNamedAPerson(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		hand, handSecret, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "ci", Role: "write"}, "oidc:root")
		if err != nil {
			t.Fatal(err)
		}
		a, aSecret, _ := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "laptop", Role: "write", Owner: "oidc:ana"}, "oidc:ana")
		b, bSecret, _ := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "desktop", Role: "write", Owner: "oidc:ana"}, "oidc:ana")

		got, _, _ := s.LookupToken(bg, "insights", sumOf(handSecret))
		if got.ID != hand.ID || got.Owner != "token:ci" {
			t.Errorf("a hand-made token = %+v, want its own id and the owner token:ci, and not the administrator who made it", got)
		}
		g1, _, _ := s.LookupToken(bg, "insights", sumOf(aSecret))
		g2, _, _ := s.LookupToken(bg, "insights", sumOf(bSecret))
		if g1.Owner != "oidc:ana" || g2.Owner != "oidc:ana" || g1.ID == g2.ID || g1.ID != a.ID || g2.ID != b.ID {
			t.Errorf("one person's two machines = %+v and %+v, want one owner and two token ids", g1, g2)
		}
	})
}

func TestTheListingShowsWhoATokensSpendCountsAgainst(t *testing.T) {
	databasetest.Each(t, models(), func(t *databasetest.Sub) {
		s := tokenStore(t)
		if _, _, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "ci", Role: "write"}, "oidc:root"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "laptop", Role: "write", Owner: "oidc:ana"}, "oidc:ana"); err != nil {
			t.Fatal(err)
		}
		list, err := s.Tokens(bg)
		if err != nil || len(list) != 2 {
			t.Fatalf("tokens = %+v %v", list, err)
		}
		got := map[string]string{}
		for _, tok := range list {
			got[tok.Name] = tok.Owner
		}
		if got["ci"] != "token:ci" || got["laptop"] != "oidc:ana" {
			t.Errorf("owners = %v, want token:ci for the hand-made one and oidc:ana for the person's", got)
		}
		// The listing and the lookup a component makes must agree on who a token speaks for.
		_, secret, err := s.CreateToken(bg, NewTokenRequest{Component: "insights", Name: "third", Role: "read", Owner: "oidc:bob"}, "x")
		if err != nil {
			t.Fatal(err)
		}
		found, ok, err := s.LookupToken(bg, "insights", sumOf(secret))
		if err != nil {
			t.Fatal(err)
		}
		var listed string
		all, err := s.Tokens(bg)
		if err != nil {
			t.Fatal(err)
		}
		for _, tok := range all {
			if tok.Name == "third" {
				listed = tok.Owner
			}
		}
		if !ok || found.Owner != listed || listed != "oidc:bob" {
			t.Errorf("lookup says %q and the listing says %q", found.Owner, listed)
		}
	})
}
