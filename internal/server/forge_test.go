package server

import (
	"html"
	"strings"
	"testing"
)

func TestTheForgeAddressIsCheckedAndReturnedWithoutATrailingSlash(t *testing.T) {
	for in, want := range map[string]string{
		"":                             "https://github.com", // empty is github.com
		"   ":                          "https://github.com",
		"https://github.com":           "https://github.com",
		"https://github.com/":          "https://github.com",
		"https://ghe.example.com//":    "https://ghe.example.com",
		"  https://ghe.example.com  ":  "https://ghe.example.com",
		"https://ghe.example.com:8443": "https://ghe.example.com:8443",
		"http://git.internal":          "http://git.internal", // a forge inside a network may not have a certificate
		"https://example.com/ghe":      "https://example.com/ghe",
		"https://example.com/ghe/":     "https://example.com/ghe", // a forge served under a path keeps it
		"HTTPS://Example.COM":          "https://Example.COM",
		"https://example.com/a%20b":    "https://example.com/a%20b",
	} {
		got, err := ForgeURL(in)
		if err != nil || got != want {
			t.Errorf("ForgeURL(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
}

// The address reaches every signed-in browser as a place to go. Anything that is not a plain
// web address, or that has something a path would then be appended to, is refused.
func TestTheForgeAddressRefusesWhatIsNotAPlainWebAddress(t *testing.T) {
	for _, bad := range []string{
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"ftp://example.com",
		"file:///etc/passwd",
		"//example.com",          // no scheme
		"example.com",            // no scheme
		"github.com/owner",       // no scheme
		"https://",               // no host
		"https:///path",          // no host
		"https://user:pass@host", // a credential in a link
		"https://user@host",
		"https://example.com?x=1", // something to append a path to
		"https://example.com/?x=1",
		"https://example.com?",
		"https://example.com#frag",
		"https://exa mple.com",  // a space
		"https://exam\nple.com", // a control character inside it, which the trim does not reach
		"https://example.com/a\nb",
		"https://example.com/a\x00b",
		"https://example.com:notaport",
	} {
		if got, err := ForgeURL(bad); err == nil {
			t.Errorf("ForgeURL(%q) = %q, want a refusal", bad, got)
		}
	}
}

func TestAServerWithAnAddressItCannotUseDoesNotStart(t *testing.T) {
	_, err := New(Config{ForgeURL: "javascript:alert(1)", DB: testDB(t)})
	if err == nil || !strings.Contains(err.Error(), "the forge address") {
		t.Fatalf("err = %v, want it to name the forge address", err)
	}
}

func forgeOf(t *testing.T, page string) string {
	t.Helper()
	return html.UnescapeString(between(t, page, `<meta name="nitpick-forge" content="`, `">`))
}

func TestThePageTellsTheAppWhichForgeToLinkTo(t *testing.T) {
	for name, tc := range map[string]struct{ set, want string }{
		"the default":   {"", "https://github.com"},
		"an enterprise": {"https://ghe.example.com/", "https://ghe.example.com"},
		"under a path":  {"https://example.com/git", "https://example.com/git"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, Config{
				Components: []Component{&stubComponent{name: "stub"}}, Providers: []Provider{fakeProvider{id: "fake"}},
				Assets: builtAssets(), ForgeURL: tc.set,
			})
			e.signIn("alice")
			_, page := e.do("GET", "/ui/", nil, nil)
			if got := forgeOf(t, page); got != tc.want {
				t.Errorf("the page names %q, want %q", got, tc.want)
			}
		})
	}
}

// The address is written into an attribute. One with an ampersand reaches the app whole,
// and one cannot end the attribute and add markup of its own.
func TestTheForgeAddressIsEscapedWhereThePageWritesIt(t *testing.T) {
	e := newEnv(t, Config{
		Components: []Component{&stubComponent{name: "stub"}}, Providers: []Provider{fakeProvider{id: "fake"}},
		Assets: builtAssets(), ForgeURL: `https://example.com/a&b"c`,
	})
	e.signIn("alice")
	_, page := e.do("GET", "/ui/", nil, nil)
	if strings.Contains(page, `a&b"c`) {
		t.Fatalf("the address was written unescaped:\n%s", page)
	}
	if got := forgeOf(t, page); !strings.Contains(got, "a&b") {
		t.Errorf("the app would read %q, which has lost the ampersand", got)
	}
	if strings.Count(page, `name="nitpick-forge"`) != 1 {
		t.Error("the tag was written more than once, or its attribute was ended early")
	}
}

// The sign-in page and the placeholder carry no forge: they are not the app, and a
// link built on them would be a link nobody asked for.
func TestOnlyTheAppShellCarriesTheForge(t *testing.T) {
	e := newEnv(t, Config{
		Components: []Component{&stubComponent{name: "stub"}}, Providers: []Provider{fakeProvider{id: "fake"}},
		Assets: builtAssets(), ForgeURL: "https://ghe.example.com",
	})
	_, login := e.do("GET", "/auth/login", nil, nil)
	if strings.Contains(login, "nitpick-forge") {
		t.Errorf("the sign-in page names a forge:\n%s", login)
	}
}
