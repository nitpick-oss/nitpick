package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/database"
	"github.com/nitpick-oss/nitpick/internal/database/databasetest"
	"github.com/nitpick-oss/nitpick/internal/notary"
	"github.com/nitpick-oss/nitpick/internal/server/access"
	"github.com/nitpick-oss/nitpick/internal/server/gateway"
	"github.com/nitpick-oss/nitpick/internal/server/gateway/seal"
	"github.com/nitpick-oss/nitpick/internal/telemetry"
)

const gatewayAuth = "auth:\n  password:\n    users_file: USERS\nroles:\n  - {role: admin, provider: password, user: alice}\n"

func newKeyFile(t *testing.T, dir, name string) (path string, key seal.Key) {
	t.Helper()
	text, err := seal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	k, err := seal.ParseKey(text)
	if err != nil {
		t.Fatal(err)
	}
	return writeFile(t, dir, name, text+"\n", 0o600), k
}

// gatewayOptions builds options for a configuration. Insights gets a token so that only the
// gateway can be what refuses.
func gatewayOptions(t *testing.T, yaml string) *options {
	t.Helper()
	users := writeFile(t, t.TempDir(), "users", quickUser, 0o600)
	o := &options{addr: "x", databaseURL: databasetest.URL(t), oidcIssuer: notary.GitHubIssuer}
	o.config = writeFile(t, t.TempDir(), "server.yaml", strings.ReplaceAll(yaml, "USERS", users), 0o600)
	return o
}

func TestTheGatewayStartsWithAMasterKeyAndTheAccessComponentAndShowsInHealth(t *testing.T) {
	keys := t.TempDir()
	master, _ := newKeyFile(t, keys, "master")
	o := gatewayOptions(t, "components: [notary, access, gateway]\n"+gatewayAuth+"gateway:\n  master_key_file: "+master+"\n")
	handler, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatalf("a valid gateway configuration was refused: %v", err)
	}
	defer closeStore()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "gateway: ok") {
		t.Fatalf("/healthz = %d %s, want gateway ok", rec.Code, rec.Body.String())
	}
	// Its admin routes need a signed-in administrator: with no session there is no answer.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/gateway/admin/providers", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("GET providers with no session = %d, want 401", rec.Code)
	}
}

func TestAGatewayThatCouldNotBeManagedOrCouldNotSealIsRefusedAtStartAndNamesWhy(t *testing.T) {
	keys := t.TempDir()
	master, _ := newKeyFile(t, keys, "master")
	garbage := writeFile(t, keys, "garbage", "not-a-key-hunter2", 0o600)
	for name, tc := range map[string]struct{ yaml, want string }{
		"no master key":          {"components: [notary, access, gateway]\n" + gatewayAuth, "master_key_file is required"},
		"no access component":    {"components: [notary, gateway]\n" + gatewayAuth + "gateway:\n  master_key_file: " + master + "\n", "access component"},
		"a key with no gateway":  {"components: [notary, access]\n" + gatewayAuth + "gateway:\n  master_key_file: " + master + "\n", "not in components"},
		"a missing key file":     {"components: [notary, access, gateway]\n" + gatewayAuth + "gateway:\n  master_key_file: " + filepath.Join(keys, "nope") + "\n", "nope"},
		"a key that is garbage":  {"components: [notary, access, gateway]\n" + gatewayAuth + "gateway:\n  master_key_file: " + garbage + "\n", "openssl rand -base64 32"},
		"the old key is the key": {"components: [notary, access, gateway]\n" + gatewayAuth + "gateway:\n  master_key_file: " + master + "\n  previous_key_files: [" + master + "]\n", "other files"},
	} {
		t.Run(name, func(t *testing.T) {
			_, closeStore, err := build(context.Background(), gatewayOptions(t, tc.yaml), quiet)
			if err == nil {
				closeStore()
				t.Fatal("a gateway that cannot work was started")
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "gateway") {
				t.Errorf("err = %v, want it to name the gateway and %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the error repeats the contents of a key file: %v", err)
			}
		})
	}
}

