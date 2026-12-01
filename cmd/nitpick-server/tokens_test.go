package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/notary"
)

func TestOnlyTheComponentsThatAreOnTakeProvisionedTokensAndScimNeverDoes(t *testing.T) {
	for name, tc := range map[string]struct {
		enabled map[string]bool
		want    map[string][]string
	}{
		"nothing on":     {map[string]bool{}, map[string][]string{}},
		"insights":       {map[string]bool{"insights": true}, map[string][]string{"insights": {"write", "read"}}},
		"notary":         {map[string]bool{"notary": true}, map[string][]string{"notary": {"authoritative", "provisional", "read"}}},
		"scim and admin": {map[string]bool{"scim": true, "access": true}, map[string][]string{}},
		"all":            {map[string]bool{"insights": true, "notary": true, "scim": true, "access": true}, map[string][]string{"insights": {"write", "read"}, "notary": {"authoritative", "provisional", "read"}}},
	} {
		if got := provisionable(tc.enabled); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: provisionable = %v, want %v", name, got, tc.want)
		}
	}
}

func TestInsightsWithTheAccessComponentAndASignInStartsWithNoTokenFlag(t *testing.T) {
	users := writeFile(t, t.TempDir(), "users", quickUser, 0o600)
	o := &options{addr: "x", databaseURL: databasetest.URL(t), oidcIssuer: notary.GitHubIssuer}
	o.config = writeFile(t, t.TempDir(), "server.yaml", "components: [insights, access]\nauth:\n  password:\n    users_file: "+users+"\nroles:\n  - {role: admin, provider: password, user: alice}\n", 0o600)
	_, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatalf("an administrator can make the token, and the server was refused: %v", err)
	}
	closeStore()
}

func TestInsightsWithNoFlagAndNoAdministratorToMakeATokenIsStillRefused(t *testing.T) {
	users := writeFile(t, t.TempDir(), "users", quickUser, 0o600)
	o := &options{addr: "x", databaseURL: databasetest.URL(t), oidcIssuer: notary.GitHubIssuer}
	// A sign-in but no access component: nobody can make a token and nobody holds the
	// insights role, so the component would be unreachable.
	o.config = writeFile(t, t.TempDir(), "server.yaml", "components: [insights]\nauth:\n  password:\n    users_file: "+users+"\n", 0o600)
	_, closeStore, err := build(context.Background(), o, quiet)
	if err == nil {
		closeStore()
		t.Fatal("an insights server nobody can reach was started")
	}
	if !strings.Contains(err.Error(), "insights") {
		t.Errorf("err = %v, want the refusal to name insights", err)
	}
}
