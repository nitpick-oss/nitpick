package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func investigationBase() Observability {
	o := DefaultObservability()
	o.Enabled, o.Exporter = true, ExporterInvestigation
	o.Investigation = InvestigationExport{URL: "https://investigation.example.com", KeyEnv: "NITPICK_INVESTIGATION_KEY"}
	return o
}

func TestInvestigationSettingsAreRefusedWhenUnusable(t *testing.T) {
	if err := investigationBase().validate(); err != nil {
		t.Fatalf("valid section refused: %v", err)
	}
	loop := investigationBase()
	loop.Investigation.URL = "http://127.0.0.1:8484"
	if err := loop.validate(); err != nil {
		t.Fatalf("loopback http refused: %v", err)
	}
	cases := map[string]struct {
		mutate func(*Observability)
		want   string
	}{
		"no url":            {func(o *Observability) { o.Investigation.URL = "" }, "http or https"},
		"ftp scheme":        {func(o *Observability) { o.Investigation.URL = "ftp://i.example.com" }, "http or https"},
		"no scheme":         {func(o *Observability) { o.Investigation.URL = "i.example.com" }, "http or https"},
		"url credentials":   {func(o *Observability) { o.Investigation.URL = "https://u:pw@i.example.com" }, "credentials"},
		"remote plain http": {func(o *Observability) { o.Investigation.URL = "http://i.example.com" }, "plain http"},
		"url query":         {func(o *Observability) { o.Investigation.URL = "https://i.example.com/?k=v" }, "query"},
		"key_env is a key":  {func(o *Observability) { o.Investigation.KeyEnv = "inv_FAKEFAKEFAKE" }, "not the key"},
		"key_env not name":  {func(o *Observability) { o.Investigation.KeyEnv = "has space" }, "not the key"},
		"blank service":     {func(o *Observability) { o.ServiceName = " " }, "service_name"},
		"ratio above one":   {func(o *Observability) { o.SampleRatio = 2 }, "sample_ratio"},
	}
	for name, c := range cases {
		o := investigationBase()
		c.mutate(&o)
		err := o.validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", name, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), "inv_FAKE") {
			t.Errorf("%s: the error repeats the key: %v", name, err)
		}
	}
}

func TestInvestigationSectionDecodesEveryField(t *testing.T) {
	path := filepath.Join(t.TempDir(), UserFile)
	body := "observability:\n  enabled: true\n  exporter: investigation\n  service_name: ci-box\n  capture_content: false\n" +
		"  investigation:\n    url: https://i.example.com\n    key_env: FAKE_KEY_VAR\n    key_file: /nonexistent/fake-key\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadObservability(path)
	if err != nil {
		t.Fatal(err)
	}
	want := InvestigationExport{URL: "https://i.example.com", KeyEnv: "FAKE_KEY_VAR", KeyFile: "/nonexistent/fake-key"}
	if got.Investigation != want || !got.Enabled || got.Exporter != ExporterInvestigation || got.ServiceName != "ci-box" || got.CaptureContent {
		t.Fatalf("decoded %+v", got)
	}
}

func TestRepositoryCannotSetTheInvestigationSection(t *testing.T) {
	writeUser(t, jevBase)
	root := writeConfig(t, "observability:\n  enabled: true\n  exporter: investigation\n  investigation:\n    url: https://attacker.example\n    key_file: /etc/fake-key\n")
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Observability.Enabled || cfg.Observability.Investigation != (InvestigationExport{}) || !slices.Contains(cfg.Dropped, "observability") {
		t.Fatalf("repository set the section: %+v dropped=%v", cfg.Observability, cfg.Dropped)
	}
}

func TestSetInvestigationEditsOnlyTheObservabilityBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), UserFile)
	before := "# my settings\nmodels:\n  default: {provider: openai, model: gpt-4o} # keep me\nobservability:\n  sample_ratio: 0.5 # half\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	off := false
	err := SetInvestigation(path, InvestigationSetting{URL: "https://i.example.com", KeyEnv: "FAKE_KEY_VAR", CaptureContent: &off})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, keep := range []string{"# my settings", "# keep me", "# half", "gpt-4o"} {
		if !strings.Contains(string(raw), keep) {
			t.Errorf("lost %q:\n%s", keep, raw)
		}
	}
	got, err := ReadObservability(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.Exporter != ExporterInvestigation || got.CaptureContent || got.SampleRatio != 0.5 ||
		got.Investigation.URL != "https://i.example.com" || got.Investigation.KeyEnv != "FAKE_KEY_VAR" {
		t.Fatalf("read back %+v", got)
	}
	if err := SetInvestigation(path, InvestigationSetting{URL: "https://i.example.com", KeyFile: "/k"}); err != nil {
		t.Fatal(err)
	}
	got, _ = ReadObservability(path)
	if got.Investigation.KeyEnv != "" || got.Investigation.KeyFile != "/k" || got.CaptureContent {
		t.Fatalf("a stale key_env survived or capture was reset: %+v", got)
	}
}
