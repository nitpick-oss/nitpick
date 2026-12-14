package observability

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
)

const (
	fakeURL    = "https://investigation.example.com"
	fakeEnvKey = "inv_FAKE-ENV-KEY-0001"
	fakeFile   = "inv_FAKE-FILE-KEY-0002"
	fakeStore  = "inv_FAKE-STORE-KEY-0003"
)

type memRing struct{ m map[string]string }

func newRing() *memRing { return &memRing{m: map[string]string{}} }

func (r *memRing) Get(_ context.Context, a string) (string, bool, error) {
	v, ok := r.m[a]
	return v, ok, nil
}
func (r *memRing) Set(a, v string) error { r.m[a] = v; return nil }
func (r *memRing) Delete(a string) (bool, error) {
	_, ok := r.m[a]
	delete(r.m, a)
	return ok, nil
}

type brokenRing struct{ memRing }

func (*brokenRing) Set(string, string) error { return errors.New("no keystore") }
func (*brokenRing) Get(context.Context, string) (string, bool, error) {
	return "", false, errors.New("no keystore")
}

func keyFile(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func allThree(t *testing.T) (config.InvestigationExport, *Keys, func(string) string) {
	t.Helper()
	ring := newRing()
	keys := NewKeys(ring, t.TempDir())
	if _, err := keys.Save(fakeURL, fakeStore); err != nil {
		t.Fatal(err)
	}
	cfg := config.InvestigationExport{URL: fakeURL, KeyEnv: "FAKE_VAR", KeyFile: keyFile(t, fakeFile+"\n", 0o600)}
	return cfg, keys, env(map[string]string{"FAKE_VAR": fakeEnvKey})
}

func TestKeyResolutionOrderIsEnvThenFileThenKeystore(t *testing.T) {
	cfg, keys, getenv := allThree(t)
	ctx := t.Context()
	got, err := ResolveKey(ctx, cfg, getenv, keys)
	if err != nil || got.Key != fakeEnvKey || got.Source != SourceEnv {
		t.Fatalf("all three set: %q %s %v, want the env key", got.Key, got.Source, err)
	}
	got, err = ResolveKey(ctx, cfg, env(nil), keys)
	if err != nil || got.Key != fakeFile || got.Source != SourceFile {
		t.Fatalf("env unset: %q %s %v, want the file key trimmed", got.Key, got.Source, err)
	}
	cfg.KeyFile = ""
	got, err = ResolveKey(ctx, cfg, env(nil), keys)
	if err != nil || got.Key != fakeStore || got.Source != SourceKeystore {
		t.Fatalf("env and file unset: %q %s %v, want the keystore key", got.Key, got.Source, err)
	}
}

func TestKeyResolutionFailuresNameTheSourcesAndNeverTheKey(t *testing.T) {
	fakes := []string{fakeEnvKey, fakeFile, fakeStore}
	check := func(name string, err error, wants ...string) {
		t.Helper()
		if !errors.Is(err, ErrNoKey) {
			t.Fatalf("%s: err = %v, want ErrNoKey", name, err)
		}
		for _, w := range wants {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q does not mention %q", name, err, w)
			}
		}
		for _, f := range fakes {
			if strings.Contains(err.Error(), f) || strings.Contains(err.Error(), "FAKE-") {
				t.Errorf("%s: the error repeats key text: %v", name, err)
			}
		}
	}
	empty := NewKeys(newRing(), t.TempDir())
	_, err := ResolveKey(t.Context(), config.InvestigationExport{URL: fakeURL, KeyEnv: "FAKE_VAR"}, env(map[string]string{"FAKE_VAR": "  "}), empty)
	check("blank env", err, "key_env FAKE_VAR", "keystore")

	// A key that is present but cannot be used must not be quoted either: the
	// variable holds a fake key and the file next to it is unreadable by mode.
	if runtime.GOOS != "windows" {
		cfg := config.InvestigationExport{URL: fakeURL, KeyEnv: "FAKE_VAR", KeyFile: keyFile(t, fakeFile, 0o644)}
		_, err = ResolveKey(t.Context(), cfg, env(map[string]string{"FAKE_VAR": ""}), empty)
		check("bad file beside an empty variable", err, "key_file")
	}

	_, err = ResolveKey(t.Context(), config.InvestigationExport{URL: fakeURL, KeyFile: filepath.Join(t.TempDir(), "missing")}, env(nil), empty)
	check("missing file", err, "key_file", "does not exist")

	_, err = ResolveKey(t.Context(), config.InvestigationExport{URL: fakeURL, KeyFile: t.TempDir()}, env(nil), empty)
	check("directory", err, "not a regular file")

	_, err = ResolveKey(t.Context(), config.InvestigationExport{URL: fakeURL, KeyFile: keyFile(t, " \n", 0o600)}, env(nil), empty)
	check("empty file", err, "is empty")

	if runtime.GOOS != "windows" {
		_, err = ResolveKey(t.Context(), config.InvestigationExport{URL: fakeURL, KeyFile: keyFile(t, fakeFile, 0o640)}, env(nil), empty)
		check("group readable file", err, "other users")
	}
	_, err = ResolveKey(t.Context(), config.InvestigationExport{URL: fakeURL}, env(nil), empty)
	check("nothing configured", err, "no entry")
}

