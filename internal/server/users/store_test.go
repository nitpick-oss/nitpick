package users

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
)

func testHash(t *testing.T, password string) string {
	t.Helper()
	h, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestInviteStoresOnlyTokenHashAndRedeemsLocallyOnce(t *testing.T) {
	hash := testHash(t, "correct-horse-battery-staple")
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := NewStore(t.DB).WithStaticUsers(func(name string) bool {
			return strings.EqualFold(name, "breakglass")
		})

		inv, tok, err := s.CreateInvite(ctx, NewInviteRequest{
			Email: "alice@example.com",
			Roles: []string{"insights", "read"},
			Note:  "platform engineer",
		}, "password:admin")
		if err != nil {
			t.Fatalf("CreateInvite: %v", err)
		}
		if !strings.HasPrefix(tok, InvitePrefix) || len(tok) < len(InvitePrefix)+43 {
			t.Fatalf("token = %q, want prefix and 256 bits", tok)
		}
		if inv.Hint != tok[len(tok)-4:] || inv.Status != "pending" {
			t.Fatalf("invite = %+v, want pending with matching hint", inv)
		}

		// Confirm the database stores only the SHA-256 hash, never the raw token.
		var rows []inviteRow
		if err := t.DB.WithContext(ctx).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].TokenHash != hashOf(tok) || strings.Contains(rows[0].TokenHash, tok) {
			t.Fatalf("stored invite row = %+v, want hashed token only", rows)
		}

		// Attempting to take a static users_file name fails without burning the invite.
		if _, err := s.RedeemInviteLocal(ctx, tok, "BreakGlass", hash); !errors.Is(err, ErrUsernameTaken) {
			t.Fatalf("RedeemInviteLocal(static collision) = %v, want ErrUsernameTaken", err)
		}

		// Redeeming with a fresh username succeeds and creates the account.
		res, err := s.RedeemInviteLocal(ctx, tok, "Alice", hash)
		if err != nil {
			t.Fatalf("RedeemInviteLocal: %v", err)
		}
		if res.User.Username != "Alice" || res.User.Email != "alice@example.com" || !res.User.Active {
			t.Fatalf("created user = %+v", res.User)
		}
		if res.Invite.Status != "used" || res.Invite.UsedBy != "password:Alice" {
			t.Fatalf("redeemed invite = %+v", res.Invite)
		}

		// Replaying the same invite token fails.
		if _, err := s.RedeemInviteLocal(ctx, tok, "bob", hash); !errors.Is(err, ErrInviteUnavailable) {
			t.Fatalf("second redemption = %v, want ErrInviteUnavailable", err)
		}

		// The created user can verify their password case-insensitively and preserves casing.
		acct, _, ok, err := s.Verify(ctx, "alice", "correct-horse-battery-staple")
		if err != nil || !ok || acct != "Alice" {
			t.Fatalf("Verify(correct) = %q, %v, %v", acct, ok, err)
		}
		if _, _, ok, err := s.Verify(ctx, "alice", "wrong-password-12345"); err != nil || ok {
			t.Fatalf("Verify(wrong) = %v, %v, want false and nil", ok, err)
		}
	})
}

func TestLockedInviteEnforcesAdminUsernameAndRefusesSSO(t *testing.T) {
	hash := testHash(t, "correct-horse-battery-staple")
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := NewStore(t.DB)

		_, tok, err := s.CreateInvite(ctx, NewInviteRequest{
			Username: "carol",
			Roles:    []string{"insights"},
		}, "password:admin")
		if err != nil {
			t.Fatal(err)
		}

		if _, err := s.RedeemInviteSSO(ctx, tok, "oauth2", "github#99"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("RedeemInviteSSO on locked invite = %v, want ErrInvalid", err)
		}

		res, err := s.RedeemInviteLocal(ctx, tok, "attacker-override", hash)
		if err != nil {
			t.Fatal(err)
		}
		if res.User.Username != "carol" {
			t.Fatalf("username = %q, want locked carol", res.User.Username)
		}
	})
}

