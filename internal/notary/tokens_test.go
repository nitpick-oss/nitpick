package notary

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/server"
	"github.com/nitpick-oss/nitpick/internal/wire"
)

// fakeSource is a TokenSource over a fixed set of secrets, remembering which
// component each lookup named.
type fakeSource struct {
	tokens    map[string]server.MachineToken
	err       error
	component atomic.Value
}

func (f *fakeSource) LookupToken(_ context.Context, component string, sum [32]byte) (server.MachineToken, bool, error) {
	f.component.Store(component)
	if f.err != nil {
		return server.MachineToken{}, false, f.err
	}
	for secret, t := range f.tokens {
		if sum == sha256Sum(secret) {
			return t, true, nil
		}
	}
	return server.MachineToken{}, false, nil
}

func provisioned(t *testing.T, src server.TokenSource) func(token string) *wire.HTTPStore {
	t.Helper()
	fs, err := wire.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := New(testDB(t), fs, []Token{NewToken("static", RoleAuthoritative, "static-secret")}, false)
	handler.WithTokens(src)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return func(tok string) *wire.HTTPStore {
		s, _ := wire.NewHTTPStore(srv.URL, tok)
		return s
	}
}

func TestAProvisionedTokenActsWithItsRoleAndAStaticOneStillWorks(t *testing.T) {
	src := &fakeSource{tokens: map[string]server.MachineToken{
		"auth-secret": {Name: "from-ui-auth", Role: string(RoleAuthoritative)},
		"read-secret": {Name: "from-ui-read", Role: string(RoleRead)},
	}}
	as := provisioned(t, src)
	ctx := context.Background()
	if err := as("auth-secret").Put(ctx, rec(true)); err != nil {
		t.Fatalf("a provisioned authoritative token could not write: %v", err)
	}
	if r, ok, err := as("read-secret").Get(ctx, hash); err != nil || !ok || !r.Complete {
		t.Errorf("a provisioned read token could not read: %v %v %v", r, ok, err)
	}
	if err := as("read-secret").Put(ctx, rec(true)); err == nil {
		t.Error("a provisioned read token wrote")
	}
	if _, ok, err := as("static-secret").Get(ctx, hash); err != nil || !ok {
		t.Errorf("a static token stopped working beside the source: %v %v", ok, err)
	}
	if got, _ := src.component.Load().(string); got != "notary" {
		t.Errorf("the source was asked about %q, want notary", got)
	}
}

func TestAnUnknownTokenAndASourceThatCannotAnswerBothRefuseTheRequest(t *testing.T) {
	ctx := context.Background()
	as := provisioned(t, &fakeSource{})
	if _, _, err := as("nobody").Get(ctx, hash); err == nil {
		t.Error("an unknown token read")
	}
	broken := provisioned(t, &fakeSource{err: errors.New("database is down"), tokens: map[string]server.MachineToken{"auth-secret": {Name: "x", Role: string(RoleAuthoritative)}}})
	if err := broken("auth-secret").Put(ctx, rec(true)); err == nil {
		t.Error("a token was let in while the source could not answer")
	}
}

func TestAProvisionedTokenWithARoleTheNotaryDoesNotHaveIsRefused(t *testing.T) {
	as := provisioned(t, &fakeSource{tokens: map[string]server.MachineToken{"odd": {Name: "x", Role: "write"}}})
	if err := as("odd").Put(context.Background(), rec(true)); err == nil {
		t.Error("a token with an insights role wrote to the notary")
	}
}

func sha256Sum(secret string) [32]byte { return sha256.Sum256([]byte(secret)) }
