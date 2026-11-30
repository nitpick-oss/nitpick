package settings

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

var testSpecs = []Spec{
	{Key: "session.idle", Kind: KindDuration, Default: raw(`"30m"`)},
	{Key: "session.absolute", Kind: KindDuration, Default: raw(`"12h"`)},
	{Key: "auth.trust_forwarded_for", Kind: KindBool},
	{Key: "auth.oidc.issuer", Kind: KindURL},
	{Key: "auth.oidc.client_secret", Kind: KindSecretRef},
}

func resolve(t *testing.T, file map[string]json.RawMessage, stored map[string]Stored) Resolved {
	t.Helper()
	got, err := Resolve(testSpecs, testPolicy, file, stored)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return got
}

func TestAFileValueOverridesTheDatabaseValueForThatKeyOnly(t *testing.T) {
	file := map[string]json.RawMessage{"session.idle": raw(`"5m"`)}
	stored := map[string]Stored{
		"session.idle":     {Raw: raw(`"45m"`), UpdatedBy: "alice"},
		"session.absolute": {Raw: raw(`"8h"`), UpdatedBy: "alice"},
	}
	got := resolve(t, file, stored)

	idle := got.Values["session.idle"]
	if string(idle.Raw) != `"5m"` || idle.Source != SourceFile {
		t.Errorf("session.idle = %s from %q, want the file's 5m", idle.Raw, idle.Source)
	}
	if string(idle.Overridden) != `"45m"` {
		t.Errorf("session.idle hides %s, want the database's 45m named so the UI can say so", idle.Overridden)
	}
	abs := got.Values["session.absolute"]
	if string(abs.Raw) != `"8h"` || abs.Source != SourceDatabase || abs.Overridden != nil {
		t.Errorf("session.absolute = %s from %q (hides %s), want the database's 8h untouched by a file that does not name it", abs.Raw, abs.Source, abs.Overridden)
	}
}

// A file that says the same as the database overrides nothing a person could see.
func TestAFileValueEqualToTheDatabaseValueHidesNothing(t *testing.T) {
	got := resolve(t,
		map[string]json.RawMessage{"session.idle": raw(`"45m"`)},
		map[string]Stored{"session.idle": {Raw: raw(`"45m"`)}})
	v := got.Values["session.idle"]
	if v.Source != SourceFile || v.Overridden != nil {
		t.Errorf("session.idle = from %q hiding %s, want the file with nothing hidden", v.Source, v.Overridden)
	}
}

func TestADefaultIsUsedLastAndNamedAsTheDefault(t *testing.T) {
	got := resolve(t, nil, nil)
	v := got.Values["session.idle"]
	if string(v.Raw) != `"30m"` || v.Source != SourceDefault {
		t.Errorf("session.idle = %s from %q, want the default 30m", v.Raw, v.Source)
	}
}

// Zero settings and "nothing was read" print the same. A key no layer sets has
// no value and no source, and is not quietly given a zero.
func TestAKeyNoLayerSetsHasNoValueAndNoSource(t *testing.T) {
	got := resolve(t, nil, nil)
	v, present := got.Values["auth.trust_forwarded_for"]
	if !present {
		t.Fatal("a known key with no value is missing from the result, so a caller cannot tell it from an unknown one")
	}
	if v.Raw != nil || v.Source != SourceNone {
		t.Errorf("auth.trust_forwarded_for = %s from %q, want no value and no source", v.Raw, v.Source)
	}
	if len(got.Values) != len(testSpecs) {
		t.Errorf("%d keys resolved, want one for each of the %d specs", len(got.Values), len(testSpecs))
	}
}

// The file is read strictly, as it is today: a typo in a security setting that
// was ignored would be the setting off.
func TestAFileKeyNoSpecKnowsIsRefusedAndNamed(t *testing.T) {
	_, err := Resolve(testSpecs, testPolicy, map[string]json.RawMessage{"auth.trust_forwared_for": raw(`true`)}, nil)
	if err == nil || !strings.Contains(err.Error(), "auth.trust_forwared_for") {
		t.Errorf("a misspelled key: error = %v, want a refusal that names it", err)
	}
}

