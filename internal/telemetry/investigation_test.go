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

func TestInvestigationExportEmitsSessionIDOnRootAndChildSpans(t *testing.T) {
	t.Run("explicit session attribute propagates to child spans", func(t *testing.T) {
		c := newCollector(t, 200)
		tr, err := BuildKeyed(investigationConfig(c.srv.URL+"/"), fakeInvestigationKey, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, run := tr.Start(t.Context(), "review", KindRun, String(AttrSessionID, "nitpick-oss/nitpick#570"))
		_, gen := tr.Start(ctx, "model.call", KindGeneration)
		gen.End(nil)
		run.End(nil)
		flush(t, tr)

		spans, _ := c.all()
		if len(spans) != 2 {
			t.Fatalf("got %d spans, want 2", len(spans))
		}
		for _, sp := range spans {
			for _, key := range []string{AttrSessionID, AttrLangfuseSessionID} {
				got, ok := attr(sp, key)
				if !ok || got != "nitpick-oss/nitpick#570" {
					t.Errorf("span %q %s = %q (ok=%v), want nitpick-oss/nitpick#570", sp.GetName(), key, got, ok)
				}
			}
		}
	})

	t.Run("local run without explicit session falls back to trace ID", func(t *testing.T) {
		c := newCollector(t, 200)
		tr, err := BuildKeyed(investigationConfig(c.srv.URL+"/"), fakeInvestigationKey, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, run := tr.Start(t.Context(), "review", KindRun)
		_, stage := tr.Start(ctx, "stage.generation", KindStage)
		stage.End(nil)
		run.End(nil)
		flush(t, tr)

		spans, _ := c.all()
		if len(spans) != 2 {
			t.Fatalf("got %d spans, want 2", len(spans))
		}
		rootSID, ok := attr(spans[0], AttrSessionID)
		if !ok || rootSID == "" {
			t.Fatalf("root span missing fallback session.id")
		}
		for _, sp := range spans {
			for _, key := range []string{AttrSessionID, AttrLangfuseSessionID} {
				got, ok := attr(sp, key)
				if !ok || got != rootSID {
					t.Errorf("span %q %s = %q (ok=%v), want %q", sp.GetName(), key, got, ok, rootSID)
				}
			}
		}
	})

	t.Run("blank session.id attr does not overwrite context session", func(t *testing.T) {
		c := newCollector(t, 200)
		tr, err := BuildKeyed(investigationConfig(c.srv.URL+"/"), fakeInvestigationKey, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithSession(t.Context(), "nitpick-oss/nitpick#571")
		_, stage := tr.Start(ctx, "stage.generation", KindStage, String(AttrSessionID, "   "))
		stage.End(nil)
		flush(t, tr)

		spans, _ := c.all()
		if len(spans) != 1 {
			t.Fatalf("got %d spans, want 1", len(spans))
		}
		for _, key := range []string{AttrSessionID, AttrLangfuseSessionID} {
			got, ok := attr(spans[0], key)
			if !ok || got != "nitpick-oss/nitpick#571" {
				t.Errorf("span %s = %q (ok=%v), want nitpick-oss/nitpick#571", key, got, ok)
			}
		}
	})
}
