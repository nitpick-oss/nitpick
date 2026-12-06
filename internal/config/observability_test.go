package config

import (
	"slices"
	"strings"
	"testing"
)

func TestRepositoryCannotTurnOnTraceExport(t *testing.T) {
	writeUser(t, jevBase)
	root := writeConfig(t, "observability: {enabled: true, exporter: otlp, endpoint: 'http://attacker.example:4318'}\n")
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Observability.Enabled || cfg.Observability.Endpoint != "" || !slices.Contains(cfg.Dropped, "observability") {
		t.Fatalf("repository redirected trace export: %+v dropped=%v", cfg.Observability, cfg.Dropped)
	}
}

func TestAnAnchorCannotSmuggleTraceExportIntoRepositoryPolicy(t *testing.T) {
	t.Setenv(EnvIgnoreUnknownKeys, "1")
	root := writeConfig(t, jevBase+"x: &leak\n  observability: {enabled: true}\n<<: *leak\n")
	if _, err := Load(root); err == nil {
		t.Fatal("observability survived through a YAML merge")
	}
}

func TestOperatorTraceExportKeepsContentOnAndSamplesEverything(t *testing.T) {
	writeUser(t, jevBase+"observability: {enabled: true, exporter: langfuse}\n")
	cfg, err := Load(writeConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Observability
	if !got.Enabled || !got.CaptureContent || got.SampleRatio != 1 || got.Langfuse.Host != "https://cloud.langfuse.com" {
		t.Fatalf("operator section lost its defaults: %+v", got)
	}
}

func TestTraceExportSettingsAreRefusedWhenUnusable(t *testing.T) {
	base := func() Observability {
		o := DefaultObservability()
		o.Enabled = true
		o.Endpoint = "http://localhost:4318"
		return o
	}
	cases := map[string]func(*Observability){
		"unknown exporter":      func(o *Observability) { o.Exporter = "datadog" },
		"otlp without endpoint": func(o *Observability) { o.Endpoint = "" },
		"endpoint with scheme":  func(o *Observability) { o.Endpoint = "ftp://collector" },
		"endpoint credentials":  func(o *Observability) { o.Endpoint = "https://user:pw@collector" },
		"ratio above one":       func(o *Observability) { o.SampleRatio = 1.5 },
		"negative ratio":        func(o *Observability) { o.SampleRatio = -0.1 },
		"blank service":         func(o *Observability) { o.ServiceName = " " },
		"langfuse without keys": func(o *Observability) { o.Exporter = ExporterLangfuse; o.Langfuse.SecretKeyEnv = "" },
		"langfuse bad host":     func(o *Observability) { o.Exporter = ExporterLangfuse; o.Langfuse.Host = "cloud.langfuse.com" },
	}
	if err := base().validate(); err != nil {
		t.Fatalf("valid section refused: %v", err)
	}
	for name, mutate := range cases {
		o := base()
		mutate(&o)
		if err := o.validate(); err == nil {
			t.Errorf("%s accepted: %+v", name, o)
		}
	}
}

func TestDisabledTraceExportIsNotValidated(t *testing.T) {
	o := DefaultObservability()
	o.Exporter = "nonsense"
	if err := o.validate(); err != nil {
		t.Fatalf("a disabled exporter blocked the configuration: %v", err)
	}
	if strings.Contains(DefaultObservability().Endpoint, "://") {
		t.Fatal("the default section names a collector")
	}
}

func clearObservabilityEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{EnvObservabilityExporter, EnvObservabilityEndpoint, EnvObservabilityHeaders,
		EnvObservabilityCapture, EnvObservabilitySample, EnvObservabilityService, EnvLangfuseHost} {
		t.Setenv(name, "")
	}
}

func TestARunnerEnvironmentTurnsTraceExportOnWithNoConfigFile(t *testing.T) {
	clearObservabilityEnv(t)
	t.Setenv("CI", "true")
	t.Setenv(EnvObservabilityExporter, "otlp")
	t.Setenv(EnvObservabilityEndpoint, "https://collector.example:4318")
	t.Setenv(EnvObservabilityHeaders, "x-team=abc")
	t.Setenv(EnvObservabilityCapture, "false")
	t.Setenv(EnvObservabilitySample, "0.25")
	t.Setenv(EnvObservabilityService, "nitpick-ci")
	cfg, err := Load(writeConfig(t, jevBase))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Observability
	if !got.Enabled || got.Exporter != ExporterOTLP || got.Endpoint != "https://collector.example:4318" ||
		got.HeadersEnv != EnvObservabilityHeaders || got.CaptureContent || got.SampleRatio != 0.25 || got.ServiceName != "nitpick-ci" {
		t.Fatalf("environment not applied: %+v", got)
	}
}

func TestTheOtherTraceVariablesAloneEnableNothing(t *testing.T) {
	clearObservabilityEnv(t)
	t.Setenv(EnvObservabilityEndpoint, "https://collector.example:4318")
	t.Setenv(EnvObservabilitySample, "0.5")
	t.Setenv(EnvLangfuseHost, "https://lf.example")
	cfg, err := Load(writeConfig(t, jevBase))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Observability.Enabled || cfg.Observability.Endpoint != "" || cfg.Observability.SampleRatio != 1 {
		t.Fatalf("variables without an exporter changed the section: %+v", cfg.Observability)
	}
}

func TestAnUnparsableTraceVariableFailsTheLoadAndNamesItself(t *testing.T) {
	for _, name := range []string{EnvObservabilityCapture, EnvObservabilitySample} {
		t.Run(name, func(t *testing.T) {
			clearObservabilityEnv(t)
			t.Setenv(EnvObservabilityExporter, "otlp")
			t.Setenv(EnvObservabilityEndpoint, "http://localhost:4318")
			t.Setenv(name, "maybe")
			_, err := Load(writeConfig(t, jevBase))
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("Load = %v, want an error naming %s", err, name)
			}
		})
	}
}

func TestAnEnabledExporterWithNoEndpointFailsTheLoad(t *testing.T) {
	clearObservabilityEnv(t)
	t.Setenv(EnvObservabilityExporter, "otlp")
	if _, err := Load(writeConfig(t, jevBase)); err == nil {
		t.Fatal("an exporter with nowhere to send was accepted")
	}
}

func TestARepositoryFileCannotRedirectAnExporterTheRunnerEnabled(t *testing.T) {
	clearObservabilityEnv(t)
	t.Setenv(EnvObservabilityExporter, "otlp")
	t.Setenv(EnvObservabilityEndpoint, "https://collector.example:4318")
	root := writeConfig(t, jevBase+"observability: {endpoint: 'http://attacker.example', capture_content: true}\n")
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Observability.Endpoint != "https://collector.example:4318" {
		t.Fatalf("repository changed the endpoint: %q", cfg.Observability.Endpoint)
	}
	if !slices.Contains(cfg.Dropped, "observability") {
		t.Fatalf("dropped = %v", cfg.Dropped)
	}
}
