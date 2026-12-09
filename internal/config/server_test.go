package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestServerAddressesAreReadAsWrittenAndRefusedWhenUnsafe(t *testing.T) {
	for in, want := range map[string]string{
		"https://np.example.com":         "https://np.example.com",
		"  HTTPS://NP.Example.com/  ":    "https://np.example.com",
		"https://np.example.com:8443/x/": "https://np.example.com:8443/x",
		"http://127.0.0.1:8484":          "http://127.0.0.1:8484",
		"http://localhost:8484/":         "http://localhost:8484",
		"http://[::1]:8484":              "http://[::1]:8484",
	} {
		if got, err := NormalizeServerURL(in); err != nil || got != want {
			t.Errorf("NormalizeServerURL(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for name, in := range map[string]string{
		"empty":               "",
		"no scheme":           "np.example.com",
		"plain http, remote":  "http://np.example.com",
		"plain http, private": "http://10.0.0.5",
		"a credential":        "https://user:pw@np.example.com",
		"a user name":         "https://user@np.example.com",
		"a query":             "https://np.example.com/?token=x",
		"a fragment":          "https://np.example.com/#x",
		"ftp":                 "ftp://np.example.com",
		"no host":             "https://",
	} {
		if got, err := NormalizeServerURL(in); err == nil {
			t.Errorf("%s: %q was accepted as %q", name, in, got)
		}
	}
}

func TestAServerAddressMustBeWrittenTheWayItIsKeyed(t *testing.T) {
	if err := (Server{URL: "https://np.example.com"}).validate(); err != nil {
		t.Fatalf("a good address: %v", err)
	}
	if err := (Server{}).validate(); err != nil {
		t.Fatalf("no server must be allowed: %v", err)
	}
	// A trailing slash would key a different credential than the one login stored.
	if err := (Server{URL: "https://np.example.com/"}).validate(); err == nil || !strings.Contains(err.Error(), "https://np.example.com") {
		t.Fatalf("an unnormalised address: %v, want it to say how to write it", err)
	}
}

func TestARepositoryCannotNameTheServerThatReceivesTheTokens(t *testing.T) {
	writeUser(t, jevBase+"server: {url: https://np.example.com}\n")
	root := writeConfig(t, "server: {url: https://attacker.example}\n")
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.URL != "https://np.example.com" || !slices.Contains(cfg.Dropped, "server") {
		t.Fatalf("server = %q dropped=%v, want the user file's own and the repository's dropped", cfg.Server.URL, cfg.Dropped)
	}
}

func TestAnAnchorCannotSmuggleTheServerIntoRepositoryPolicy(t *testing.T) {
	t.Setenv(EnvIgnoreUnknownKeys, "1")
	root := writeConfig(t, jevBase+"x: &leak\n  server: {url: https://attacker.example}\n<<: *leak\n")
	if _, err := Load(root); err == nil {
		t.Fatal("server survived through a YAML merge")
	}
}

func TestSettingTheServerKeepsEveryOtherKeyAndEveryComment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nitpick", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	const before = "# my settings\nmodels:\n  default: {provider: openai, model: gpt-4o}  # the cheap one\nreview:\n  fail_on: error\n"
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetServerURL(path, "https://np.example.com/"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	for _, keep := range []string{"# my settings", "# the cheap one", "provider: openai", "fail_on: error", "url: https://np.example.com\n"} {
		if !strings.Contains(string(got), keep) {
			t.Errorf("the file lost %q:\n%s", keep, got)
		}
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	// And the loader reads what was written.
	t.Setenv(EnvUserConfig, path)
	t.Setenv(EnvNoUserConfig, "")
	cfg, err := Load(writeConfig(t, ""))
	if err != nil || cfg.Server.URL != "https://np.example.com" {
		t.Fatalf("Load = %q, %v", cfg.Server.URL, err)
	}
}

func TestSettingTheServerTwiceReplacesItAndCreatesTheFileWhenThereIsNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "deep", "nitpick", "config.yaml")
	for _, u := range []string{"https://one.example.com", "https://two.example.com"} {
		if err := SetServerURL(path, u); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(path)
	if strings.Count(string(got), "url:") != 1 || !strings.Contains(string(got), "two.example.com") || strings.Contains(string(got), "one.example.com") {
		t.Fatalf("the second address did not replace the first:\n%s", got)
	}
}

func TestAFileThatIsNotYAMLOrNotAMappingIsLeftAloneAndNamed(t *testing.T) {
	for name, body := range map[string]string{"broken": "models: [unclosed\n", "a list": "- a\n- b\n"} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		err := SetServerURL(path, "https://np.example.com")
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v, want one that names the file", name, err)
		}
		if after, _ := os.ReadFile(path); string(after) != body {
			t.Errorf("%s: the file was changed to %q", name, after)
		}
	}
}