func seedProvider(t *testing.T, dbURL string, sealer *seal.Sealer, name string) {
	t.Helper()
	ctx := context.Background()
	db, err := database.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx, append(access.Models(), gateway.Models()...)...); err != nil {
		t.Fatal(err)
	}
	st, err := gateway.NewStore(db, sealer, access.NewStore(db))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateProvider(ctx, gateway.NewProvider{Name: name, Kind: gateway.KindOpenAI, BaseURL: gateway.SuggestedBaseURL(gateway.KindOpenAI), APIKey: "not-a-real-key-" + name}, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestAServerWhoseProviderIsSealedUnderAKeyItWasNotGivenRefusesToStart(t *testing.T) {
	keys := t.TempDir()
	oldPath, oldKey := newKeyFile(t, keys, "old")
	newPath, _ := newKeyFile(t, keys, "new")
	o := gatewayOptions(t, "components: [notary, access, gateway]\n"+gatewayAuth+"gateway:\n  master_key_file: "+newPath+"\n")
	oldSealer, _ := seal.New(oldKey)
	seedProvider(t, o.databaseURL, oldSealer, "openai-main")

	_, closeStore, err := build(context.Background(), o, quiet)
	if err == nil {
		closeStore()
		t.Fatal("started with a provider key that cannot be opened")
	}
	if !strings.Contains(err.Error(), "openai-main") || !strings.Contains(err.Error(), oldKey.ID()) || !strings.Contains(err.Error(), "previous_key_files") {
		t.Errorf("err = %v, want it to name the provider, the key id and the fix", err)
	}

	// Giving it the old key as a previous key lets it start, and says the keys await rotation.
	o2 := &options{addr: "x", databaseURL: o.databaseURL, oidcIssuer: notary.GitHubIssuer}
	users := writeFile(t, t.TempDir(), "users", quickUser, 0o600)
	o2.config = writeFile(t, t.TempDir(), "server.yaml", strings.ReplaceAll("components: [notary, access, gateway]\n"+gatewayAuth+"gateway:\n  master_key_file: "+newPath+"\n  previous_key_files: ["+oldPath+"]\n", "USERS", users), 0o600)
	var logs bytes.Buffer
	_, closeStore, err = build(context.Background(), o2, newBufferLogger(&logs))
	if err != nil {
		t.Fatalf("with the old key as a previous key: %v", err)
	}
	closeStore()
	if !strings.Contains(logs.String(), "earlier master key") || !strings.Contains(logs.String(), "rotate-gateway-key") || !strings.Contains(logs.String(), "keys=1") {
		t.Errorf("no warning that keys await rotation, naming the command: %s", logs.String())
	}
}

func TestRotatingTheMasterKeyFromTheCommandLineMovesTheKeysAndTheOldFileCanThenGo(t *testing.T) {
	keys := t.TempDir()
	oldPath, oldKey := newKeyFile(t, keys, "old")
	newPath, newKey := newKeyFile(t, keys, "new")
	dbURL := databasetest.URL(t)
	oldSealer, _ := seal.New(oldKey)
	seedProvider(t, dbURL, oldSealer, "p1")
	seedProvider(t, dbURL, oldSealer, "p2")
	users := writeFile(t, t.TempDir(), "users", quickUser, 0o600)
	yaml := func(extra string) string {
		return writeFile(t, t.TempDir(), "server.yaml", strings.ReplaceAll("components: [notary, access, gateway]\n"+gatewayAuth+"gateway:\n  master_key_file: "+newPath+"\n"+extra, "USERS", users), 0o600)
	}

	var out, errOut bytes.Buffer
	code := run([]string{"rotate-gateway-key", "-config", yaml("  previous_key_files: [" + oldPath + "]\n"), "-database-url", dbURL}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "2 provider keys are now sealed under key "+newKey.ID()) {
		t.Fatalf("rotate = %d, out %q, err %q", code, out.String(), errOut.String())
	}
	// Now the server starts with only the new key, which it would not have before.
	o := &options{addr: "x", databaseURL: dbURL, oidcIssuer: notary.GitHubIssuer, config: yaml("")}
	_, closeStore, err := build(context.Background(), o, quiet)
	if err != nil {
		t.Fatalf("after rotating, the new key alone: %v", err)
	}
	closeStore()
	out.Reset()
	if code := run([]string{"rotate-gateway-key", "-config", yaml(""), "-database-url", dbURL}, strings.NewReader(""), &out, &errOut); code != 0 || !strings.Contains(out.String(), "0 provider keys") {
		t.Errorf("a second rotation = %d %q, want 0 moved", code, out.String())
	}
}

func TestRotatingNeedsAConfigurationThatTurnsTheGatewayOn(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"rotate-gateway-key"}, strings.NewReader(""), &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "-config is required") {
		t.Errorf("no -config = %d %q", code, errOut.String())
	}
	off := writeFile(t, t.TempDir(), "off.yaml", "components: [notary]\n", 0o600)
	errOut.Reset()
	if code := run([]string{"rotate-gateway-key", "-config", off, "-database-url", databasetest.URL(t)}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "does not turn the gateway on") {
		t.Errorf("a configuration without the gateway = %d %q", code, errOut.String())
	}
}

