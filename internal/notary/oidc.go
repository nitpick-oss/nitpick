package notary

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/nitpick-oss/nitpick/internal/server"
)

// GitHubIssuer is the issuer of GitHub Actions OIDC tokens.
const GitHubIssuer = server.GitHubOIDCIssuer

// OIDCRule grants a role to the workflows whose subject matches Pattern.
type OIDCRule struct {
	// Pattern is matched against the whole subject claim. "*" matches any run
	// of characters, "/" and ":" included, since a subject such as
	// repo:acme/app:ref:refs/heads/main has both.
	Pattern string
	Role    Role
	re      *regexp.Regexp
}

// ParseOIDCRule reads role:pattern, as the -oidc-allow flag gives it. The
// role comes first because a pattern contains colons and a role never does.
func ParseOIDCRule(v string) (OIDCRule, error) {
	role, pattern, ok := strings.Cut(v, ":")
	if !ok || pattern == "" {
		return OIDCRule{}, errors.New("oidc rule must be role:subject-pattern")
	}
	switch r := Role(role); r {
	case RoleAuthoritative, RoleProvisional, RoleRead:
		return compileRule(pattern, r)
	default:
		return OIDCRule{}, fmt.Errorf("unknown role %q: use authoritative, provisional or read", role)
	}
}

// compileRule turns a subject pattern into a rule. It returns an error and does
// not panic: the pattern is an operator's input, and one that is not valid
// UTF-8 is not a pattern a regular expression can be built from.
func compileRule(pattern string, role Role) (OIDCRule, error) {
	quoted := regexp.QuoteMeta(pattern)
	re, err := regexp.Compile("^" + strings.ReplaceAll(quoted, `\*`, ".*") + "$")
	if err != nil {
		return OIDCRule{}, fmt.Errorf("oidc subject pattern %q: %w", pattern, err)
	}
	return OIDCRule{Pattern: pattern, Role: role, re: re}, nil
}

// newOIDCRule is compileRule for a pattern the caller wrote in source.
func newOIDCRule(pattern string, role Role) OIDCRule {
	r, err := compileRule(pattern, role)
	if err != nil {
		panic(err)
	}
	return r
}

// OIDC lets a CI run authenticate with the identity token its platform issues
// instead of a stored secret.
type OIDC struct {
	// Issuer must equal the token's iss claim.
	Issuer string
	// Audience must be among the token's aud claims. The token is minted for
	// this notary and for no other relying party.
	Audience string
	// Allow is checked in order, and the first match decides the role. A
	// subject no rule matches is refused, so an empty list admits nobody.
	Allow []OIDCRule
	// JWKSURL is where the issuer publishes its keys. Empty means
	// Issuer + /.well-known/jwks.
	JWKSURL string
	// Client fetches the key set. Nil uses a client with a timeout.
	Client *http.Client
	// Authorizer, when set, delegates verification and component-scoped rule
	// matching to a shared server.OIDCAuthorizer.
	Authorizer *server.OIDCAuthorizer

	once     sync.Once
	verifier *server.OIDCVerifier
}

func (o *OIDC) tokenVerifier() *server.OIDCVerifier {
	o.once.Do(func() {
		o.verifier = server.NewOIDCVerifier(o.Issuer, o.Audience, o.JWKSURL, o.Client)
	})
	return o.verifier
}

// Authenticate verifies a bearer token and returns the identity it grants.
// Every refusal is the same to the caller, a 401: which check failed is
// logged by nobody and learned by nobody.
func (o *OIDC) Authenticate(ctx context.Context, bearer string) (Token, bool) {
	if o == nil || bearer == "" {
		return Token{}, false
	}
	if o.Authorizer != nil {
		sub, role, ok := o.Authorizer.Authenticate(ctx, "notary", bearer)
		if !ok {
			return Token{}, false
		}
		return Token{Name: "oidc:" + sub, Role: Role(role)}, true
	}
	if len(o.Allow) == 0 {
		return Token{}, false
	}
	sub, ok := o.tokenVerifier().Verify(ctx, bearer)
	if !ok {
		return Token{}, false
	}
	for _, rule := range o.Allow {
		if rule.re != nil && rule.re.MatchString(sub) {
			return Token{Name: "oidc:" + sub, Role: rule.Role}, true
		}
	}
	return Token{}, false
}