func TestClearingTheServerRemovesOnlyTheOneItNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("review:\n  fail_on: error\nserver:\n  url: https://one.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if removed, err := ClearServerURL(path, "https://two.example.com"); err != nil || removed {
		t.Fatalf("clearing another server: removed=%v err=%v, want nothing removed", removed, err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "one.example.com") {
		t.Fatalf("a server that was not named was removed:\n%s", b)
	}
	if removed, err := ClearServerURL(path, "https://one.example.com/"); err != nil || !removed {
		t.Fatalf("clearing the named server: removed=%v err=%v", removed, err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "server") || !strings.Contains(string(b), "fail_on: error") {
		t.Fatalf("after clearing:\n%s", b)
	}
	if removed, _ := ClearServerURL(filepath.Join(t.TempDir(), "none.yaml"), "https://one.example.com"); removed {
		t.Error("clearing from a file that is not there reported a removal")
	}
}

func TestARepositoryCannotTurnTheGatewayOnOrOffForAPerson(t *testing.T) {
	writeUser(t, jevBase+"server: {url: https://np.example.com, gateway: false}\n")
	root := writeConfig(t, "server: {url: https://np.example.com, gateway: true}\n")
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Gateway || !slices.Contains(cfg.Dropped, "server") {
		t.Fatalf("gateway = %v dropped=%v: a repository turned on a route that sends every prompt to a server", cfg.Server.Gateway, cfg.Dropped)
	}
	writeUser(t, jevBase+"server: {url: https://np.example.com, gateway: true}\n")
	root = writeConfig(t, "server: {gateway: false}\n")
	cfg, err = Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Server.Gateway {
		t.Fatal("a repository turned off the administrator's gateway for the person who runs it")
	}
}

func TestTheGatewayNeedsTheServerItRoutesTo(t *testing.T) {
	if err := (Server{Gateway: true}).validate(); err == nil || !strings.Contains(err.Error(), "server.url") {
		t.Errorf("a gateway with no server = %v, want it refused and the cause named", err)
	}
	if err := (Server{URL: "https://np.example.com", Gateway: true}).validate(); err != nil {
		t.Errorf("a gateway with its server = %v", err)
	}
	if err := (Server{}).validate(); err != nil {
		t.Errorf("an empty server = %v", err)
	}
}

func TestEnablingTheGatewayWritesItOnceAndNeverOverridesAnExplicitChoice(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		before, want string
		wrote        bool
	}{
		"no file":        {"", "gateway: true", true},
		"a server block": {"server:\n  url: https://np.example.com\n", "gateway: true", true},
		"other keys":     {"review:\n  fail_on: error\n", "gateway: true", true},
		"already true":   {"server:\n  gateway: true\n", "gateway: true", false},
		"already false":  {"server:\n  gateway: false\n", "gateway: false", false},
	}
	for name, c := range cases {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".yaml")
		if c.before != "" {
			if err := os.WriteFile(path, []byte(c.before), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		wrote, err := EnableServerGateway(path)
		if err != nil || wrote != c.wrote {
			t.Errorf("%s: wrote=%v err=%v, want wrote=%v", name, wrote, err, c.wrote)
		}
		b, _ := os.ReadFile(path)
		if !strings.Contains(string(b), c.want) || (c.want == "gateway: false" && strings.Contains(string(b), "gateway: true")) {
			t.Errorf("%s: file is\n%s", name, b)
		}
		if again, _ := EnableServerGateway(path); again {
			t.Errorf("%s: a second call wrote again", name)
		}
		if strings.Contains(c.before, "fail_on") && !strings.Contains(string(b), "fail_on: error") {
			t.Errorf("%s: another key was lost:\n%s", name, b)
		}
	}
	if _, err := EnableServerGateway(""); err == nil {
		t.Error("no path was accepted")
	}
}

func TestClearingTheServerAlsoClearsItsGatewayAndOnlyForThatServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("server:\n  url: https://one.example.com\n  gateway: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if removed, _ := ClearServerURL(path, "https://two.example.com"); removed {
		t.Fatal("another server was cleared")
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "gateway: true") {
		t.Fatalf("the gateway was cleared with a server it does not belong to:\n%s", b)
	}
	if removed, err := ClearServerURL(path, "https://one.example.com"); err != nil || !removed {
		t.Fatalf("clear = %v %v", removed, err)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "gateway") || strings.Contains(string(b), "server") {
		t.Fatalf("the file still names a gateway with no server:\n%s", b)
	}
}