func TestGatewayKeygenPrintsAKeyTheServerReadsAndNothingElse(t *testing.T) {
	seen := map[string]bool{}
	for range 3 {
		var out, errOut bytes.Buffer
		if code := run([]string{"gateway-keygen"}, strings.NewReader(""), &out, &errOut); code != 0 || errOut.Len() != 0 {
			t.Fatalf("gateway-keygen = %d, stderr %q", code, errOut.String())
		}
		text := strings.TrimSuffix(out.String(), "\n")
		if strings.Contains(text, "\n") || strings.Contains(text, " ") {
			t.Fatalf("the output is more than a key: %q", out.String())
		}
		if _, err := seal.ParseKey(text); err != nil {
			t.Fatalf("the server cannot read what gateway-keygen printed: %v", err)
		}
		seen[text] = true
		// Written to a file as the docs say, it loads.
		p := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(p, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := seal.ReadKeyFile(p); err != nil {
			t.Fatalf("a keygen file does not load: %v", err)
		}
	}
	if len(seen) != 3 {
		t.Errorf("three runs gave %d different keys", len(seen))
	}
}

func TestADatabaseKeyIsNeverLoggedByTheGatewayStartUp(t *testing.T) {
	keys := t.TempDir()
	master, _ := newKeyFile(t, keys, "master")
	text, _ := os.ReadFile(master)
	o := gatewayOptions(t, "components: [notary, access, gateway]\n"+gatewayAuth+"gateway:\n  master_key_file: "+master+"\n")
	var logs bytes.Buffer
	_, closeStore, err := build(context.Background(), o, newBufferLogger(&logs))
	if err != nil {
		t.Fatal(err)
	}
	closeStore()
	if strings.Contains(logs.String(), strings.TrimSpace(string(text))) {
		t.Errorf("the start-up log contains the master key: %s", logs.String())
	}
}

func newBufferLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestAMasterKeyFileOtherAccountsCanReadIsWarnedAboutAndStillUsed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are not the permission model on Windows")
	}
	keys := t.TempDir()
	master, _ := newKeyFile(t, keys, "master")
	if err := os.Chmod(master, 0o644); err != nil {
		t.Fatal(err)
	}
	o := gatewayOptions(t, "components: [notary, access, gateway]\n"+gatewayAuth+"gateway:\n  master_key_file: "+master+"\n")
	var logs bytes.Buffer
	_, closeStore, err := build(context.Background(), o, newBufferLogger(&logs))
	if err != nil {
		t.Fatalf("a group-readable key file stopped the server, which would make a Kubernetes secret mount undeployable: %v", err)
	}
	closeStore()
	if !strings.Contains(logs.String(), "readable by every account") || !strings.Contains(logs.String(), master) {
		t.Errorf("no warning about the key file's mode: %s", logs.String())
	}
}

func TestGatewayTraceExportIsCheckedAtStartAndNamesWhatIsWrong(t *testing.T) {
	keys := t.TempDir()
	master, _ := newKeyFile(t, keys, "master")
	on := "components: [notary, access, gateway]\n" + gatewayAuth + "gateway:\n  master_key_file: " + master + "\n  observability:\n    enabled: true\n"
	for name, tc := range map[string]struct{ yaml, env, want string }{
		"no endpoint":              {on + "    exporter: otlp\n", "", "observability.endpoint"},
		"a bad sample ratio":       {on + "    endpoint: http://127.0.0.1:1\n    sample_ratio: 2\n", "", "sample_ratio"},
		"langfuse is not offered":  {on + "    exporter: langfuse\n", "", "must be otlp"},
		"headers_env is not set":   {on + "    endpoint: http://127.0.0.1:1\n    headers_env: NP_TRACE_TEST_HEADERS\n", "", "NP_TRACE_TEST_HEADERS"},
		"on with the gateway off":  {"components: [notary, access]\n" + gatewayAuth + "gateway:\n  observability:\n    enabled: true\n    endpoint: http://127.0.0.1:1\n", "", "not in components"},
		"an unknown observability": {on + "    endpoint: http://127.0.0.1:1\n    nonsense: 1\n", "", "nonsense"},
	} {
		t.Run(name, func(t *testing.T) {
			_, closeStore, err := build(context.Background(), gatewayOptions(t, tc.yaml), quiet)
			if err == nil {
				closeStore()
				t.Fatal("trace export that cannot work was started")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestGatewayTraceExportStartsAndFlushesSpansOnShutdown(t *testing.T) {
	var (
		mu   sync.Mutex
		hits int
		auth string
	)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/v1/traces" {
			hits++
			auth = r.Header.Get("Authorization")
		}
	}))
	defer collector.Close()
	t.Setenv("NP_TRACE_TEST_HEADERS", "Authorization=Bearer test-project-key")
	keys := t.TempDir()
	master, _ := newKeyFile(t, keys, "master")
	yaml := "components: [notary, access, gateway]\n" + gatewayAuth + "gateway:\n  master_key_file: " + master +
		"\n  observability:\n    enabled: true\n    endpoint: " + collector.URL + "\n    headers_env: NP_TRACE_TEST_HEADERS\n    capture_content: false\n"
	cfg, err := loadConfig(gatewayOptions(t, yaml).config)
	if err != nil {
		t.Fatal(err)
	}
	tracer, err := telemetry.Build(cfg.Gateway.Observability, quiet)
	if err != nil {
		t.Fatalf("a valid trace configuration was refused: %v", err)
	}
	_, sp := tracer.Start(context.Background(), "gateway.chat", telemetry.KindGeneration)
	sp.End(nil)
	if err := tracer.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits == 0 || auth != "Bearer test-project-key" {
		t.Errorf("collector saw %d exports with auth %q, want the span flushed with the configured header", hits, auth)
	}

	_, closeStore, err := build(context.Background(), gatewayOptions(t, yaml), quiet)
	if err != nil {
		t.Fatalf("a gateway with trace export was refused: %v", err)
	}
	closeStore()
}
