package insights

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/server"
)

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
		if sum == sha256.Sum256([]byte(secret)) {
			return t, true, nil
		}
	}
	return server.MachineToken{}, false, nil
}

func hubWith(t *testing.T, src server.TokenSource) *httptest.Server {
	t.Helper()
	store, db := openServerStore(t)
	c := NewComponent(store, []Token{NewToken("ci", RoleWrite, writeSecret)}, nil).WithTokens(src)
	h, err := server.New(server.Config{DB: db, Components: []server.Component{c}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}

func TestAProvisionedTokenPostsOrReadsByItsRoleAndAStaticOneStillWorks(t *testing.T) {
	src := &fakeSource{tokens: map[string]server.MachineToken{
		"w-secret": {Name: "from-ui-write", Role: string(RoleWrite)},
		"r-secret": {Name: "from-ui-read", Role: string(RoleRead)},
	}}
	ts := hubWith(t, src)
	if code, body := do(t, "POST", ts.URL+"/v1/reviews", "w-secret", goodSubmission); code != http.StatusCreated {
		t.Errorf("a provisioned write token posted = %d %s", code, body)
	}
	if code, _ := do(t, "GET", ts.URL+"/v1/reviews", "r-secret", ""); code != http.StatusOK {
		t.Errorf("a provisioned read token listed = %d", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/v1/reviews", "r-secret", goodSubmission); code != http.StatusForbidden {
		t.Errorf("a provisioned read token posted = %d, want 403", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/v1/reviews", writeSecret, goodSubmission); code != http.StatusCreated {
		t.Errorf("a static token stopped working beside the source = %d", code)
	}
	if got, _ := src.component.Load().(string); got != "insights" {
		t.Errorf("the source was asked about %q, want insights", got)
	}
}

func TestAnUnknownTokenAndASourceThatCannotAnswerBothAreRefusedWith401(t *testing.T) {
	if code, _ := do(t, "GET", hubWith(t, &fakeSource{}).URL+"/v1/reviews", "nobody", ""); code != http.StatusUnauthorized {
		t.Errorf("an unknown token = %d, want 401", code)
	}
	broken := hubWith(t, &fakeSource{err: errors.New("database is down"), tokens: map[string]server.MachineToken{"w-secret": {Name: "x", Role: string(RoleWrite)}}})
	if code, _ := do(t, "POST", broken.URL+"/v1/reviews", "w-secret", goodSubmission); code != http.StatusUnauthorized {
		t.Errorf("a token while the source could not answer = %d, want 401", code)
	}
}

func TestAProvisionedTokenWithARoleInsightsDoesNotHaveIsRefused(t *testing.T) {
	ts := hubWith(t, &fakeSource{tokens: map[string]server.MachineToken{"odd": {Name: "x", Role: "authoritative"}}})
	if code, _ := do(t, "GET", ts.URL+"/v1/reviews", "odd", ""); code != http.StatusUnauthorized {
		t.Errorf("a token with a notary role = %d, want 401", code)
	}
}
