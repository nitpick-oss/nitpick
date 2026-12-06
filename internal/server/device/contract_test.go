package device

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/login"
)

// The server and the command line were each written against a reading of the protocol.
// This runs the real client against the real server, so a field one of them renamed, or a
// step one of them reordered, fails here and not on a person's laptop.
func contractClient(s *site) *login.Client {
	c := login.NewClient()
	c.HTTP.Transport = s.ts.Client().Transport
	c.Wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return c
}

func TestTheRealCommandLineClientSignsInToTheRealServer(t *testing.T) {
	eachSite(t, siteOptions{days: 30}, func(t *databasetest.Sub, s *site) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c := contractClient(s)

		code, err := c.Start(ctx, s.ts.URL, "nitpick login", "laptop-01")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if want := s.ts.URL + ApprovalPath + "?code=" + code.UserCode; code.VerifyURL != want {
			t.Errorf("the address the client prints is %q, want %q", code.VerifyURL, want)
		}
		if code.Interval != PollSeconds*time.Second || code.ExpiresIn != CodeTTL {
			t.Errorf("code = %+v", code)
		}

		// The approver sees what the client said about itself.
		ana := s.browser().signIn("ana", "staff")
		status, body := ana.get("/v1/device/pending?user_code=" + code.UserCode)
		if status != http.StatusOK || !strings.Contains(body, "laptop-01") || !strings.Contains(body, "nitpick login") {
			t.Fatalf("the approver was shown %d %s", status, body)
		}
		if status, body := s.approve(ana, code.UserCode, true); status != http.StatusOK {
			t.Fatalf("approve = %d %s", status, body)
		}

		got, err := c.Poll(ctx, s.ts.URL, code)
		if err != nil {
			t.Fatalf("Poll: %v", err)
		}
		creds := login.CredentialsFrom(s.ts.URL, got, time.Now())
		if creds.ApprovedBy != "fake:ana" || creds.Notary == "" || creds.Insights == "" || creds.ExpiresAt == nil {
			t.Fatalf("credentials = %+v", creds)
		}
		if d := time.Until(*creds.ExpiresAt); d < 29*24*time.Hour || d > 31*24*time.Hour {
			t.Errorf("the sign-in lasts %v, want about 30 days", d)
		}
		// What the client kept is accepted by the server, at the roles the server chose.
		for component, secret := range map[string]string{"notary": creds.Notary, "insights": creds.Insights} {
			m, ok, err := s.store.LookupToken(bg, component, sha256.Sum256([]byte(secret)))
			if err != nil || !ok {
				t.Errorf("the server does not accept the %s token the client kept: %v %v", component, ok, err)
			}
			if want := map[string]string{"notary": "provisional", "insights": "write"}[component]; m.Role != want {
				t.Errorf("%s token role = %q, want %q", component, m.Role, want)
			}
		}
	})
}

func TestTheRealClientIsToldWhenTheRealServerDeniesOrForgetsTheCode(t *testing.T) {
	eachSite(t, siteOptions{}, func(t *databasetest.Sub, s *site) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c := contractClient(s)

		code, err := c.Start(ctx, s.ts.URL, "nitpick login", "h")
		if err != nil {
			t.Fatal(err)
		}
		s.approve(s.browser().signIn("ana", "staff"), code.UserCode, false)
		if _, err := c.Poll(ctx, s.ts.URL, code); !errors.Is(err, login.ErrDenied) {
			t.Errorf("after a denial the client got %v, want ErrDenied", err)
		}

		forgotten, err := c.Start(ctx, s.ts.URL, "nitpick login", "h")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.st.Delete(bg, stateKeyForDevice(forgotten.DeviceCode)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Poll(ctx, s.ts.URL, forgotten); !errors.Is(err, login.ErrExpired) {
			t.Errorf("after the server forgot the code the client got %v, want ErrExpired", err)
		}
		if toks, _ := s.store.Tokens(bg); len(toks) != 0 {
			t.Errorf("a denied or forgotten sign-in made tokens: %+v", toks)
		}
	})
}
