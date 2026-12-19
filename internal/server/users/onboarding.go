package users

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/nitpick-oss/nitpick/internal/sem"
	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/server/auth"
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
	return server.Identity{Provider: "password", Subject: res.User.Username, Name: res.User.Username}, nil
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
	return server.Identity{Provider: "password", Subject: user.Username, Name: user.Username}, nil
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

var _ server.Onboarding = (*OnboardingService)(nil)
