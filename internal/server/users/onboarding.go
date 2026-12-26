package users

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/sem"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
	"github.com/nitpick-oss/nitpick/internal/server/mail"
)

const maxConcurrentOnboardingHashes = 4

// RoleGrantFunc persists pre-assigned roles inside the invite redemption transaction.
type RoleGrantFunc func(tx *gorm.DB, provider, subject string, roles []string, createdBy string) error

// OnboardingService adapts Store to server.Onboarding, bounding argon2id work
// and granting pre-assigned invite roles on redemption.
type OnboardingService struct {
	store           *Store
	localEnabled    bool
	grantRoles      RoleGrantFunc
	onPasswordReset func(ctx context.Context, username string)
	mailer          mail.Sender
	publicURL       string
	hashing         chan struct{}
}

// NewOnboardingService builds an OnboardingService over store.
func NewOnboardingService(store *Store, localEnabled bool, grantRoles RoleGrantFunc, onPasswordReset func(ctx context.Context, username string)) *OnboardingService {
	return &OnboardingService{
		store:           store,
		localEnabled:    localEnabled,
		grantRoles:      grantRoles,
		onPasswordReset: onPasswordReset,
		hashing:         make(chan struct{}, maxConcurrentOnboardingHashes),
	}
}

// WithPasswordResetMail configures SMTP delivery and the server's public URL so
// the self-service forgot-password flow can email single-use reset links.
func (o *OnboardingService) WithPasswordResetMail(mailer mail.Sender, publicURL string) *OnboardingService {
	o.mailer = mailer
	o.publicURL = strings.TrimRight(strings.TrimSpace(publicURL), "/")
	return o
}

// LocalAccountsEnabled implements server.Onboarding.
func (o *OnboardingService) LocalAccountsEnabled() bool {
	return o.localEnabled
}

// LookupInvite implements server.Onboarding.
func (o *OnboardingService) LookupInvite(ctx context.Context, token string) (server.InviteInfo, error) {
	inv, err := o.store.LookupInvite(ctx, token)
	if err != nil {
		return server.InviteInfo{}, mapOnboardingErr(err)
	}
	return server.InviteInfo{
		Username:  inv.Username,
		Email:     inv.Email,
		Roles:     inv.Roles,
		ExpiresAt: inv.ExpiresAt,
	}, nil
}

// RedeemInviteLocal implements server.Onboarding.
func (o *OnboardingService) RedeemInviteLocal(ctx context.Context, token, username, password string) (server.Identity, error) {
	if !o.localEnabled {
		return server.Identity{}, fmt.Errorf("%w: local password accounts are disabled", server.ErrOnboardingInvalid)
	}
	if err := ValidatePassword(password); err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	inv, err := o.store.LookupInvite(ctx, token)
	if err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	targetName := username
	if inv.Username != "" {
		targetName = inv.Username
	}
	if err := ValidateUsername(targetName); err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	release, err := sem.Acquire(ctx, o.hashing)
	if err != nil {
		return server.Identity{}, err
	}
	hash, err := auth.HashPassword(password)
	release()
	if err != nil {
		return server.Identity{}, fmt.Errorf("hash password: %w", err)
	}
	res, err := o.store.RedeemInviteLocalWith(ctx, token, targetName, hash, func(tx *gorm.DB, user User, inv Invite) error {
		if o.grantRoles == nil || len(inv.Roles) == 0 {
			return nil
		}
		if err := o.grantRoles(tx, "password", user.Username, inv.Roles, inv.CreatedBy); err != nil {
			return fmt.Errorf("grant invite roles: %w", err)
		}
		return nil
	})
	if err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	return identityOf(res.User), nil
}

// RedeemInviteSSO implements server.Onboarding.
func (o *OnboardingService) RedeemInviteSSO(ctx context.Context, token string, id server.Identity) error {
	_, err := o.store.RedeemInviteSSOWith(ctx, token, id.Provider, id.Subject, func(tx *gorm.DB, inv Invite) error {
		if o.grantRoles == nil || len(inv.Roles) == 0 {
			return nil
		}
		if err := o.grantRoles(tx, id.Provider, id.Subject, inv.Roles, inv.CreatedBy); err != nil {
			return fmt.Errorf("grant invite roles: %w", err)
		}
		return nil
	})
	if err != nil {
		return mapOnboardingErr(err)
	}
	return nil
}

// LookupReset implements server.Onboarding.
func (o *OnboardingService) LookupReset(ctx context.Context, token string) (server.ResetInfo, error) {
	info, err := o.store.LookupReset(ctx, token)
	if err != nil {
		return server.ResetInfo{}, mapOnboardingErr(err)
	}
	return server.ResetInfo{Username: info.Username, ExpiresAt: info.ExpiresAt}, nil
}