func TestAFileKeyDoesNotShadowAnUsableKeystoreKeyWhenTheFileIsBad(t *testing.T) {
	keys := NewKeys(newRing(), t.TempDir())
	if _, err := keys.Save(fakeURL, fakeStore); err != nil {
		t.Fatal(err)
	}
	cfg := config.InvestigationExport{URL: fakeURL, KeyFile: filepath.Join(t.TempDir(), "missing")}
	got, err := ResolveKey(t.Context(), cfg, env(nil), keys)
	if err != nil || got.Source != SourceKeystore {
		t.Fatalf("got %s %v, want the keystore after a bad file", got.Source, err)
	}
}

func TestKeyFallsBackToAnOwnerOnlyFileWhenThereIsNoKeystore(t *testing.T) {
	dir := t.TempDir()
	keys := NewKeys(&brokenRing{}, dir)
	where, err := keys.Save(fakeURL, fakeStore)
	if err != nil || where != filepath.Join(dir, keyFileName) {
		t.Fatalf("Save = %q, %v", where, err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(where); info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("fallback file mode %v lets others read the key", info.Mode().Perm())
		}
	}
	got, err := ResolveKey(t.Context(), config.InvestigationExport{URL: fakeURL}, env(nil), keys)
	if err != nil || got.Key != fakeStore || got.Source != SourceKeystore {
		t.Fatalf("got %q %s %v", got.Key, got.Source, err)
	}
	if removed, err := keys.Delete(fakeURL); err != nil || !removed {
		t.Fatalf("Delete = %v, %v", removed, err)
	}
	if _, err := os.Stat(where); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the key file is still there: %v", err)
	}
}

func TestEnableWritesOnlyTheObservabilityBlockAndKeepsTheKeyOutOfIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), config.UserFile)
	before := "# mine\nmodels:\n  default: {provider: openai, model: gpt-4o}\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := NewKeys(newRing(), t.TempDir())
	res, err := Enable(t.Context(), keys, env(nil), EnableOptions{URL: fakeURL + "/", Key: fakeStore, ConfigPath: path, ServiceName: "box"})
	if err != nil || !res.KeyReady || res.Source != SourceKeystore || res.URL != fakeURL {
		t.Fatalf("Enable = %+v, %v", res, err)
	}
	raw, _ := os.ReadFile(filepath.Clean(path))
	if strings.Contains(string(raw), "FAKE-") || !strings.Contains(string(raw), "# mine") || !strings.Contains(string(raw), "gpt-4o") {
		t.Fatalf("the file leaked the key or lost its content:\n%s", raw)
	}
	cfg, _ := config.ReadObservability(path)
	if err := cfg.Validate(); err != nil || cfg.ServiceName != "box" {
		t.Fatalf("written section does not validate: %v %+v", err, cfg)
	}
}

func TestEnableRefusesBadInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), config.UserFile)
	keys := NewKeys(newRing(), t.TempDir())
	cases := map[string]EnableOptions{
		"no url":         {ConfigPath: path, Key: fakeStore},
		"remote http":    {URL: "http://i.example.com", ConfigPath: path, Key: fakeStore},
		"url creds":      {URL: "https://u:" + fakeStore + "@i.example.com", ConfigPath: path, Key: fakeStore},
		"two sources":    {URL: fakeURL, ConfigPath: path, Key: fakeStore, KeyEnv: "FAKE_VAR"},
		"no source":      {URL: fakeURL, ConfigPath: path},
		"no config file": {URL: fakeURL, Key: fakeStore},
		"key in env arg": {URL: fakeURL, ConfigPath: path, KeyEnv: fakeStore},
	}
	for name, o := range cases {
		_, err := Enable(t.Context(), keys, env(nil), o)
		if err == nil {
			t.Errorf("%s accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "FAKE-") {
			t.Errorf("%s: the error repeats key text: %v", name, err)
		}
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a refused enable still wrote the configuration file")
	}
}

func TestDisableTurnsTracingOffAndForgetsTheKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), config.UserFile)
	keys := NewKeys(newRing(), t.TempDir())
	if _, err := Enable(t.Context(), keys, env(nil), EnableOptions{URL: fakeURL, Key: fakeStore, ConfigPath: path}); err != nil {
		t.Fatal(err)
	}
	res, err := Disable(keys, path)
	if err != nil || !res.ConfigChanged || !res.KeyRemoved {
		t.Fatalf("Disable = %+v, %v", res, err)
	}
	cfg, _ := config.ReadObservability(path)
	if cfg.Enabled {
		t.Fatal("still enabled")
	}
	if _, _, ok, _ := keys.Load(t.Context(), fakeURL); ok {
		t.Fatal("the key is still stored")
	}
	if res, err := Disable(keys, path); err != nil || res.ConfigChanged || res.KeyRemoved {
		t.Fatalf("second Disable = %+v, %v", res, err)
	}
}
