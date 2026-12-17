package linters

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/diff"
	"github.com/nitpick-oss/nitpick/internal/review"
)

func addedDiff(t *testing.T, path, content string) diff.Files {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	var b strings.Builder
	b.WriteString("diff --git a/" + path + " b/" + path + "\n")
	b.WriteString("new file mode 100644\n")
	b.WriteString("--- /dev/null\n")
	b.WriteString("+++ b/" + path + "\n")
	b.WriteString("@@ -0,0 +1," + itoa(len(lines)) + " @@\n")
	for _, l := range lines {
		b.WriteString("+" + l + "\n")
	}
	return parse(t, b.String())
}

func TestShellcheckLiveCatchesDefectIgnoresTreeConfigAndAppliesOperatorConfig(t *testing.T) {
	requireTool(t, "shellcheck")

	repo := t.TempDir()
	script := "#!/bin/sh\necho $UNQUOTED\n"
	writeFile(t, repo, "deploy.sh", script)
	writeFile(t, repo, ".shellcheckrc", "disable=SC2086\n")

	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"shellcheck"}
	cfg.Linters.AutoDetect = new(bool)

	set := New(repo, cfg, nil)
	findings, err := set.Run(context.Background(), addedDiff(t, "deploy.sh", script))
	if err != nil {
		t.Fatalf("Run isolated: %v", err)
	}
	if !hasRulePrefix(findings, "SC2086") {
		t.Fatalf("isolated findings = %+v, want SC2086 despite hostile .shellcheckrc", findings)
	}

	opDir := t.TempDir()
	opCfg := writeFile(t, opDir, "shellcheckrc", "enable=all\n")
	cfg.Linters.Configs = map[string]string{"shellcheck": opCfg}

	setOp := New(repo, cfg, nil)
	opFindings, err := setOp.Run(context.Background(), addedDiff(t, "deploy.sh", script))
	if err != nil {
		t.Fatalf("Run operator config: %v", err)
	}
	if !hasRulePrefix(opFindings, "SC2154") {
		t.Fatalf("operator config findings = %+v, want SC2154 from enable=all", opFindings)
	}

	// Missing target makes shellcheck exit 2 with {"comments":[]}; must fail loudly.
	tool := &catalogTool{spec: ptr(specByName(t, "shellcheck"))}
	if _, err := tool.Run(context.Background(), repo, []string{"deploy.sh", "missing.sh"}); err == nil {
		t.Fatal("shellcheck exit 2 on a missing target reported clean instead of an error")
	}
}

func TestYamllintLiveCatchesDefectAndFailsClosedOnBrokenOperatorConfig(t *testing.T) {
	requireTool(t, "yamllint")

	repo := t.TempDir()
	doc := "a: 1\na: 2\n"
	writeFile(t, repo, "cfg.yml", doc)
	writeFile(t, repo, ".yamllint", "rules:\n  key-duplicates: disable\n")

	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"yamllint"}
	cfg.Linters.AutoDetect = new(bool)

	set := New(repo, cfg, nil)
	findings, err := set.Run(context.Background(), addedDiff(t, "cfg.yml", doc))
	if err != nil {
		t.Fatalf("Run isolated: %v", err)
	}
	if !hasRulePrefix(findings, "key-duplicates") {
		t.Fatalf("findings = %+v, want key-duplicates despite hostile .yamllint", findings)
	}

	opDir := t.TempDir()
	badCfg := writeFile(t, opDir, "bad.yaml", "extends: [unterminated\n")
	tool := &catalogTool{spec: ptr(specByName(t, "yamllint")), cfg: fileConfig(repo, badCfg)}
	_, err = tool.Run(context.Background(), repo, []string{"cfg.yml"})
	if err == nil {
		t.Fatal("yamllint crash on invalid operator config reported clean instead of an error")
	}
}

func TestGitleaksLiveDetectsSecretRedactsItAndIgnoresTreeIgnoreFile(t *testing.T) {
	requireTool(t, "gitleaks")

	repo := t.TempDir()
	secret := "ghp_" + "1a2b3c4d5e6f7g8h9i0j1k2l3m4n5o6p7q8r"
	body := "TOKEN=" + secret + "\n"
	writeFile(t, repo, "app.env", body)
	absTarget := filepath.Join(repo, "app.env")
	writeFile(t, repo, ".gitleaksignore", absTarget+":github-pat:1\napp.env:github-pat:1\n")

	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"gitleaks"}
	cfg.Linters.AutoDetect = new(bool)

	set := New(repo, cfg, nil)
	findings, err := set.Run(context.Background(), addedDiff(t, "app.env", body))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(findings) == 0 {
		t.Fatal("gitleaks missed synthetic token or honored hostile .gitleaksignore")
	}
	for _, f := range findings {
		if strings.Contains(f.Title, secret) || strings.Contains(f.Rationale, secret) {
			t.Fatalf("gitleaks finding leaked raw secret: %+v", f)
		}
		if f.Class != string(config.ClassSecurity) {
			t.Errorf("gitleaks finding class = %s, want security", f.Class)
		}
	}
}

