package linters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
)

func TestSecurityScannerRulesClassifyAsSecurityAndRubocopStyleAsStyle(t *testing.T) {
	secRules := []string{
		"checkov(CKV_AWS_19)",
		"zizmor(unpinned-uses)",
		"brakeman(Cross-Site Scripting)",
		"osv-scanner(DSA-5555-1)",
		"gitleaks(generic-api-key)",
	}
	for _, r := range secRules {
		if got := classForRule(r); got != config.ClassSecurity {
			t.Errorf("classForRule(%q) = %q, want security", r, got)
		}
	}
	styleRules := []string{
		"rubocop(Style/StringLiterals)",
		"rubocop(Layout/LineLength)",
		"rubocop(Metrics/MethodLength)",
		"rubocop(Naming/VariableName)",
	}
	for _, r := range styleRules {
		if got := classForRule(r); got != config.ClassStyle {
			t.Errorf("classForRule(%q) = %q, want style", r, got)
		}
	}
}

func TestOsvScannerFailsClosedOnNonZeroErrorExitCode(t *testing.T) {
	spec := osvScannerSpec()
	inv := invocation{files: []string{"go.mod"}}
	emptySARIF := []byte(`{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"osv-scanner"}},"results":[]}]}`)
	if _, err := spec.parse(inv, emptySARIF, 127); err == nil {
		t.Fatal("osv-scanner exit 127 with empty SARIF returned nil error; must fail closed")
	}
	if _, err := spec.parse(inv, emptySARIF, 0); err != nil {
		t.Fatalf("osv-scanner exit 0 returned unexpected error: %v", err)
	}
}

func TestGitleaksIsolatesIgnorePathChecksExitAndMatchesSecretFiles(t *testing.T) {
	spec := gitleaksSpec()
	inv := invocation{repoRoot: "/repo", config: "/tmp/gitleaks.toml", tmpDir: t.TempDir(), files: []string{"key.pem"}}
	argv := strings.Join(spec.args(inv), " ")
	if !strings.Contains(argv, "--gitleaks-ignore-path") {
		t.Errorf("gitleaks args missing --gitleaks-ignore-path: %s", argv)
	}
	if _, err := spec.parse(inv, nil, 1); err == nil {
		t.Error("gitleaks exit 1 returned nil error; must fail closed")
	}
	for _, p := range []string{"tls/server.pem", "certs/app.key", ".npmrc", ".netrc", "id_rsa", "infra/main.hcl", "app/page.svelte"} {
		if !spec.matches(p) {
			t.Errorf("gitleaks does not match high-risk secret file %q", p)
		}
	}
}

func TestBrakemanRequiresRailsAppAndFailsOnErrors(t *testing.T) {
	spec := brakemanSpec()
	nonRails := t.TempDir()
	tool := &catalogTool{spec: &spec}
	if err := tool.Detect(context.Background(), nonRails, []string{"lib/foo.rb"}); !errors.Is(err, errNoTargets) {
		t.Errorf("non-Rails repo Detect = %v, want errNoTargets", err)
	}
	if _, err := spec.parse(invocation{}, []byte(`{"warnings":[],"errors":[{"error":"parse error"}]}`), 0); err == nil {
		t.Error("brakeman JSON errors returned nil; must fail closed")
	}
	if _, err := spec.parse(invocation{}, []byte(`{"warnings":[]}`), 2); err == nil {
		t.Error("brakeman exit 2 returned nil; must fail closed")
	}
	rails := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rails, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rails, "config", "application.rb"), []byte("module App; end\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tool.Detect(context.Background(), rails, []string{"app/models/user.rb"}); errors.Is(err, errNoTargets) {
		t.Error("Rails repo returned errNoTargets despite config/application.rb")
	}
}

func TestOsvScannerAdvisoryAnchorsToFirstChangedLineOnLockfileBump(t *testing.T) {
	cfg := config.Defaults()
	cfg.Linters.OnlyChangedLines = true
	rawDiff := "diff --git a/go.mod b/go.mod\n--- a/go.mod\n+++ b/go.mod\n@@ -40,3 +40,4 @@\n \tgithub.com/a/b v1.0.0\n+\tgithub.com/vuln/pkg v0.1.0\n \tgithub.com/c/d v1.0.0\n"
	files, err := diff.Parse([]byte(rawDiff))
	if err != nil {
		t.Fatal(err)
	}
	set := &Set{cfg: cfg}
	got := set.normalize([]Finding{{
		Path: "go.mod", Line: 1, Rule: "osv-scanner(GHSA-1234-5678-9012)",
		Message: "vulnerable dep", Severity: config.SeverityWarning,
	}}, files)
	if len(got) != 1 || got[0].Line != 41 {
		t.Fatalf("normalized advisory = %+v, want 1 finding anchored at line 41", got)
	}
}
