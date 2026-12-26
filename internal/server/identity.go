package server

import (
	"context"
	"errors"
	"slices"
)

// Identity is who a session belongs to, as the sign-in provider vouched for
// them, and what the server's role rules grant them.
type Identity struct {
	Provider string   // the provider that signed them in: "password", "oidc", "saml"
	Subject  string   // the provider's stable name for them
	Name     string   // what to show; may be empty, then Subject is shown
	Groups   []string // groups the provider reported
	Roles    []Role   // what the server's rules granted

	// DirectoryKey is the name a provisioning directory knows the person by, when it is
	// not Subject: an OpenID Connect subject is the issuer and an opaque id, while SCIM
	// lists a userName or an externalId. Empty means the directory is asked by Subject.
	DirectoryKey string

	// DirectoryGen is the directory's revocation count when the person signed in. The
	// server sets it; a provider does not.
	DirectoryGen uint64

	// VerifiedGen is the account's revocation count as it was read with the credential
	// that was checked. A sign-in is refused when the directory's count has passed it,
	// since a password reset or a revocation landed while the old password was being
	// hashed. Nil is a provider that has no count to compare.
	VerifiedGen *uint64 `json:"-"`

	// LocalAccount is true for a password account this server keeps in its database, whose
	// user name the person may have chosen on an invite. The server sets it on each request
	// from the directory, so nothing may read that name as something an operator wrote.
	LocalAccount bool `json:"-"`
}

// ErrOperatorNamed is how an email lookup answers for an account whose user name an
// operator or administrator wrote, and which has no address of its own on record. The
// name may then stand for an address.
var ErrOperatorNamed = errors.New("the user name was written by an operator")

// directoryName is what the directory is asked about.
func (i Identity) directoryName() string {
	if i.DirectoryKey != "" {
		return i.DirectoryKey
	}
	return i.Subject
}

// Has reports whether the identity holds a role.
func (i Identity) Has(r Role) bool { return slices.Contains(i.Roles, r) }

// Display is the name to show for the identity.
func (i Identity) Display() string {
	if i.Name != "" {
		return i.Name
	}
	return i.Subject
}

type ctxKey int

const identityKey ctxKey = iota

// IdentityFrom is the signed-in identity of a request, if it has a session.
// Handlers of routes that authenticate themselves read it to accept either a
// token or a session.
func IdentityFrom(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey).(Identity)
	return id, ok
}

func withIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey, id)
}