func TestBufLiveCatchesProtoViolationsAndFailsClosedOnBadConfig(t *testing.T) {
	requireTool(t, "buf")

	repo := t.TempDir()
	proto := "syntax = \"proto3\";\npackage badName;\nmessage foo_bar { string a = 1; }\n"
	writeFile(t, repo, "a.proto", proto)
	writeFile(t, repo, "buf.yaml", "version: v2\nlint:\n  use: []\n")

	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"buf"}
	cfg.Linters.AutoDetect = new(bool)

	set := New(repo, cfg, nil)
	findings, err := set.Run(context.Background(), addedDiff(t, "a.proto", proto))
	if err != nil {
		t.Fatalf("Run isolated: %v", err)
	}
	if !hasRulePrefix(findings, "MESSAGE_PASCAL_CASE") {
		t.Fatalf("findings = %+v, want MESSAGE_PASCAL_CASE despite hostile buf.yaml", findings)
	}

	opDir := t.TempDir()
	badCfg := writeFile(t, opDir, "bad-buf.yaml", "version: v999\n")
	tool := &catalogTool{spec: ptr(specByName(t, "buf")), cfg: fileConfig(repo, badCfg)}
	_, err = tool.Run(context.Background(), repo, []string{"a.proto"})
	if err == nil {
		t.Fatal("buf fatal exit 1 with empty stdout reported clean instead of an error")
	}
}

func TestClippyLiveDetectsWarningAndFailsClosedWithoutManifest(t *testing.T) {
	requireTool(t, "cargo")

	repo := t.TempDir()
	writeFile(t, repo, "Cargo.toml", "[package]\nname = \"sample\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	src := "fn main() {\n    let x = 1;\n    if x == x {\n        println!(\"hi\");\n    }\n}\n"
	writeFile(t, repo, "src/main.rs", src)

	cfg := config.Defaults()
	cfg.Linters.Enabled = []string{"clippy"}
	cfg.Linters.Trusted = []string{"clippy"}
	cfg.Linters.AutoDetect = new(bool)

	set := New(repo, cfg, nil)
	findings, err := set.Run(context.Background(), addedDiff(t, "src/main.rs", src))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasRulePrefix(findings, "clippy::eq_op") {
		t.Fatalf("findings = %+v, statuses = %+v, discarded = %+v, want clippy::eq_op", findings, set.Statuses(), set.Discarded())
	}

	noManifest := t.TempDir()
	writeFile(t, noManifest, "main.rs", "fn main() {}\n")
	tool := &catalogTool{spec: ptr(specByName(t, "clippy")), trusted: true}
	_, err = tool.Run(context.Background(), noManifest, []string{"main.rs"})
	if err == nil {
		t.Fatal("cargo clippy without Cargo.toml reported clean instead of an error")
	}
	if !strings.Contains(err.Error(), "Cargo.toml") {
		t.Errorf("clippy failure error = %q, want stderr mentioning Cargo.toml", err.Error())
	}
}

func TestEveryCatalogParserRejectsCrashExitWithEmptyReport(t *testing.T) {
	for _, spec := range catalog() {
		t.Run(spec.name, func(t *testing.T) {
			inv := invocation{repoRoot: "/repo", tmpDir: t.TempDir(), files: []string{"sample"}}
			// Pick an exit code that is never a valid clean or finding status for this tool.
			crashExit := 2
			switch spec.name {
			case "luacheck", "stylelint", "detekt", "swiftlint", "tflint":
				crashExit = 3
			case "pylint":
				crashExit = 32
			case "zizmor":
				crashExit = 1
			}
			if _, err := spec.parse(inv, nil, crashExit); err == nil {
				t.Errorf("%s: parse(nil, exit=%d) returned nil error; crashed tool would look clean", spec.name, crashExit)
			}
		})
	}
}

func TestLuacheckArgsUseOperatorConfigWhenSupplied(t *testing.T) {
	spec := specByName(t, "luacheck")
	isolated := spec.args(invocation{files: []string{"a.lua"}})
	if !slices.Contains(isolated, "--no-config") || slices.Contains(isolated, "--config") {
		t.Errorf("isolated luacheck args = %v, want --no-config without --config", isolated)
	}
	withCfg := spec.args(invocation{config: "/etc/nitpick/luacheckrc", files: []string{"a.lua"}})
	if slices.Contains(withCfg, "--no-config") {
		t.Errorf("operator luacheck args = %v, must not pass --no-config alongside --config", withCfg)
	}
	idx := slices.Index(withCfg, "--config")
	if idx < 0 || idx+1 >= len(withCfg) || withCfg[idx+1] != "/etc/nitpick/luacheckrc" {
		t.Errorf("operator luacheck args = %v, want --config /etc/nitpick/luacheckrc", withCfg)
	}
}

func TestCatalogRunIncludesStderrWhenParserRejectsFailure(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'fatal: bad config syntax' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "buf"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	tool := &catalogTool{spec: ptr(specByName(t, "buf"))}
	_, err := tool.Run(context.Background(), t.TempDir(), []string{"a.proto"})
	if err == nil {
		t.Fatal("expected error from failing buf stub")
	}
	if !strings.Contains(err.Error(), "fatal: bad config syntax") {
		t.Errorf("error = %q, want stderr reason propagated", err.Error())
	}
}

func hasRulePrefix(findings []review.Finding, rule string) bool {
	for _, f := range findings {
		if strings.Contains(f.Source, rule) || strings.Contains(f.Title, rule) || strings.Contains(f.Rationale, rule) {
			return true
		}
	}
	return false
}
