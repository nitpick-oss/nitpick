package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"
)

func TestASuccessfulLoginDoesNotClearAddressFailures(t *testing.T) {
	pw := newPassword(t)
	pw.ByAddress = &Limiter{Name: "t", Max: 3, Window: time.Hour, Lockout: time.Hour, Keys: 100}
	s := newSite(t, pw)
	fresh := func() {
		jar, _ := cookiejar.New(nil)
		s.c.Jar = jar
	}
	s.login("nobody1", "x")
	s.login("nobody2", "x")
	if resp, _ := s.login("bob", "battery staple"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("a right password below the limit = %d, want a sign-in", resp.StatusCode)
	}
	if n := inFlight(pw.ByAddress, "address:127.0.0.1"); n != 0 {
		t.Errorf("the sign-in left %d charges on its address", n)
	}
	fresh()
	s.login("nobody3", "x")
	if resp, _ := s.login("nobody4", "x"); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("a fourth guess after three misses = %d, want 429: the sign-in between them cleared the count", resp.StatusCode)
	}
}

func TestLargeNumericSubjectsStayDistinct(t *testing.T) {
	read := func(body string) string {
		t.Helper()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		defer ts.Close()
		var user map[string]any
		if err := getJSON(context.Background(), ts.Client(), ts.URL, &user); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		return fieldString(user, "id")
	}
	for body, want := range map[string]string{
		`{"id":4242}`:                 "4242",
		`{"id":9007199254740992}`:     "9007199254740992",
		`{"id":9007199254740993}`:     "9007199254740993",
		`{"id":18446744073709551615}`: "18446744073709551615",
		`{"id":18446744073709551616}`: "",
		`{"id":1.5}`:                  "",
		`{"id":1e3}`:                  "",
		`{"id":" ana "}`:              "ana",
	} {
		if got := read(body); got != want {
			t.Errorf("%s gave %q, want %q", body, got, want)
		}
	}
}

func TestAUserAPIThatSendsTwoValuesIsRefused(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":1}{"id":2}`))
	}))
	defer ts.Close()
	var user map[string]json.RawMessage
	if err := getJSON(context.Background(), ts.Client(), ts.URL, &user); err == nil {
		t.Errorf("read %v from two values, want an error", user)
	}
}
