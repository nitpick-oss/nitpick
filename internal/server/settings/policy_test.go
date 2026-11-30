package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
)

var testPolicy = Policy{SecretDir: "/etc/nitpick/secrets", SecretEnvPrefix: "NITPICK_SECRET_"}

// A reference stored in the database is chosen by whoever can write settings, and
// is followed by a server that sends what it finds to an issuer that same person
// names. So where it may point is bounded: a directory made for secrets, and
// variables with a prefix made for them. Nothing else the server can read is
// reachable, whether a users file, the SAML key, a service account token, or the
// database URL in the environment.
func TestADatabaseSecretReferenceMayOnlyPointInsideTheSecretsDirectoryOrTheEnvironmentPrefix(t *testing.T) {
	for in, ok := range map[string]bool{
		"file:/etc/nitpick/secrets/oidc":                           true,
		"file:/etc/nitpick/secrets/a/b":                            true,
		"env:NITPICK_SECRET_OIDC":                                  true,
		"file:/etc/nitpick/users":                                  false,
		"file:/etc/nitpick/sp.key":                                 false,
		"file:/etc/nitpick/secrets":                                false, // the directory is not a secret
		"file:/etc/nitpick/secretsX/y":                             false, // a sibling that shares the prefix
		"file:/etc/nitpick/secrets-old/y":                          false,
		"file:/proc/self/environ":                                  false,
		"file:/var/run/secrets/kubernetes.io/serviceaccount/token": false,
		"env:PATH":                 false,
		"env:NITPICK_DATABASE_URL": false,
		"env:NITPICK_SECRETS":      false, // no underscore after the prefix
		"env:NITPICK_SECRET_":      false, // the prefix alone names no variable
		"env:NITPICK_OIDC_SECRET":  false,
	} {
		ref, err := ParseSecretRef(in)
		if err != nil {
			t.Fatalf("%q does not parse: %v", in, err)
		}
		if got := testPolicy.Permits(ref); (got == nil) != ok {
			t.Errorf("Permits(%q) = %v, want permitted=%v", in, got, ok)
		}
	}
}

// With nothing configured nothing is permitted, so a deployment that has not made
// a place for secrets has no way for the database to name one.
func TestThePolicyWithNoDirectoryAndNoPrefixPermitsNothing(t *testing.T) {
	for _, in := range []string{"file:/etc/nitpick/secrets/oidc", "file:/anything", "env:NITPICK_SECRET_X", "env:ANYTHING"} {
		ref, _ := ParseSecretRef(in)
		if err := (Policy{}).Permits(ref); err == nil {
			t.Errorf("the zero policy permitted %q", in)
		}
	}
}

func TestTheDefaultPolicyNamesTheDirectoryAndPrefixTheChartAndDocsUse(t *testing.T) {
	if p := DefaultPolicy(); p.SecretDir != "/etc/nitpick-secrets" || p.SecretEnvPrefix != "NITPICK_SECRET_" {
		t.Errorf("DefaultPolicy = %+v", p)
	}
}

// What the file says is the operator's own and is not bounded: it is how the
// operator points at the secret they mounted wherever they mounted it.
func TestAFileSecretReferenceIsNotBoundedByThePolicy(t *testing.T) {
	file := map[string]json.RawMessage{"auth.oidc.client_secret": raw(`"file:/run/some/where/else"`)}
	got, err := Resolve(testSpecs, testPolicy, file, nil)
	if err != nil {
		t.Fatalf("Resolve refused an operator's reference: %v", err)
	}
	if v := got.Values["auth.oidc.client_secret"]; v.Source != SourceFile {
		t.Errorf("the reference came from %q", v.Source)
	}
}

func TestADatabaseSecretReferenceOutsideThePolicyRefusesAndNamesItsKey(t *testing.T) {
	stored := map[string]Stored{"auth.oidc.client_secret": {Raw: raw(`"file:/etc/nitpick/users"`)}}
	_, err := Resolve(testSpecs, testPolicy, nil, stored)
	if err == nil || !strings.Contains(err.Error(), "auth.oidc.client_secret") {
		t.Fatalf("a database reference to a users file: error = %v, want a refusal naming the key", err)
	}
	// The same rule as for any invalid database value: a file value that hides it
	// does not make it safe, since the file may be taken away.
	_, err = Resolve(testSpecs, testPolicy,
		map[string]json.RawMessage{"auth.oidc.client_secret": raw(`"file:/run/ok"`)}, stored)
	if err == nil {
		t.Error("a hidden database reference outside the policy was accepted")
	}
}

func TestSettingASecretReferenceOutsideThePolicyIsNotStored(t *testing.T) {
	databasetest.Each(t, Models(), func(t *databasetest.Sub) {
		ctx := context.Background()
		s := New(t.DB, testSpecs, testPolicy)
		if err := s.Set(ctx, "auth.oidc.client_secret", raw(`"file:/etc/nitpick/users"`), "alice"); err == nil {
			t.Error("a reference to a users file was stored")
		}
		if all, _ := s.All(ctx); len(all) != 0 {
			t.Errorf("a refused write left %v", all)
		}
		if err := s.Set(ctx, "auth.oidc.client_secret", raw(`"file:/etc/nitpick/secrets/oidc"`), "alice"); err != nil {
			t.Errorf("a reference inside the secrets directory was refused: %v", err)
		}
	})
}