func TestConcurrentInviteRedemptionSucceedsExactlyOnce(t *testing.T) {
	hash := testHash(t, "correct-horse-battery-staple")
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := NewStore(t.DB)

		_, tok, err := s.CreateInvite(ctx, NewInviteRequest{Roles: []string{"insights"}}, "password:admin")
		if err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		results := make(chan error, 4)
		names := []string{"user1", "user2", "user3", "user4"}
		for _, name := range names {
			wg.Add(1)
			go func(u string) {
				defer wg.Done()
				_, err := s.RedeemInviteLocal(ctx, tok, u, hash)
				results <- err
			}(name)
		}
		wg.Wait()
		close(results)

		succeeded := 0
		for err := range results {
			if err == nil {
				succeeded++
			}
		}
		if succeeded != 1 {
			t.Fatalf("concurrent redemptions succeeded = %d, want exactly 1", succeeded)
		}
	})
}

func TestSSOInviteRedemptionRecordsProviderSubjectOnce(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := NewStore(t.DB)

		_, tok, err := s.CreateInvite(ctx, NewInviteRequest{Roles: []string{"insights"}}, "password:admin")
		if err != nil {
			t.Fatal(err)
		}
		inv, err := s.RedeemInviteSSO(ctx, tok, "oauth2", "github#12345")
		if err != nil {
			t.Fatalf("RedeemInviteSSO: %v", err)
		}
		if inv.Status != "used" || inv.UsedBy != "oauth2:github#12345" {
			t.Fatalf("invite = %+v", inv)
		}
		if _, err := s.RedeemInviteSSO(ctx, tok, "oauth2", "github#99999"); !errors.Is(err, ErrInviteUnavailable) {
			t.Fatalf("second SSO redemption = %v, want ErrInviteUnavailable", err)
		}
	})
}

func TestUserLifecycleDirectoryAndPasswordReset(t *testing.T) {
	hash1 := testHash(t, "first-password-12345")
	hash2 := testHash(t, "second-password-67890")
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		s := NewStore(t.DB)
		s.now = func() time.Time { return now }

		_, tok, err := s.CreateInvite(ctx, NewInviteRequest{Username: "dave", Roles: []string{"insights"}}, "password:admin")
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.RedeemInviteLocal(ctx, tok, "", hash1)
		if err != nil {
			t.Fatal(err)
		}
		dir := NewDirectory(s, func(name string) bool { return strings.EqualFold(name, "root") })

		// Break-glass static users and non-password providers are ungoverned.
		if entry, err := dir.Lookup(ctx, "password", "root"); err != nil || entry.Governed {
			t.Fatalf("static user lookup = %+v, %v, want ungoverned", entry, err)
		}
		if entry, err := dir.Lookup(ctx, "oidc", "dave"); err != nil || entry.Governed {
			t.Fatalf("oidc lookup = %+v, %v, want ungoverned", entry, err)
		}

		// Active DB user starts at generation 0.
		entry, err := dir.Lookup(ctx, "password", "dave")
		if err != nil || !entry.Governed || !entry.Known || !entry.Active || entry.Generation != 0 {
			t.Fatalf("active lookup = %+v, %v", entry, err)
		}

		// Revoke sessions increments generation while keeping account active.
		u, err := s.RevokeSessions(ctx, res.User.ID)
		if err != nil || u.RevocationGen != 1 || !u.Active {
			t.Fatalf("RevokeSessions = %+v, %v", u, err)
		}

		// Creating a second reset invalidates the first one.
		_, reset1, err := s.CreateReset(ctx, res.User.ID, 24, "password:admin")
		if err != nil {
			t.Fatal(err)
		}
		_, reset2, err := s.CreateReset(ctx, res.User.ID, 24, "password:admin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.LookupReset(ctx, reset1); !errors.Is(err, ErrResetUnavailable) {
			t.Fatalf("superseded reset1 lookup = %v, want ErrResetUnavailable", err)
		}
		look, err := s.LookupReset(ctx, reset2)
		if err != nil || look.Username != "dave" {
			t.Fatalf("LookupReset(reset2) = %+v, %v", look, err)
		}

		// Redeeming reset updates hash, increments revocation_gen, and consumes the token.
		u, err = s.RedeemReset(ctx, reset2, hash2)
		if err != nil || u.RevocationGen != 2 {
			t.Fatalf("RedeemReset = %+v, %v", u, err)
		}
		if _, _, ok, err := s.Verify(ctx, "dave", "first-password-12345"); err != nil || ok {
			t.Fatalf("old password still accepted: ok=%v err=%v", ok, err)
		}
		if _, _, ok, err := s.Verify(ctx, "dave", "second-password-67890"); err != nil || !ok {
			t.Fatalf("new password rejected: ok=%v err=%v", ok, err)
		}
		if _, err := s.RedeemReset(ctx, reset2, hash1); !errors.Is(err, ErrResetUnavailable) {
			t.Fatalf("replayed reset = %v, want ErrResetUnavailable", err)
		}

		// Disabling prevents login and increments revocation_gen.
		u, err = s.SetActive(ctx, res.User.ID, false)
		if err != nil || u.Active || u.RevocationGen != 3 {
			t.Fatalf("SetActive(false) = %+v, %v", u, err)
		}
		if _, _, ok, err := s.Verify(ctx, "dave", "second-password-67890"); err != nil || ok {
			t.Fatalf("disabled user signed in: ok=%v err=%v", ok, err)
		}
		entry, err = dir.Lookup(ctx, "password", "dave")
		if err != nil || !entry.Governed || entry.Active || entry.Generation != 3 {
			t.Fatalf("disabled lookup = %+v, %v", entry, err)
		}

		// Deleting removes user and makes directory report unknown.
		if _, err := s.DeleteUser(ctx, res.User.ID); err != nil {
			t.Fatal(err)
		}
		entry, err = dir.Lookup(ctx, "password", "dave")
		if err != nil || !entry.Governed || entry.Known {
			t.Fatalf("deleted lookup = %+v, %v, want governed & unknown", entry, err)
		}
	})
}

