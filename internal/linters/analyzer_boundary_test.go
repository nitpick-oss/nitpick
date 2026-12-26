package linters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/review"
)

func TestAnalyzerProcessesReceiveSanitizedEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell stub")
	}
	secrets := []string{"GITHUB_TOKEN", "NITPICK_APP_PRIVATE_KEY", "OPENROUTER_API_KEY", "ANTHROPIC_API_KEY", "AWS_SECRET_ACCESS_KEY", "ACTIONS_ID_TOKEN_REQUEST_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "KUBECONFIG"}
	for _, name := range secrets {
		t.Setenv(name, "synthetic-value")
	}
	t.Setenv("GOTOOLCHAIN", "local")
	repo, trusted, aliases := t.TempDir(), t.TempDir(), t.TempDir()
	repoBin := filepath.Join(repo, "bin")
	if err := os.Mkdir(repoBin, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(aliases, "bin")
	if err := os.Symlink(repoBin, alias); err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\nprintf '%s\\n' \"$PATH\" \"$GOTOOLCHAIN\"\n"
	for _, name := range secrets {
		stub += "if [ \"${" + name + "+set}\" ]; then printf '%s\\n' '" + name + "'; fi\n"
	}
	if err := os.WriteFile(filepath.Join(trusted, "test-analyzer"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{"", ".", "./tools", repoBin, alias, trusted}, string(os.PathListSeparator)))
	ctx := context.Background()
	set := New(repo, baseConfig(), nil)
	commandOut, _, commandErr := runCommand(ctx, repo, repo, "test-analyzer", nil)
	toolOut, _, _, toolErr := runTool(ctx, repo, repo, "test-analyzer", nil)
	checkpointOut, checkpointErr := set.checkpointCommand(ctx, "test-analyzer")
	if err := errors.Join(commandErr, toolErr, checkpointErr); err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][]byte{"runCommand": commandOut, "runTool": toolOut, "checkpointCommand": checkpointOut} {
		if want := trusted + "\nlocal\n"; string(got) != want {
			t.Errorf("%s environment summary = %q, want %q", name, got, want)
		}
	}
}

func TestPowerShellAnalyzerKeepsTargetAndSettingsOutOfCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell stub")
	}
	repo, bin := t.TempDir(), t.TempDir()
	target := "team’s ‘deploy; [a-z].ps1"
	writeFile(t, repo, target, "# PowerShell fixture\n")
	capture := filepath.Join(bin, "argv")
	t.Setenv("CAPTURE", capture)
	t.Setenv("PATH", bin)
	stub := `#!/bin/sh
printf '%s\n' "$@" "$NITPICK_PSSA_TARGET" "$NITPICK_PSSA_SETTINGS" > "$CAPTURE"
if [ -r "$NITPICK_PSSA_SETTINGS" ]; then
    IFS= read -r settings < "$NITPICK_PSSA_SETTINGS"
    printf '%s\n' "$settings" >> "$CAPTURE"
fi
printf '[]\n'
`
	if err := os.WriteFile(filepath.Join(bin, "pwsh"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	spec := psScriptAnalyzerSpec()
	tool := &catalogTool{spec: &spec}
	if _, err := tool.Run(context.Background(), repo, []string{target}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(fields) != 7 {
		t.Fatalf("expected four arguments, two environment paths and settings content; got %d fields", len(fields))
	}
	const command = "$ErrorActionPreference = 'Stop'; Invoke-ScriptAnalyzer -ScriptDefinition (Get-Content -Raw -LiteralPath $env:NITPICK_PSSA_TARGET) -Settings (Import-PowerShellDataFile -LiteralPath $env:NITPICK_PSSA_SETTINGS) | Select-Object RuleName,Severity,Line,Message | ConvertTo-Json -AsArray -Depth 2"
	if !slices.Equal(fields[:4], []string{"-NoProfile", "-NonInteractive", "-Command", command}) {
		t.Errorf("PowerShell argv = %q", fields[:4])
	}
	if fields[4] != filepath.Join(repo, target) || filepath.Base(fields[5]) != "PSScriptAnalyzerSettings.psd1" || fields[6] != "@{ IncludeDefaultRules = $true }" {
		t.Errorf("unexpected target or shipped settings: %q", fields[4:])
	}
}

func TestChangedNonregularAndEscapingPathsAreUncovered(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, repo, "real.py", "pass\n")
	outside := t.TempDir()
	writeFile(t, outside, "other.py", "pass\n")
	writeFile(t, outside, "package-lock.json", "{}\n")
	for name, target := range map[string]string{"escape.py": filepath.Join(outside, "other.py"), "local.py": "real.py", "package-lock.json": filepath.Join(outside, "package-lock.json")} {
		if err := os.Symlink(target, filepath.Join(repo, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	if err := os.Mkdir(filepath.Join(repo, "directory.py"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := baseConfig()
	set := New(repo, cfg, nil)
	source, lockfiles := &inputRecordingRunner{name: "recorder"}, &inputRecordingRunner{name: "osv-scanner"}
	set.runners = []Runner{source, lockfiles}
	var patch strings.Builder
	for _, path := range []string{"escape.py", "local.py", "directory.py", "package-lock.json"} {
		patch.WriteString("diff --git a/" + path + " b/" + path + "\n--- a/" + path + "\n+++ b/" + path + "\n@@ -1 +1 @@\n-old\n+new\n")
	}
	if _, err := set.Run(context.Background(), parse(t, patch.String())); err != nil {
		t.Fatal(err)
	}
	if want := []string{"local.py"}; !slices.Equal(source.paths, want) || !slices.Equal(lockfiles.paths, want) {
		t.Errorf("analyzer paths: source=%v lockfiles=%v, want %v", source.paths, lockfiles.paths, want)
	}
	var uncovered []string
	for _, gap := range set.Uncovered() {
		if gap.Reason == review.UncoveredNotSelected {
			uncovered = append(uncovered, gap.Path)
		}
	}
	slices.Sort(uncovered)
	if want := []string{"directory.py", "escape.py", "package-lock.json"}; !slices.Equal(uncovered, want) {
		t.Errorf("uncovered = %v, want %v", uncovered, want)
	}
}

type inputRecordingRunner struct {
	name  string
	paths []string
}

func (r *inputRecordingRunner) Name() string { return r.name }

func (r *inputRecordingRunner) Detect(context.Context, string, []string) error { return nil }

func (r *inputRecordingRunner) Run(_ context.Context, _ string, paths []string) ([]Finding, error) {
	r.paths = slices.Clone(paths)
	return nil, nil
}