// RedeemReset implements server.Onboarding.
func (o *OnboardingService) RedeemReset(ctx context.Context, token, password string) (server.Identity, error) {
	if err := ValidatePassword(password); err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	if _, err := o.store.LookupReset(ctx, token); err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	release, err := sem.Acquire(ctx, o.hashing)
	if err != nil {
		return server.Identity{}, err
	}
	hash, err := auth.HashPassword(password)
	release()
	if err != nil {
		return server.Identity{}, fmt.Errorf("hash password: %w", err)
	}
	user, err := o.store.RedeemReset(ctx, token, hash)
	if err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	if o.onPasswordReset != nil {
		o.onPasswordReset(ctx, user.Username)
	}
	return identityOf(user), nil
}

// CanChangePassword implements server.PasswordSelfService. Only active
// database-backed local password accounts can change their password in the UI;
// SSO identities and static-config accounts return false.
func (o *OnboardingService) CanChangePassword(ctx context.Context, id server.Identity) bool {
	if !o.localEnabled || id.Provider != "password" || strings.TrimSpace(id.Subject) == "" {
		return false
	}
	ok, err := o.store.HasActiveLocalUser(ctx, id.Subject)
	return err == nil && ok
}

// ChangePassword implements server.PasswordSelfService. It verifies the current
// password, validates and hashes the new password, updates the database record
// (incrementing revocation_gen to end other sessions), and clears login lockouts.
func (o *OnboardingService) ChangePassword(ctx context.Context, id server.Identity, currentPassword, newPassword string) (server.Identity, error) {
	if !o.localEnabled || id.Provider != "password" {
		return server.Identity{}, fmt.Errorf("%w: password changes are only available for local database accounts", server.ErrOnboardingInvalid)
	}
	if err := ValidatePassword(newPassword); err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	release, err := sem.Acquire(ctx, o.hashing)
	if err != nil {
		return server.Identity{}, err
	}
	username, generation, ok, verr := o.store.Verify(ctx, id.Subject, currentPassword)
	if verr != nil {
		release()
		return server.Identity{}, fmt.Errorf("verify current password: %w", verr)
	}
	if !ok {
		release()
		return server.Identity{}, server.ErrWrongPassword
	}
	hash, err := auth.HashPassword(newPassword)
	release()
	if err != nil {
		return server.Identity{}, fmt.Errorf("hash password: %w", err)
	}
	user, err := o.store.changePassword(ctx, username, hash, &generation)
	if errors.Is(err, errSuperseded) {
		return server.Identity{}, server.ErrWrongPassword
	}
	if err != nil {
		return server.Identity{}, mapOnboardingErr(err)
	}
	if o.onPasswordReset != nil {
		o.onPasswordReset(ctx, user.Username)
	}
	return identityOf(user), nil
}

// CanRequestPasswordReset implements server.PasswordSelfService. Self-service
// password reset emails require database local accounts, SMTP mail, and public_url.
func (o *OnboardingService) CanRequestPasswordReset() bool {
	return o.localEnabled && o.mailer != nil && o.publicURL != ""
}

// RequestPasswordReset implements server.PasswordSelfService. Unknown accounts
// and accounts without an email address return nil without revealing existence.
func (o *OnboardingService) RequestPasswordReset(ctx context.Context, identifier string) error {
	if !o.CanRequestPasswordReset() {
		return nil
	}
	user, err := o.store.FindActiveByIdentifier(ctx, identifier)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(user.Email) == "" {
		return nil
	}
	reset, token, err := o.store.CreateSelfServiceReset(ctx, user.ID, 1)
	if err != nil {
		return err
	}
	fullURL := o.publicURL + "/auth/reset/" + token
	return o.mailer.Send(ctx, mail.ResetMessage(user.Email, user.Username, fullURL, reset.ExpiresAt))
}

// identityOf is the account as a sign-in, tied to the revocation count it has now.
func identityOf(u User) server.Identity {
	return server.Identity{Provider: "password", Subject: u.Username, Name: u.Username, VerifiedGen: &u.RevocationGen}
}

func mapOnboardingErr(err error) error {
	switch {
	case errors.Is(err, ErrInviteUnavailable), errors.Is(err, ErrResetUnavailable):
		return server.ErrOnboardingUnavailable
	case errors.Is(err, ErrUsernameTaken):
		return server.ErrOnboardingUsernameTaken
	case errors.Is(err, ErrInvalid):
		return fmt.Errorf("%w: %s", server.ErrOnboardingInvalid, err.Error())
	default:
		return err
	}
}

var (
	_ server.Onboarding          = (*OnboardingService)(nil)
	_ server.PasswordSelfService = (*OnboardingService)(nil)
)
