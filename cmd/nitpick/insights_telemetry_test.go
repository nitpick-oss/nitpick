package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/review"
)

func TestEnrichInsightsReportExtractsPackagesVulnsAndRedactedPolicy(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\nrequire github.com/acme/sdk v1.4.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	whole := true
	cfg := &config.Config{
		Review: config.Review{
			MinSeverity:      config.SeverityWarning,
			FailOn:           config.SeverityError,
			WholePullRequest: &whole,
			Deep:             config.DeepReview{Agents: []string{"general", "security"}},
			Learnings:        config.Learnings{Mode: "auto"},
		},
		Linters: config.Linters{Enabled: []string{"osv-scanner", "golangci-lint"}},
		Instructions: []config.Instruction{
			{Path: "**/*.go", Prompt: "Never log ghp_012345678901234567890123456789012345 tokens"},
		},
	}

	repNoOSV := &review.Report{
		Linters: []review.LinterStatus{{Linter: "golangci-lint", Outcome: review.LinterRan}},
	}
	outNoOSV := buildJSONReport(resultClean, repNoOSV)
	enrichInsightsReport(&outNoOSV, cfg, dir, repNoOSV, nil)
	if outNoOSV.Packages == nil || len(*outNoOSV.Packages) != 1 || (*outNoOSV.Packages)[0].Name != "github.com/acme/sdk" {
		t.Fatalf("Packages = %+v, want github.com/acme/sdk", outNoOSV.Packages)
	}
	if outNoOSV.Vulnerabilities != nil {
		t.Fatalf("Vulnerabilities = %+v, want nil when osv-scanner did not run", outNoOSV.Vulnerabilities)
	}
	if outNoOSV.Policy == nil || outNoOSV.Policy.ReviewMode != "deep" || outNoOSV.Policy.LearningsMode != "auto" {
		t.Fatalf("Policy = %+v", outNoOSV.Policy)
	}
	if len(outNoOSV.Policy.CustomRules) != 1 || strings.Contains(outNoOSV.Policy.CustomRules[0], "ghp_012345") {
		t.Fatalf("secret in custom instruction was not scrubbed: %+v", outNoOSV.Policy.CustomRules)
	}

	// When osv-scanner ran clean, Vulnerabilities is a non-nil empty slice that
	// serializes explicitly as [] so the server clears remediated advisories.
	repCleanOSV := &review.Report{
		Linters: []review.LinterStatus{{Linter: "osv-scanner", Outcome: review.LinterRan}},
	}
	outCleanOSV := buildJSONReport(resultClean, repCleanOSV)
	enrichInsightsReport(&outCleanOSV, cfg, dir, repCleanOSV, nil)
	if outCleanOSV.Vulnerabilities == nil || len(*outCleanOSV.Vulnerabilities) != 0 {
		t.Fatalf("clean osv-scanner Vulnerabilities = %+v, want non-nil empty slice", outCleanOSV.Vulnerabilities)
	}
	rawClean, err := json.Marshal(outCleanOSV)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawClean), `"vulnerabilities":[]`) {
		t.Fatalf("clean osv-scanner JSON omitted empty vulnerabilities array: %s", string(rawClean))
	}

	// When osv-scanner reported an advisory, it is extracted with ID and URL.
	repVulnOSV := &review.Report{
		Linters: []review.LinterStatus{{Linter: "osv-scanner", Outcome: review.LinterRan}},
		AnalyzerFindings: []review.Finding{
			{
				Path:      "go.mod",
				Severity:  "critical",
				Source:    "osv-scanner",
				Title:     "GO-2026-1234 in github.com/acme/sdk",
				Rationale: "See https://pkg.go.dev/vuln/GO-2026-1234 for fix details.",
			},
		},
	}
	outVuln := buildJSONReport(resultFindings, repVulnOSV)
	enrichInsightsReport(&outVuln, cfg, dir, repVulnOSV, nil)
	if outVuln.Vulnerabilities == nil || len(*outVuln.Vulnerabilities) != 1 {
		t.Fatalf("Vulnerabilities = %+v, want 1", outVuln.Vulnerabilities)
	}

	resolved := &config.Config{
		Practices: config.Practices{Profile: "engineering"},
		Review: config.Review{
			Deep: config.DeepReview{Agents: []string{"general", "security"}},
		},
		Instructions: []config.Instruction{
			{Prompt: strings.Repeat("é", 130)},
		},
	}
	repEng := &review.Report{Policy: review.Policy{Config: resolved}}
	outEng := buildJSONReport(resultClean, repEng)
	enrichInsightsReport(&outEng, cfg, "", repEng, nil)
	if outEng.Policy == nil || outEng.Policy.ReviewMode != "engineering" {
		t.Fatalf("engineering Policy = %+v, want review_mode=engineering", outEng.Policy)
	}
	if len(outEng.Policy.CustomRules) != 1 || len([]rune(outEng.Policy.CustomRules[0])) != 120 {
		t.Fatalf("rune-truncated CustomRules = %+v, want 120 runes", outEng.Policy.CustomRules)
	}
	v := (*outVuln.Vulnerabilities)[0]
	if v.AdvisoryID != "GO-2026-1234" || v.Ecosystem != "go" || v.URL != "https://pkg.go.dev/vuln/GO-2026-1234" {
		t.Fatalf("extracted vuln = %+v", v)
	}
}
