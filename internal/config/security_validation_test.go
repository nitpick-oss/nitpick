package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestModelsValidateEveryModelSpecField(t *testing.T) {
	specType := reflect.TypeFor[ModelSpec]()
	ptrType := reflect.TypeFor[*ModelSpec]()
	typ := reflect.TypeFor[Models]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		if field.Type != specType && field.Type != ptrType {
			continue
		}
		key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		t.Run(key, func(t *testing.T) {
			valid := ModelSpec{Provider: "openai", Model: "fixture"}
			models := Models{Default: valid}
			value := reflect.ValueOf(&models).Elem().Field(i)
			if field.Type == ptrType {
				value.Set(reflect.ValueOf(&valid))
			} else {
				value.Set(reflect.ValueOf(valid))
			}
			if err := errors.Join(models.validate()...); err != nil {
				t.Fatalf("valid role configuration rejected: %v", err)
			}
			invalid := valid
			invalid.MaxTokens = -1
			if field.Type == ptrType {
				value.Set(reflect.ValueOf(&invalid))
			} else {
				value.Set(reflect.ValueOf(invalid))
			}
			if err := errors.Join(models.validate()...); err == nil || !strings.Contains(err.Error(), "models."+key+": max_tokens") {
				t.Fatalf("malformed role was not rejected: %v", err)
			}
		})
	}
}

func TestModelCredentialsRejectReservedEnvironmentNames(t *testing.T) {
	for _, env := range []string{
		"GITLAB_TOKEN", "NITPICK_GITLAB_TOKEN", "CI_JOB_TOKEN",
		"NITPICK_BITBUCKET_TOKEN", "NITPICK_BITBUCKET_APP_PASSWORD",
		"NITPICK_AZURE_DEVOPS_TOKEN", "SYSTEM_ACCESSTOKEN", "NITPICK_APP_PRIVATE_KEY",
		"NITPICK_GATEWAY_TOKEN", "NITPICK_NOTARY_TOKEN", "NITPICK_INSIGHTS_TOKEN", "NITPICK_SCIM_TOKENS",
	} {
		t.Run(env, func(t *testing.T) {
			spec := ModelSpec{Provider: "openai", Model: "fixture", APIKeyEnv: " " + strings.ToLower(env) + " "}
			if err := errors.Join(spec.validate(true)...); err == nil || !strings.Contains(err.Error(), "api_key_env") {
				t.Fatalf("reserved credential was not refused: %v", err)
			}
		})
	}
}

func TestJevRejectsReservedCredentialEnvironmentNames(t *testing.T) {
	r := Defaults().Review
	r.Jev = JevFilter{Threshold: 0.4, APIKeyEnv: "CI_JOB_TOKEN"}
	if err := errors.Join(r.validate()...); err == nil || !strings.Contains(err.Error(), "review.jev.api_key_env") {
		t.Fatalf("reserved credential was not refused: %v", err)
	}
	r.Jev.APIKeyEnv = "MY_OPENROUTER_KEY"
	if err := errors.Join(r.validate()...); err != nil {
		t.Fatalf("dedicated key name rejected: %v", err)
	}
}

func TestObservabilityRejectsReservedCredentialEnvironmentNames(t *testing.T) {
	for _, tc := range []struct {
		field    string
		exporter string
		key      func(*Observability) *string
	}{
		{"headers_env", ExporterOTLP, func(o *Observability) *string { return &o.HeadersEnv }},
		{"langfuse.public_key_env", ExporterLangfuse, func(o *Observability) *string { return &o.Langfuse.PublicKeyEnv }},
		{"langfuse.secret_key_env", ExporterLangfuse, func(o *Observability) *string { return &o.Langfuse.SecretKeyEnv }},
		{"investigation.key_env", ExporterInvestigation, func(o *Observability) *string { return &o.Investigation.KeyEnv }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			o := DefaultObservability()
			o.Enabled = true
			o.Exporter = tc.exporter
			o.Endpoint = "https://metrics.example.com"
			o.Investigation.URL = "https://investigation.example.com"
			*tc.key(&o) = "MY_EXPORTER_KEY"
			if err := o.Validate(); err != nil {
				t.Fatalf("dedicated key name rejected: %v", err)
			}
			*tc.key(&o) = "NITPICK_NOTARY_TOKEN"
			if err := o.Validate(); err == nil || !strings.Contains(err.Error(), "observability."+tc.field) {
				t.Fatalf("reserved credential was not refused: %v", err)
			}
		})
	}
}
