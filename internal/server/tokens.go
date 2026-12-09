package server

import "context"

// MachineToken is a credential an administrator provisioned for a component, as the
// component sees it: who it is and what it may do. The secret is not here, since the
// server keeps only its hash.
type MachineToken struct {
	// Name says what the token is for, as the administrator wrote it.
	Name string
	// Role is a role of the component the token was made for.
	Role string
	// ID is the token's own number. It tells two tokens of one person apart.
	ID uint
	// Owner is the person the token speaks for: whoever approved a device sign-in, so a
	// person's several machines are one owner. A token an administrator made by hand has no
	// owner of its own, and is its own: the owner is then "token:" and its name.
	Owner string
}

// TokenSource finds a provisioned credential by the SHA-256 of its secret, for one
// component, and never finds one made for another. An error is a source that could not
// answer, which a component treats as a refusal.
type TokenSource interface {
	LookupToken(ctx context.Context, component string, sum [32]byte) (MachineToken, bool, error)
}
