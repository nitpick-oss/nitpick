package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Observability exports a trace of each review run to an OpenTelemetry
// collector or to Langfuse. It is operator-only: with content capture on, the
// reviewed source leaves the host for a third party, so a repository file must
// not be able to point the exporter anywhere.
type Observability struct {
	// Enabled turns the exporter on. Nothing is sent while it is false.
	Enabled bool `yaml:"enabled"`
	// Exporter selects otlp (any OTLP/HTTP collector) or langfuse, which fills
	// in Langfuse's OTLP path and Basic auth from the langfuse block.
	Exporter string `yaml:"exporter"`
	// Endpoint is the collector's base URL for the otlp exporter, for example
	// http://localhost:4318. Spans go to <endpoint>/v1/traces.
	Endpoint string `yaml:"endpoint"`
	// HeadersEnv names an environment variable holding comma-separated
	// key=value headers for the otlp exporter. Credentials never sit in YAML.
	HeadersEnv string `yaml:"headers_env"`
	// Langfuse locates the Langfuse project the langfuse exporter writes to.
	Langfuse LangfuseExport `yaml:"langfuse"`
	// CaptureContent includes prompts and model outputs on generation spans,
	// after secret redaction. Set it to false to send metadata only.
	CaptureContent bool `yaml:"capture_content"`
	// SampleRatio is the fraction of review runs exported, between 0 and 1.
	// A run is kept or dropped whole, never span by span.
	SampleRatio float64 `yaml:"sample_ratio"`
	// ServiceName is how a backend groups these traces. Change it when several
	// nitpick installs report to one collector and need telling apart.
	ServiceName string `yaml:"service_name"`
}

// LangfuseExport names the Langfuse project and where its keys are read from.
type LangfuseExport struct {
	// Host is the Langfuse base URL.
	Host string `yaml:"host"`
	// PublicKeyEnv names the environment variable holding the project's public key.
	PublicKeyEnv string `yaml:"public_key_env"`
	// SecretKeyEnv names the environment variable holding the project's secret key.
	SecretKeyEnv string `yaml:"secret_key_env"`
}

// Exporters an operator may select.
const (
	ExporterOTLP     = "otlp"
	ExporterLangfuse = "langfuse"
)

// DefaultObservability is the disabled section. Content capture defaults on so
// that enabling the exporter gives a trace worth reading; the section stays
// off until an operator turns it on.
func DefaultObservability() Observability {
	return Observability{
		Exporter:       ExporterOTLP,
		CaptureContent: true,
		SampleRatio:    1,
		ServiceName:    "nitpick",
		Langfuse: LangfuseExport{
			Host:         "https://cloud.langfuse.com",
			PublicKeyEnv: "LANGFUSE_PUBLIC_KEY",
			SecretKeyEnv: "LANGFUSE_SECRET_KEY",
		},
	}
}

func (o Observability) validate() error {
	if !o.Enabled {
		return nil
	}
	if o.SampleRatio < 0 || o.SampleRatio > 1 {
		return fmt.Errorf("observability.sample_ratio %v must be between 0 and 1", o.SampleRatio)
	}
	if strings.TrimSpace(o.ServiceName) == "" {
		return errors.New("observability.service_name must not be empty")
	}
	switch o.Exporter {
	case ExporterOTLP:
		if err := validateCollectorURL("observability.endpoint", o.Endpoint); err != nil {
			return err
		}
	case ExporterLangfuse:
		if err := validateCollectorURL("observability.langfuse.host", o.Langfuse.Host); err != nil {
			return err
		}
		if o.Langfuse.PublicKeyEnv == "" || o.Langfuse.SecretKeyEnv == "" {
			return errors.New("observability.langfuse needs public_key_env and secret_key_env")
		}
	default:
		return fmt.Errorf("observability.exporter %q must be %s or %s", o.Exporter, ExporterOTLP, ExporterLangfuse)
	}
	return nil
}

func validateCollectorURL(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%s %q must be an http or https URL", field, raw)
	}
	if u.User != nil {
		return fmt.Errorf("%s must not carry credentials; use the *_env settings", field)
	}
	return nil
}
