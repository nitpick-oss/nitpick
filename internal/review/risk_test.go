package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/bundle"
	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/practices"
	"github.com/nitpick-oss/nitpick/internal/svgset"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

func TestAssessMergeRiskScoresCleanCriticalAndIncompleteReportsAccurately(t *testing.T) {
	clean := AssessMergeRisk(&Report{
		Plan: &bundle.Plan{Batches: []bundle.Batch{{Entries: make([]bundle.Entry, 2)}}},
	})
	if clean.Score != 0 || clean.Level != RiskLow || !clean.Complete {
		t.Fatalf("clean report = %+v, want score=0 level=low complete=true", clean)
	}
	if len(clean.Factors) == 0 {
		t.Fatal("clean report produced zero risk factors")
	}

	crit := AssessMergeRisk(&Report{
		Findings: []Finding{
			{Path: "auth.go", Line: 10, Severity: "critical", Class: "security", Title: "Bypassed auth check"},
			{Path: "db.go", Line: 42, Severity: "error", Class: "correctness", Title: "SQL injection"},
		},
		Counts: Counts{config.SeverityCritical: 1, config.SeverityError: 1},
		Plan:   &bundle.Plan{Batches: []bundle.Batch{{Entries: make([]bundle.Entry, 6)}}},
	})
	if crit.Score < 75 || crit.Level != RiskCritical || !crit.Complete {
		t.Fatalf("critical report = %+v, want score>=75 level=critical complete=true", crit)
	}
	if len(crit.TopDrivers) != 2 || crit.TopDrivers[0].Path != "auth.go" {
		t.Errorf("top drivers = %+v, want auth.go critical first", crit.TopDrivers)
	}

	// Rule 10 guard: an incomplete review with zero findings cannot score Low Risk.
	incomplete := AssessMergeRisk(&Report{
		Incomplete: []string{"missed.go"},
		Plan:       &bundle.Plan{Batches: []bundle.Batch{{Entries: make([]bundle.Entry, 2)}}},
	})
	if incomplete.Level != RiskIncomplete || incomplete.Score < 50 || incomplete.Complete {
		t.Fatalf("incomplete report = %+v, want level=incomplete score>=50 complete=false", incomplete)
	}

	nilRisk := AssessMergeRisk(nil)
	if nilRisk.Level != RiskIncomplete || nilRisk.Score != 100 || nilRisk.Complete {
		t.Fatalf("nil report = %+v, want level=incomplete score=100 complete=false", nilRisk)
	}
}

func TestAssessMergeRiskIncludesPolicyBlockersAndChangeSurface(t *testing.T) {
	lines := make([]diff.Line, 550)
	for i := range lines {
		lines[i] = diff.Line{Kind: diff.LineAdded}
	}
	entries := make([]bundle.Entry, 15)
	entries[0] = bundle.Entry{File: &diff.File{Path: "big.go", Hunks: []diff.Hunk{{Lines: lines}}}}
	target := practices.Target{Kind: practices.FileTarget, ID: "big.go"}
	risk := AssessMergeRisk(&Report{
		Plan: &bundle.Plan{Batches: []bundle.Batch{{Entries: entries}}},
		Practices: &practices.Report{
			SchemaVersion: practices.SchemaVersion,
			Profile:       "engineering",
			Revision:      "abc123",
			PolicySource:  ".nitpick.yaml",
			PolicyDigest:  "sha256:test",
			Checks: []practices.Check{{
				ID:         "migration-check",
				Version:    "1",
				Instrument: practices.Deterministic,
				Required:   true,
				State:      practices.Completed,
				Planned:    []practices.Target{target},
				Examined:   []practices.Target{target},
				Findings: []practices.Finding{{
					Rule:     "migration",
					Target:   target,
					Blocking: true,
					Title:    "Missing migration check",
				}},
			}},
		},
	})
	if risk.Score != 34 || risk.Level != RiskModerate {
		t.Fatalf("policy+surface risk = %+v, want score=34 (25+6+3) level=moderate", risk)
	}
}

func TestRenderMergeRiskMarkdownIncludesGraphicBreakdownAndPRLinks(t *testing.T) {
	risk := AssessMergeRisk(&Report{
		Findings: []Finding{
			{Path: "srv/auth.go", Line: 22, Severity: "error", Class: "security", Title: "Token check skipped | on fallback"},
		},
		Counts: Counts{config.SeverityError: 1},
		Plan:   &bundle.Plan{Batches: []bundle.Batch{{Entries: make([]bundle.Entry, 3)}}},
	})
	md := RenderMergeRiskMarkdown(risk, testBase, vcs.Ref{Owner: "acme", Repo: "app", Number: 42}, true)
	for _, want := range []string{
		`<img src="https://img.example/v1/risk-moderate.svg"`,
		"**Merge Risk Score:** `38 / 100`",
		"<details open>",
		"<summary><strong>Risk Details</strong>",
		"| Error findings | `+26` |",
		"| Security impact | `+12` |",
		"[`srv/auth.go:22`](https://github.com/acme/app/pull/42/files)",
		"Token check skipped",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("rendered markdown missing %q:\n%s", want, md)
		}
	}
}

func TestEveryRiskLevelGraphicExistsInSVGSetAndPassesValidation(t *testing.T) {
	inSet := map[string]bool{}
	for _, s := range svgset.Specs {
		inSet[s.Name] = true
	}
	for _, level := range []RiskLevel{RiskLow, RiskModerate, RiskHigh, RiskCritical, RiskIncomplete} {
		name := RiskGraphicName(level)
		if !inSet[name] {
			t.Errorf("risk level %q names %q, which is not in svgset.Specs", level, name)
		}
		p := filepath.Join("..", "..", "website", "assets", "review", svgset.Version, name+".svg")
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("risk level %q: %v", level, err)
			continue
		}
		if err := svgset.Validate(raw); err != nil {
			t.Errorf("risk level %q SVG invalid: %v", level, err)
		}
	}
}

func TestRenderIncludesMergeRiskCardAndDetailsWhenEnabled(t *testing.T) {
	report := &Report{
		Findings: []Finding{
			{Path: "app.go", Line: 10, Severity: "warning", Class: "correctness", Title: "Unchecked error"},
		},
		Counts: Counts{config.SeverityWarning: 1},
		Plan:   &bundle.Plan{Batches: []bundle.Batch{{Entries: make([]bundle.Entry, 2)}}},
	}
	cfg := config.Defaults()
	cfg.Review.MergeRisk = true
	cfg.Review.ImagesURL = testBase

	rendered := Render(report, nil, cfg)
	for _, want := range []string{
		`<img src="https://img.example/v1/risk-low.svg"`,
		"**Merge Risk Score:** `10 / 100`",
		"<summary><strong>Risk Details</strong>",
		"| Warning findings | `+10` |",
	} {
		if !strings.Contains(rendered.Summary, want) {
			t.Errorf("rendered summary missing %q:\n%s", want, rendered.Summary)
		}
	}

	// Control: disabled omits the risk card; empty report stays empty even when enabled.
	cfgOff := config.Defaults()
	cfgOff.Review.MergeRisk = false
	if strings.Contains(Render(report, nil, cfgOff).Summary, "Merge Risk Score") {
		t.Error("merge risk appeared when review.merge_risk was false")
	}
	if empty := Render(&Report{}, nil, cfg).Summary; empty != "" {
		t.Errorf("empty report rendered summary %q, want empty", empty)
	}
}
