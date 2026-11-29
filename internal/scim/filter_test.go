package scim

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func sqlFor(t *testing.T, filter string) (string, []any) {
	t.Helper()
	n, err := parseFilter(filter)
	if err != nil {
		t.Fatalf("%q: %v", filter, err)
	}
	where, args, err := sqlOf(n, userColumns)
	if err != nil {
		t.Fatalf("%q: %v", filter, err)
	}
	return where, args
}

func TestAFilterBecomesParameterisedSQLWithTheValueNeverInTheText(t *testing.T) {
	for _, tc := range []struct {
		filter string
		where  string
		args   []any
	}{
		{`userName eq "Ana"`, `user_key = ?`, []any{"ana"}},
		{`USERNAME EQ "Ana"`, `user_key = ?`, []any{"ana"}},
		{`externalId eq "x-1"`, `external_id = ?`, []any{"x-1"}},
		{`active eq true`, `active = ?`, []any{true}},
		{`active ne false`, `active = ?`, []any{true}},
		{`displayName co "ob"`, `LOWER(display_name) LIKE ? ESCAPE '!'`, []any{"%ob%"}},
		{`userName sw "a"`, `user_key LIKE ? ESCAPE '!'`, []any{"a%"}},
		{`userName ew "z"`, `user_key LIKE ? ESCAPE '!'`, []any{"%z"}},
		{`emails.value eq "A@B.io"`, `email_key = ?`, []any{"a@b.io"}},
		{`userName eq "a" and active eq true`, `(user_key = ? AND active = ?)`, []any{"a", true}},
		{`userName eq "a" or userName eq "b"`, `(user_key = ? OR user_key = ?)`, []any{"a", "b"}},
		{`not (active eq true)`, `NOT (active = ?)`, []any{true}},
		{`(userName eq "a" or userName eq "b") and active eq true`, `((user_key = ? OR user_key = ?) AND active = ?)`, []any{"a", "b", true}},
	} {
		where, args := sqlFor(t, tc.filter)
		if where != tc.where || !reflect.DeepEqual(args, tc.args) {
			t.Errorf("%s\n got %q %v\nwant %q %v", tc.filter, where, args, tc.where, tc.args)
		}
	}
}

func TestAnAttackerWhoPutsSQLInAFilterValueGetsALiteralAndNothingElse(t *testing.T) {
	for _, evil := range []string{
		`x" or 1=1 --`,
		`x'; DROP TABLE scim_users; --`,
		`%`,
		`_`,
		`\`,
		"x\u0000y",
	} {
		for _, op := range []string{"eq", "co", "sw", "ew", "ne"} {
			quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(evil)
			where, args := sqlFor(t, `userName `+op+` "`+quoted+`"`)
			if strings.Contains(where, "DROP") || strings.Contains(where, "1=1") || strings.Contains(where, evil) && evil != "%" && evil != "_" && evil != `\` {
				t.Errorf("the value reached the SQL text: %q", where)
			}
			if len(args) != 1 {
				t.Errorf("%s %q gave %d arguments, want 1", op, evil, len(args))
			}
		}
	}
	// A % or _ in a value matches itself and not anything.
	_, args := sqlFor(t, `userName co "50%_"`)
	if args[0] != "%50!%!_%" {
		t.Errorf("LIKE wildcards in the value were not escaped: %v", args[0])
	}
}

func TestAFilterOnAnAttributeThatIsNotKeptIsRefusedAndNotEmpty(t *testing.T) {
	n, err := parseFilter(`password eq "x"`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sqlOf(n, userColumns); err == nil {
		t.Fatal("a filter on password was accepted")
	}
	if _, err := parseFilter(`meta.lastModified gt "2020-01-01T00:00:00Z"`); err == nil {
		t.Fatal("gt was accepted")
	}
}

func TestMalformedFiltersAreRefusedWithAReason(t *testing.T) {
	for _, f := range []string{
		``, `userName`, `userName eq`, `userName eq "a`, `userName xx "a"`, `(userName eq "a"`, `userName eq "a")`,
		`userName eq "a" and`, `not userName eq "a"`, `userName eq "a" userName eq "b"`, `userName eq "a\q"`,
		`user name eq "a"`, `userName eq bogus`, strings.Repeat("(", 30) + `a eq "b"` + strings.Repeat(")", 30),
		`userName eq "` + strings.Repeat("a", 3000) + `"`,
	} {
		n, err := parseFilter(f)
		if f == `` {
			// An empty filter is no filter, handled before parsing.
			if err == nil {
				t.Errorf("empty filter parsed to %v", n)
			}
			continue
		}
		if err == nil {
			t.Errorf("%.60q was accepted", f)
			continue
		}
		var fe *filterError
		if !errors.As(err, &fe) {
			t.Errorf("%.60q gave %T, want a filter error", f, err)
		}
	}
}

func TestPresenceAndNullComparisonsMeanWhatTheRFCSays(t *testing.T) {
	where, args := sqlFor(t, `externalId pr`)
	if !strings.Contains(where, "IS NOT NULL") || !strings.Contains(where, "<> ''") || args != nil {
		t.Errorf("pr = %q %v", where, args)
	}
	where, _ = sqlFor(t, `externalId eq null`)
	if !strings.Contains(where, "IS NULL") {
		t.Errorf("eq null = %q", where)
	}
	n, err := parseFilter(`displayName co null`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sqlOf(n, userColumns); err == nil {
		t.Error("co null was accepted")
	}
}
