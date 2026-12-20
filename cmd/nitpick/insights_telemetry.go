package main

import (
	"log/slog"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/insights"
	"github.com/nitpick-oss/nitpick/internal/inventory"
	"github.com/nitpick-oss/nitpick/internal/redact"
	"github.com/nitpick-oss/nitpick/internal/review"
)

var (
	advisoryIDPattern  = regexp.MustCompile(`\b((?:GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4})|(?:CVE-\d{4}-\d{4,})|(?:GO-\d{4}-\d{4,})|(?:RUSTSEC-\d{4}-\d{4,})|(?:PYSEC-\d{4}-\d{4,})|(?:OSV-\d{4}-\d{4,}))\b`)
	advisoryURLPattern = regexp.MustCompile(`https://[^\s)\]>"']+`)
)

// enrichInsightsReport attaches repository package inventory, scanner-backed
// vulnerabilities, and redacted review policy to an insights submission.
// Any signal whose producer did not run is left nil so the server never clears
// an earlier snapshot on missing evidence.
func enrichInsightsReport(out *jsonReport, cfg *config.Config, repoDir string, report *review.Report, log *slog.Logger) {
	if out == nil {
		return
	}
	if dir := strings.TrimSpace(repoDir); dir != "" {
		pkgs, err := inventory.ExtractDir(dir)
		if err != nil {
			if log != nil {
				log.Warn("insights: could not extract package inventory", "error", err)
			}
		} else {
			converted := make([]insights.Package, 0, len(pkgs))
			for _, p := range pkgs {
				converted = append(converted, insights.Package{
					Ecosystem:    p.Ecosystem,
					Name:         p.Name,
					Version:      p.Version,
					ManifestPath: p.ManifestPath,
					Direct:       p.Direct,
				})
			}
			out.Packages = &converted
		}
	}

	if report != nil && osvScannerRan(report.Linters) {
		vulns := extractVulnerabilitiesFromReport(report)
		out.Vulnerabilities = &vulns
	}

	if effective := effectivePolicyConfig(cfg, report); effective != nil {
		pol := buildRedactedPolicy(effective, report)
		out.Policy = &pol
	}
}

func effectivePolicyConfig(cfg *config.Config, report *review.Report) *config.Config {
	if report != nil && report.Policy.Config != nil {
		return report.Policy.Config
	}
	return cfg
}

func osvScannerRan(linters []review.LinterStatus) bool {
	for _, l := range linters {
		if l.Linter == "osv-scanner" && l.Outcome == review.LinterRan {
			return true
		}
	}
	return false
}

func extractVulnerabilitiesFromReport(report *review.Report) []insights.Vulnerability {
	vulns := make([]insights.Vulnerability, 0)
	seen := map[string]bool{}
	collect := func(findings []review.Finding) {
		for _, f := range findings {
			if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(f.Source)), "osv-scanner") {
				continue
			}
			blob := f.Title + "\n" + f.Rationale + "\n" + f.Citation
			adv := advisoryIDPattern.FindString(blob)
			if adv == "" {
				adv = strings.TrimSpace(f.Title)
			}
			if adv == "" {
				continue
			}
			pkg := inferPackageFromPath(f.Path, f.Title)
			key := adv + "\x00" + pkg
			if seen[key] {
				continue
			}
			seen[key] = true
			advURL := advisoryURLPattern.FindString(blob)
			vulns = append(vulns, insights.Vulnerability{
				AdvisoryID: adv,
				Package:    pkg,
				Ecosystem:  inferEcosystemFromPath(f.Path),
				Severity:   f.Sev().String(),
				Title:      redact.Secrets(strings.TrimSpace(f.Title)),
				URL:        advURL,
			})
		}
	}
	collect(report.AnalyzerFindings)
	collect(report.Findings)
	return vulns
}

func inferEcosystemFromPath(p string) string {
	base := strings.ToLower(filepath.Base(p))
	switch base {
	case "go.mod", "go.sum":
		return "go"
	case "package.json", "package-lock.json", "yarn.lock", "pnpm-lock.yaml":
		return "npm"
	case "requirements.txt", "poetry.lock", "pipfile.lock", "uv.lock":
		return "pypi"
	case "cargo.toml", "cargo.lock":
		return "cargo"
	default:
		return "unknown"
	}
}

func inferPackageFromPath(p, title string) string {
	if m := strings.Fields(title); len(m) > 0 {
		for _, tok := range m {
			clean := strings.Trim(tok, "()[],:;\"'`")
			if clean == "" || advisoryIDPattern.MatchString(clean) {
				continue
			}
			if strings.Contains(clean, "/") || strings.Contains(clean, "@") || strings.Contains(clean, "-") {
				return clean
			}
		}
	}
	if strings.TrimSpace(p) != "" {
		return filepath.ToSlash(p)
	}
	return "dependency"
}

func buildRedactedPolicy(cfg *config.Config, report *review.Report) insights.RepoPolicy {
	mode := "general"
	switch {
	case report != nil && report.FastReview:
		mode = "fast"
	case (report != nil && report.Practices != nil) || cfg.Practices.Profile == "engineering":
		mode = "engineering"
	case len(cfg.Review.Deep.Agents) > 1:
		mode = "deep"
	}

	analyzers := make([]string, 0, len(cfg.Linters.Enabled))
	seenA := map[string]bool{}
	for _, a := range cfg.Linters.Enabled {
		a = strings.TrimSpace(a)
		if a == "" || seenA[a] {
			continue
		}
		seenA[a] = true
		analyzers = append(analyzers, a)
	}
	sort.Strings(analyzers)

	rules := make([]string, 0, len(cfg.Instructions))
	for _, ins := range cfg.Instructions {
		firstLine := strings.TrimSpace(strings.Split(strings.TrimSpace(ins.Prompt), "\n")[0])
		if firstLine == "" {
			continue
		}
		label := redact.Secrets(firstLine)
		if p := strings.TrimSpace(ins.Path); p != "" {
			label = p + ": " + label
		}
		if runes := []rune(label); len(runes) > 120 {
			label = string(runes[:120])
		}
		rules = append(rules, label)
	}
	sort.Strings(rules)

	learningsMode := strings.TrimSpace(cfg.Review.Learnings.Mode)
	if learningsMode == "" {
		if cfg.Review.Learnings.LearnFromReplies {
			learningsMode = "approve"
		} else {
			learningsMode = "off"
		}
	}

	wholePR := cfg.Review.WholePullRequest != nil && *cfg.Review.WholePullRequest
	return insights.RepoPolicy{
		ReviewMode:    mode,
		MinSeverity:   string(cfg.Review.MinSeverity),
		FailOn:        string(cfg.Review.FailOn),
		WholePR:       wholePR,
		Analyzers:     analyzers,
		CustomRules:   rules,
		LearningsMode: learningsMode,
	}
}
