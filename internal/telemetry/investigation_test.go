package telemetry

import (
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
)

const fakeInvestigationKey = "inv_FAKE-TELEMETRY-KEY-0001"

func investigationConfig(base string) config.Observability {
	o := config.DefaultObservability()
	o.Enabled, o.Exporter = true, config.ExporterInvestigation
	o.Investigation = config.InvestigationExport{URL: base, KeyEnv: "FAKE_KEY_VAR"}
	return o
}

func TestInvestigationExportPostsToTracesWithABearerKey(t *testing.T) {
	c := newCollector(t, 200)
	tr, err := BuildKeyed(investigationConfig(c.srv.URL+"/"), fakeInvestigationKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, run := tr.Start(t.Context(), "review", KindRun)
	run.End(nil)
	flush(t, tr)

	spans, reqs := c.all()
	if len(spans) != 1 || len(reqs) != 1 {
		t.Fatalf("collector got %d spans in %d requests, want 1 and 1", len(spans), len(reqs))
	}
	if reqs[0].path != "/v1/traces" {
		t.Errorf("path = %q, want /v1/traces", reqs[0].path)
	}
	if want := "Bearer " + fakeInvestigationKey; reqs[0].auth != want {
		t.Errorf("Authorization = %q, want %q", reqs[0].auth, want)
	}
}

func TestInvestigationExporterWithoutAKeyIsAnErrorThatNamesNoKey(t *testing.T) {
	_, err := BuildKeyed(investigationConfig("https://i.example.com"), "", nil)
	if err == nil {
		t.Fatal("built with no key")
	}
	if strings.Contains(err.Error(), "FAKE") {
		t.Fatalf("error carries key text: %v", err)
	}
	if _, err := Build(investigationConfig("https://i.example.com"), nil); err == nil {
		t.Fatal("Build, which has no key, built the investigation exporter")
	}
}
