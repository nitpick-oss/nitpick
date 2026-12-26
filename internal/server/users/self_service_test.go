package users

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/mail"
)

type recordingMailer struct {
	sent []mail.Message
}

func (m *recordingMailer) Send(_ context.Context, msg mail.Message) error {
	m.sent = append(m.sent, msg)
	return nil
}

func TestSelfServiceChangePasswordVerifiesCurrentAndRevokesResets(t *testing.T) {
	oldHash := testHash(t, "initial-password-123")
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		store := NewStore(t.DB)
		ctx := context.Background()

		_, invToken, err := store.CreateInvite(ctx, NewInviteRequest{Username: "alice", Email: "alice@example.com", Roles: []string{"insights"}}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		res, err := store.RedeemInviteLocal(ctx, invToken, "alice", oldHash)
		if err != nil {
			t.Fatal(err)
		}
		_, pendingReset, err := store.CreateReset(ctx, res.User.ID, 1, "admin")
		if err != nil {
			t.Fatal(err)
		}

		cleared := ""
		svc := NewOnboardingService(store, true, nil, func(_ context.Context, u string) { cleared = u })
		id := server.Identity{Provider: "password", Subject: "alice", Name: "alice"}

		if !svc.CanChangePassword(ctx, id) {
			t.Fatal("CanChangePassword = false for active database user")
		}
		if svc.CanChangePassword(ctx, server.Identity{Provider: "oidc", Subject: "alice"}) {
			t.Fatal("CanChangePassword = true for OIDC user")
		}

		if _, err := svc.ChangePassword(ctx, id, "wrong-password-123", "brand-new-password-456"); !errors.Is(err, server.ErrWrongPassword) {
			t.Fatalf("wrong current password err = %v, want ErrWrongPassword", err)
		}
		if _, err := svc.ChangePassword(ctx, id, "initial-password-123", "short"); !errors.Is(err, server.ErrOnboardingInvalid) {
			t.Fatalf("short new password err = %v, want ErrOnboardingInvalid", err)
		}

		updated, err := svc.ChangePassword(ctx, id, "initial-password-123", "brand-new-password-456")
		if err != nil || updated.Subject != "alice" {
			t.Fatalf("ChangePassword = (%+v, %v)", updated, err)
		}
		if cleared != "alice" {
			t.Errorf("onPasswordReset not called for alice: got %q", cleared)
		}

		// Old password fails, new password succeeds, revocation_gen bumped, pending reset invalidated.
		if _, _, ok, err := store.Verify(ctx, "alice", "initial-password-123"); err != nil || ok {
			t.Fatalf("old password still accepted: ok=%v err=%v", ok, err)
		}
		if _, _, ok, err := store.Verify(ctx, "alice", "brand-new-password-456"); err != nil || !ok {
			t.Fatalf("new password rejected: ok=%v err=%v", ok, err)
		}
		u, err := store.GetUser(ctx, res.User.ID)
		if err != nil || u.RevocationGen != 1 {
			t.Fatalf("RevocationGen = %d (err=%v), want 1", u.RevocationGen, err)
		}
		if _, err := store.LookupReset(ctx, pendingReset); !errors.Is(err, ErrResetUnavailable) {
			t.Fatalf("pending reset still valid after password change: err=%v", err)
		}
	})
}

func TestSelfServiceForgotPasswordRequiresMailAndNeverEnumerates(t *testing.T) {
	hash := testHash(t, "initial-password-123")
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		store := NewStore(t.DB)
		ctx := context.Background()

		_, invToken, err := store.CreateInvite(ctx, NewInviteRequest{Username: "alice", Email: "alice@example.com", Roles: []string{"insights"}}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.RedeemInviteLocal(ctx, invToken, "alice", hash); err != nil {
			t.Fatal(err)
		}

		mailer := &recordingMailer{}
		disabled := NewOnboardingService(store, true, nil, nil)
		if disabled.CanRequestPasswordReset() {
			t.Fatal("CanRequestPasswordReset = true without mailer/publicURL")
		}

		svc := NewOnboardingService(store, true, nil, nil).WithPasswordResetMail(mailer, "https://hub.example.com/")
		if !svc.CanRequestPasswordReset() {
			t.Fatal("CanRequestPasswordReset = false with mailer and publicURL")
		}

		// Unknown user returns nil and sends no mail.
		if err := svc.RequestPasswordReset(ctx, "nobody@example.com"); err != nil {
			t.Fatalf("unknown user returned error: %v", err)
		}
		if len(mailer.sent) != 0 {
			t.Fatalf("sent %d emails for unknown user", len(mailer.sent))
		}

		// Known user by email receives a single-use reset link.
		if err := svc.RequestPasswordReset(ctx, "ALICE@example.com"); err != nil {
			t.Fatalf("known user reset error: %v", err)
		}
		if len(mailer.sent) != 1 || mailer.sent[0].To != "alice@example.com" || !strings.Contains(mailer.sent[0].Body, "https://hub.example.com/auth/reset/") {
			t.Fatalf("sent = %+v", mailer.sent)
		}
	})
}