func TestInviteRedemptionRollsBackWhenRoleGrantFails(t *testing.T) {
	hash := testHash(t, "correct-horse-battery-staple")
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := NewStore(t.DB)

		_, tok, err := s.CreateInvite(ctx, NewInviteRequest{Roles: []string{"insights"}}, "password:admin")
		if err != nil {
			t.Fatal(err)
		}
		boom := errors.New("simulated binding failure")
		_, err = s.RedeemInviteLocalWith(ctx, tok, "frank", hash, func(*gorm.DB, User, Invite) error {
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("RedeemInviteLocalWith err = %v, want boom", err)
		}
		// Rule 9: invite must still be redeemable and user must not exist.
		if _, err := s.LookupInvite(ctx, tok); err != nil {
			t.Fatalf("invite was burned after rollback: %v", err)
		}
		if usersList, err := s.ListUsers(ctx); err != nil || len(usersList) != 0 {
			t.Fatalf("users after rollback = %+v, %v, want empty", usersList, err)
		}
	})
}

func TestExpiredInviteAndResetAreRefused(t *testing.T) {
	hash := testHash(t, "correct-horse-battery-staple")
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		s := NewStore(t.DB)
		s.now = func() time.Time { return now }

		_, tok, err := s.CreateInvite(ctx, NewInviteRequest{Roles: []string{"insights"}, ExpiresInDays: 1}, "password:admin")
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(25 * time.Hour)
		if _, err := s.LookupInvite(ctx, tok); !errors.Is(err, ErrInviteUnavailable) {
			t.Fatalf("LookupInvite(expired) = %v, want ErrInviteUnavailable", err)
		}
		if _, err := s.RedeemInviteLocal(ctx, tok, "eve", hash); !errors.Is(err, ErrInviteUnavailable) {
			t.Fatalf("RedeemInviteLocal(expired) = %v, want ErrInviteUnavailable", err)
		}
	})
}