// A newer server may have written a key this one has not heard of. Refusing it
// would stop an older replica during a rolling update, so it is reported and not
// used.
func TestAStoredKeyNoSpecKnowsIsReportedAndNotUsed(t *testing.T) {
	got := resolve(t, nil, map[string]Stored{"auth.from_the_future": {Raw: raw(`true`)}})
	if len(got.UnknownStored) != 1 || got.UnknownStored[0] != "auth.from_the_future" {
		t.Errorf("UnknownStored = %v, want the one key", got.UnknownStored)
	}
	if _, used := got.Values["auth.from_the_future"]; used {
		t.Error("a key no spec knows was used")
	}
}

func TestAnInvalidValueInEitherLayerRefusesAndNamesItsKey(t *testing.T) {
	for name, tc := range map[string]struct {
		file   map[string]json.RawMessage
		stored map[string]Stored
	}{
		"file":     {file: map[string]json.RawMessage{"session.idle": raw(`"soon"`)}},
		"database": {stored: map[string]Stored{"session.idle": {Raw: raw(`"soon"`)}}},
	} {
		_, err := Resolve(testSpecs, testPolicy, tc.file, tc.stored)
		if err == nil || !strings.Contains(err.Error(), "session.idle") {
			t.Errorf("an invalid value in the %s: error = %v, want a refusal naming the key", name, err)
		}
	}
}

// A database value that fails its spec must refuse even when a file value hides
// it: the file may be taken away later and the bad value would then be in force.
func TestAnInvalidDatabaseValueRefusesEvenWhenTheFileHidesIt(t *testing.T) {
	_, err := Resolve(testSpecs, testPolicy,
		map[string]json.RawMessage{"session.idle": raw(`"5m"`)},
		map[string]Stored{"session.idle": {Raw: raw(`"soon"`)}})
	if err == nil {
		t.Error("a hidden invalid database value was accepted")
	}
}

func TestTheStoredWhoAndWhenTravelWithTheValue(t *testing.T) {
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	got := resolve(t, nil, map[string]Stored{"session.idle": {Raw: raw(`"1h"`), UpdatedBy: "alice", UpdatedAt: at}})
	v := got.Values["session.idle"]
	if v.UpdatedBy != "alice" || !v.UpdatedAt.Equal(at) {
		t.Errorf("session.idle changed by %q at %v, want alice at %v", v.UpdatedBy, v.UpdatedAt, at)
	}
}

func TestEachKindChecksItsOwnShape(t *testing.T) {
	good := map[Kind][]string{
		KindString:     {`"x"`},
		KindBool:       {`true`, `false`},
		KindDuration:   {`"90s"`, `"12h"`},
		KindStringList: {`["a","b"]`},
		KindURL:        {`"https://accounts.example.com"`, `"http://localhost:8080/x"`},
		KindSecretRef:  {`"file:/etc/nitpick/s"`, `"env:NP_SECRET"`},
	}
	bad := map[Kind][]string{
		KindString:     {`""`, `1`, `null`, `true`},
		KindBool:       {`"true"`, `1`, `null`},
		KindDuration:   {`"0s"`, `"-5m"`, `"soon"`, `30`, `null`},
		KindStringList: {`[]`, `[""]`, `"a"`, `[1]`, `null`},
		KindURL:        {`"not a url"`, `"/relative"`, `"ftp://host"`, `"https://"`, `1`},
		KindSecretRef:  {`"plain-secret"`, `""`, `1`, `"file:rel"`},
	}
	for kind, values := range good {
		for _, v := range values {
			if err := (Spec{Key: "k", Kind: kind}).Check(raw(v)); err != nil {
				t.Errorf("kind %d refused %s: %v", kind, v, err)
			}
		}
	}
	for kind, values := range bad {
		for _, v := range values {
			if err := (Spec{Key: "k", Kind: kind}).Check(raw(v)); err == nil {
				t.Errorf("kind %d accepted %s", kind, v)
			}
		}
	}
}
