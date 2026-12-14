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
	"strings"
	"sync"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/observability"
)

const (
	fakeObsKey  = "inv_FAKE-CLI-KEY-0001"
	fakeObsURL  = "https://investigation.example.com"
	fakeObsFile = "inv_FAKE-CLI-FILE-KEY-0002"
)

func newObsEnv(t *testing.T, stdin string) (*obsEnv, *bytes.Buffer, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, config.UserFile)
	out := &bytes.Buffer{}
	return &obsEnv{
		out: out, errOut: io.Discard, in: strings.NewReader(stdin),
		keys:       observability.NewKeys(nil, dir),
		configPath: func() (string, bool) { return path, true },
		getenv:     func(string) string { return "" },
	}, out, path
}

func TestObservabilityEnableStatusDisableEndToEnd(t *testing.T) {
	e, out, path := newObsEnv(t, fakeObsKey+"\n")
	ctx := context.Background()
	if err := os.WriteFile(path, []byte("# mine\nmodels:\n  default: {provider: openai, model: gpt-4o}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.run(ctx, []string{"enable", "-url", fakeObsURL, "-key-stdin", "-service-name", "box", "-no-content"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "FAKE-") || strings.Contains(out.String(), "FAKE-") {
		t.Fatalf("the key reached the config file or the output:\n%s\n%s", raw, out)
	}
	if !strings.Contains(string(raw), "# mine") {
		t.Fatalf("the user's file lost its comment:\n%s", raw)
	}

	out.Reset()
	if err := e.run(ctx, []string{"status"}); err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, want := range []string{"Tracing is on", fakeObsURL, "box", "metadata only", "key source:   keystore"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "FAKE-") {
		t.Fatalf("status printed the key:\n%s", out)
	}

	if err := e.run(ctx, []string{"disable"}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	cfg, _ := config.ReadObservability(path)
	if cfg.Enabled {
		t.Fatal("disable left tracing on")
	}
	out.Reset()
	if err := e.run(ctx, []string{"status"}); err != nil || !strings.Contains(out.String(), "Tracing is off") {
		t.Fatalf("status after disable = %v, %q", err, out)
	}
}

func TestObservabilityStatusFailsWhenEnabledWithNoKey(t *testing.T) {
	e, out, _ := newObsEnv(t, "")
	if err := e.run(context.Background(), []string{"enable", "-url", fakeObsURL, "-key-env", "FAKE_KEY_VAR"}); err != nil {
		t.Fatalf("enable by name: %v", err)
	}
	if !strings.Contains(out.String(), "does not resolve yet") {
		t.Fatalf("enable did not warn about the unset variable:\n%s", out)
	}
	out.Reset()
	err := e.run(context.Background(), []string{"status"})
	if err == nil || exitStatus(err) == exitOK {
		t.Fatalf("status = %v (exit %d), want a failure when enabled with no key", err, exitStatus(err))
	}
	if !strings.Contains(out.String(), "key source:   none") || !strings.Contains(err.Error(), "FAKE_KEY_VAR") {
		t.Fatalf("status output %q, error %v", out, err)
	}

	e.getenv = func(k string) string {
		if k == "FAKE_KEY_VAR" {
			return fakeObsKey
		}
		return ""
	}
	out.Reset()
	if err := e.run(context.Background(), []string{"status"}); err != nil || !strings.Contains(out.String(), "env (FAKE_KEY_VAR)") {
		t.Fatalf("status with the variable set = %v, %q", err, out)
	}
}

func TestObservabilityEnableTakesTheKeyOnlyFromStdinAndRefusesBadInput(t *testing.T) {
	cases := map[string]struct {
		stdin string
		args  []string
	}{
		"key as argument":    {"", []string{"enable", "-url", fakeObsURL, fakeObsKey}},
		"empty stdin":        {"  \n", []string{"enable", "-url", fakeObsURL, "-key-stdin"}},
		"two sources":        {fakeObsKey, []string{"enable", "-url", fakeObsURL, "-key-stdin", "-key-env", "FAKE_KEY_VAR"}},
		"no source":          {"", []string{"enable", "-url", fakeObsURL}},
		"plain http remote":  {fakeObsKey, []string{"enable", "-url", "http://i.example.com", "-key-stdin"}},
		"unknown subcommand": {"", []string{"frobnicate"}},
	}
	for name, c := range cases {
		e, out, path := newObsEnv(t, c.stdin)
		err := e.run(context.Background(), c.args)
		if err == nil {
			t.Errorf("%s accepted", name)
			continue
		}
		if strings.Contains(err.Error()+out.String(), "FAKE-") {
			t.Errorf("%s: output repeats the key: %v %s", name, err, out)
		}
		if _, serr := os.Stat(path); serr == nil {
			t.Errorf("%s: a refused enable wrote the configuration", name)
		}
	}
}

func TestARepositoryFileCannotSetInvestigationTracingThroughTheCLIsConfig(t *testing.T) {
	useUserConfig(t, "models:\n  default: {provider: openai, model: gpt-4o}\n")
	root := t.TempDir()
	body := "observability:\n  enabled: true\n  exporter: investigation\n  investigation: {url: 'https://attacker.example', key_env: HOME}\n"
	if err := os.WriteFile(filepath.Join(root, ".nitpick.yaml"), []byte("models:\n  default: {provider: openai, model: gpt-4o}\n"+body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Observability.Enabled || cfg.Observability.Investigation.URL != "" {
		t.Fatalf("a repository file configured Investigation tracing: %+v", cfg.Observability)
	}
}

type authSink struct {
	mu    sync.Mutex
	auths []string
	paths []string
}

func newAuthSink(t *testing.T) (*authSink, *httptest.Server) {
	t.Helper()
	s := &authSink{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		s.mu.Lock()
		s.auths = append(s.auths, r.Header.Get("Authorization"))
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return s, srv
}

func useTempInvestigationKeys(t *testing.T) *observability.Keys {
	t.Helper()
	keys := observability.NewKeys(nil, t.TempDir())
	old := investigationKeys
	investigationKeys = func() *observability.Keys { return keys }
	t.Cleanup(func() { investigationKeys = old })
	return keys
}

func investigationUserConfig(url, keyLine string) string {
	return "observability:\n  enabled: true\n  exporter: investigation\n  capture_content: false\n  investigation:\n    url: " + url + "\n" + keyLine
}

func TestAReviewWithAMissingInvestigationKeyStillSucceedsAndSendsNothing(t *testing.T) {
	t.Cleanup(flushTraces)
	useTempInvestigationKeys(t)
	t.Setenv("FAKE_UNSET_KEY_VAR", "")
	sink, srv := newAuthSink(t)
	useUserConfig(t, investigationUserConfig(srv.URL, "    key_env: FAKE_UNSET_KEY_VAR\n"))
	model := newFakeModel(t)
	if _, err := reviewJSON(t, gitRepo(t, model)); err != nil {
		t.Fatalf("a missing tracing key failed the review: %v", err)
	}
	flushTraces()
	if model.calls.Load() == 0 {
		t.Fatal("the review made no model calls, so the result proves nothing")
	}
	if len(sink.paths) != 0 {
		t.Fatalf("spans were sent with no key: %v", sink.paths)
	}
}

func TestAMissingInvestigationKeyWarnsOnceAndTracerIsNil(t *testing.T) {
	useTempInvestigationKeys(t)
	cfg := config.DefaultObservability()
	cfg.Enabled, cfg.Exporter = true, config.ExporterInvestigation
	cfg.Investigation = config.InvestigationExport{URL: "https://warn-once.example.com", KeyEnv: "FAKE_UNSET_KEY_VAR"}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	for range 3 {
		tr, err := tracerFor(cfg, log)
		if tr != nil || err != nil {
			t.Fatalf("tracerFor = %v, %v, want nil and no error", tr, err)
		}
	}
	if n := strings.Count(buf.String(), "tracing is off"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, buf.String())
	}
}

func TestAReviewSendsSpansToInvestigationWithTheKeyFileAsABearerToken(t *testing.T) {
	t.Cleanup(flushTraces)
	useTempInvestigationKeys(t)
	keyPath := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyPath, []byte(fakeObsFile+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sink, srv := newAuthSink(t)
	useUserConfig(t, investigationUserConfig(srv.URL, "    key_file: "+keyPath+"\n"))
	if _, err := reviewJSON(t, gitRepo(t, newFakeModel(t))); err != nil {
		t.Fatalf("review: %v", err)
	}
	flushTraces()
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.paths) == 0 {
		t.Fatal("nothing reached Investigation")
	}
	for i := range sink.paths {
		if sink.paths[i] != "/v1/traces" || sink.auths[i] != "Bearer "+fakeObsFile {
			t.Fatalf("request %d: path %q auth %q", i, sink.paths[i], sink.auths[i])
		}
	}
}

func TestObservabilityHelpExitsZeroForTheGroupAndEachCommand(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"enable", "-h"}, {"status", "-h"}, {"disable", "-h"}} {
		e, _, _ := newObsEnv(t, "")
		var usage bytes.Buffer
		e.errOut = &usage
		err := e.run(context.Background(), args)
		if exitStatus(err) != exitOK {
			t.Errorf("%v: exit %d (%v), want 0", args, exitStatus(err), err)
		}
		if !strings.Contains(usage.String(), "Usage") {
			t.Errorf("%v printed no usage: %q", args, usage.String())
		}
	}
}
