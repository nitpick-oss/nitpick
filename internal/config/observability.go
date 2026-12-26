package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Observability exports a trace of each review run to an OpenTelemetry
// collector or to Langfuse. It is operator-only: with content capture on, the
// reviewed source leaves the host for a third party, so a repository file must
// not be able to point the exporter anywhere.
type Observability struct {
	// Enabled turns the exporter on. Nothing is sent while it is false.
	Enabled bool `yaml:"enabled"`
	// Exporter selects otlp (any OTLP/HTTP collector), langfuse, which fills
	// in Langfuse's OTLP path and Basic auth from the langfuse block, or
	// investigation, which adds the bearer key from the investigation block.
	Exporter string `yaml:"exporter"`
	// Endpoint is the collector's base URL for the otlp exporter, for example
	// http://localhost:4318. Spans go to <endpoint>/v1/traces.
	Endpoint string `yaml:"endpoint"`
	// HeadersEnv names an environment variable holding comma-separated
	// key=value headers for the otlp exporter. Credentials never sit in YAML.
	HeadersEnv string `yaml:"headers_env"`
	// Langfuse locates the Langfuse project the langfuse exporter writes to.
	Langfuse LangfuseExport `yaml:"langfuse"`
	// Investigation locates the Investigation server the investigation
	// exporter writes to and where its key is read from.
	Investigation InvestigationExport `yaml:"investigation"`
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

// InvestigationExport names an Investigation server. The exporter builds the
// /v1/traces path and the bearer header itself, so the section holds no header.
type InvestigationExport struct {
	// URL is the Investigation server's base URL. Spans go to <url>/v1/traces.
	URL string `yaml:"url"`
	// KeyEnv names the environment variable holding the key. It is tried first.
	KeyEnv string `yaml:"key_env"`
	// KeyFile is a file holding the key, tried after KeyEnv. It must be a
	// regular file that group and others cannot read.
	KeyFile string `yaml:"key_file"`
}

// Exporters an operator may select.
const (
	ExporterOTLP          = "otlp"
	ExporterLangfuse      = "langfuse"
	ExporterInvestigation = "investigation"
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

// Validate reports whether an enabled section can be built, for a caller that
// holds the section outside a Config, such as the server's gateway block.
func (o Observability) Validate() error { return o.validate() }

func (o Observability) validate() error {
	if !o.Enabled {
		return nil
	}
	for _, credential := range []struct{ field, env string }{
		{"headers_env", o.HeadersEnv},
		{"langfuse.public_key_env", o.Langfuse.PublicKeyEnv},
		{"langfuse.secret_key_env", o.Langfuse.SecretKeyEnv},
		{"investigation.key_env", o.Investigation.KeyEnv},
	} {
		if reservedCredentialEnv(credential.env) {
			return fmt.Errorf("observability.%s must name a dedicated exporter credential", credential.field)
		}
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
	case ExporterInvestigation:
		return o.Investigation.validate()
	default:
		return fmt.Errorf("observability.exporter %q must be %s, %s or %s", o.Exporter, ExporterOTLP, ExporterLangfuse, ExporterInvestigation)
	}
	return nil
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// keyPrefix is what an Investigation key starts with. A value that starts
// with it in key_env is a key pasted where a name belongs, and no message may
// repeat it.
const keyPrefix = "inv_"

// Validate reports whether the section can be built.
func (i InvestigationExport) Validate() error { return i.validate() }

func (i InvestigationExport) validate() error {
	if err := validateCollectorURL("observability.investigation.url", i.URL); err != nil {
		return err
	}
	u, _ := url.Parse(i.URL)
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		return errors.New("observability.investigation.url is plain http to a remote host, which would send the key in the clear; use https")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("observability.investigation.url must not have a query or a fragment")
	}
	if i.KeyEnv != "" && (!envName.MatchString(i.KeyEnv) || strings.HasPrefix(i.KeyEnv, keyPrefix)) {
		return errors.New("observability.investigation.key_env must be the name of an environment variable, not the key")
	}
	return nil
}

// InvestigationAccount is the keystore entry that holds the key for an
// Investigation server. The prefix keeps it apart from provider keys and from
// the sign-in entries, so neither can read or replace the other.
func InvestigationAccount(serverURL string) string {
	return "observability:" + strings.TrimRight(serverURL, "/")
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

// Environment variables a trusted runner uses to turn trace export on where no
// user-level file applies, which is every CI job: the user file is skipped
// there and a repository file may not supply the section. The environment is
// read after the repository's file has been pruned, so a pull request cannot
// reach it. Setting the exporter is what switches the section on.
const (
	EnvObservabilityExporter = "NITPICK_OBSERVABILITY_EXPORTER"
	EnvObservabilityEndpoint = "NITPICK_OBSERVABILITY_ENDPOINT"
	// EnvObservabilityHeaders holds the otlp exporter's "key=value,key=value"
	// headers. Config names a variable rather than holding the value, so this
	// sets headers_env to this name.
	EnvObservabilityHeaders = "NITPICK_OBSERVABILITY_HEADERS"
	EnvObservabilityCapture = "NITPICK_OBSERVABILITY_CAPTURE_CONTENT"
	EnvObservabilitySample  = "NITPICK_OBSERVABILITY_SAMPLE_RATIO"
	EnvObservabilityService = "NITPICK_OBSERVABILITY_SERVICE_NAME"
	// EnvLangfuseHost is the name Langfuse's own SDKs read for the base URL.
	EnvLangfuseHost = "LANGFUSE_HOST"
)

// applyObservabilityEnv switches the section on from the environment. It does
// nothing unless the exporter variable is set, so the other variables alone
// never enable anything. A value that does not parse is kept as an error for
// Validate, because applyEnv has no way to return one and a silent fallback to
// the default would send content the operator meant to bound.
func (c *Config) applyObservabilityEnv(getenv func(string) string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	get := func(name string) string { return strings.TrimSpace(getenv(name)) }
	exporter := get(EnvObservabilityExporter)
	if exporter == "" {
		return
	}
	o := &c.Observability
	o.Enabled, o.Exporter = true, exporter
	if v := get(EnvObservabilityEndpoint); v != "" {
		o.Endpoint = v
	}
	if get(EnvObservabilityHeaders) != "" {
		o.HeadersEnv = EnvObservabilityHeaders
	}
	if v := get(EnvLangfuseHost); v != "" {
		o.Langfuse.Host = v
	}
	if v := get(EnvObservabilityService); v != "" {
		o.ServiceName = v
	}
	if v := get(EnvObservabilityCapture); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			c.envErrs = append(c.envErrs, fmt.Errorf("%s must be true or false", EnvObservabilityCapture))
		} else {
			o.CaptureContent = b
		}
	}
	if v := get(EnvObservabilitySample); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			c.envErrs = append(c.envErrs, fmt.Errorf("%s must be a number between 0 and 1", EnvObservabilitySample))
		} else {
			o.SampleRatio = f
		}
	}
}
