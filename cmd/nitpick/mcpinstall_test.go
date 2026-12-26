package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, data)
	}
	return m
}

func TestMCPInstallWritesEachProjectClientAndKeepsWhatIsThere(t *testing.T) {
	repo := t.TempDir()
	// An existing Cursor file with another server and a setting survives.
	if err := os.MkdirAll(filepath.Join(repo, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".cursor", "mcp.json"), []byte(`{"mcpServers":{"other":{"command":"x"}},"theme":"dark"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude-code", "cursor", "vscode", "opencode", "gemini-cli"} {
		var out bytes.Buffer
		if err := runMCPInstall([]string{"-repo", repo, name}, &out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(out.String(), "wrote ") {
			t.Errorf("%s: %s", name, out.String())
		}
	}
	cursor := readJSON(t, filepath.Join(repo, ".cursor", "mcp.json"))
	servers := cursor["mcpServers"].(map[string]any)
	if servers["other"] == nil || cursor["theme"] != "dark" {
		t.Errorf("cursor's existing content was lost: %v", cursor)
	}
	np := servers["nitpick"].(map[string]any)
	if np["command"] != "nitpick" || np["args"].([]any)[0] != "mcp" {
		t.Errorf("cursor server = %v", np)
	}
	claude := readJSON(t, filepath.Join(repo, ".mcp.json"))
	if claude["mcpServers"].(map[string]any)["nitpick"] == nil {
		t.Errorf("claude-code = %v", claude)
	}
	vscode := readJSON(t, filepath.Join(repo, ".vscode", "mcp.json"))
	if vscode["servers"].(map[string]any)["nitpick"].(map[string]any)["type"] != "stdio" {
		t.Errorf("vscode = %v", vscode)
	}
	oc := readJSON(t, filepath.Join(repo, "opencode.json"))
	ocs := oc["mcp"].(map[string]any)["nitpick"].(map[string]any)
	if ocs["type"] != "local" || ocs["enabled"] != true || oc["$schema"] == nil {
		t.Errorf("opencode = %v", oc)
	}
	if cmd := ocs["command"].([]any); len(cmd) != 2 || cmd[0] != "nitpick" || cmd[1] != "mcp" {
		t.Errorf("opencode command = %v", cmd)
	}
	gem := readJSON(t, filepath.Join(repo, ".gemini", "settings.json"))
	if gem["mcpServers"].(map[string]any)["nitpick"] == nil {
		t.Errorf("gemini = %v", gem)
	}
}

func TestMCPInstallUserScopeUsesTheHomeAndThisBinary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "appdata"))
	exe, _ := os.Executable()

	var out bytes.Buffer
	if err := runMCPInstall([]string{"-user", "cursor"}, &out); err != nil {
		t.Fatal(err)
	}
	cur := readJSON(t, filepath.Join(home, ".cursor", "mcp.json"))
	if got := cur["mcpServers"].(map[string]any)["nitpick"].(map[string]any)["command"]; got != exe {
		t.Errorf("user-scoped command = %v, want this binary %s", got, exe)
	}

	// Reinstalling must keep the environment used to authenticate providers.
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte("model = \"o3\"\n\n[mcp_servers.nitpick]\ncommand = \"old\"\nargs = [\"mcp\"]\n\n[mcp_servers.nitpick.env]\nOLD = \"1\"\n\n[mcp_servers.other]\ncommand = \"y\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := runMCPInstall([]string{"-user", "-command", "nitpick", "codex"}, &out); err != nil {
			t.Fatal(err)
		}
	}
	codexData, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	got := string(codexData)
	if strings.Count(got, "[mcp_servers.nitpick]") != 1 || !strings.Contains(got, "model = \"o3\"") || !strings.Contains(got, "[mcp_servers.other]") || strings.Contains(got, "\"old\"") || !strings.Contains(got, "[mcp_servers.nitpick.env]") {
		t.Errorf("codex config:\n%s", got)
	}
	var cfg map[string]any
	if err := toml.Unmarshal(codexData, &cfg); err != nil {
		t.Fatal(err)
	}
	server := cfg["mcp_servers"].(map[string]any)["nitpick"].(map[string]any)
	if server["command"] != "nitpick" || !reflect.DeepEqual(server["args"], []any{"mcp"}) || server["tool_timeout_sec"] != int64(3600) {
		t.Errorf("codex server block:\n%s", got)
	}

	// Claude Code has no user file this command writes; it prints the command.
	out.Reset()
	if err := runMCPInstall([]string{"-user", "claude-code"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "claude mcp add --scope user nitpick --") {
		t.Errorf("claude-code -user = %s", out.String())
	}
}

func TestMCPUserInstallCreates0600Config(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("requires Unix permission bits")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".cursor")
	path := filepath.Join(dir, "mcp.json")
	install := func(command string) {
		t.Helper()
		if err := runMCPInstall([]string{"-user", "-command", command, "cursor"}, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	assertMode := func(path string, want os.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %04o, want %04o", filepath.Base(path), got, want)
		}
	}
	install("nitpick")
	assertMode(dir, 0o700)
	assertMode(path, 0o600)

	for _, tc := range []struct {
		before, want os.FileMode
		command      string
	}{
		{0o664, 0o600, "nitpick"}, // No content change.
		{0o664, 0o600, "nitpick-new"},
		{0o400, 0o400, "nitpick-newer"},
	} {
		if err := os.Chmod(path, tc.before); err != nil {
			t.Fatal(err)
		}
		install(tc.command)
		assertMode(path, tc.want)
	}
}

func TestMCPInstallOnlyFollowsUserScopeConfigSymlinks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	target := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(target, []byte(`{"mcpServers":{"other":{"command":"other"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	for _, dir := range []string{home, repo} {
		path := filepath.Join(dir, ".cursor", "mcp.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	if err := runMCPInstall([]string{"-repo", repo, "cursor"}, io.Discard); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("project install: expected symlink refusal, got %v", err)
	}
	if err := runMCPInstall([]string{"-user", "-command", "nitpick", "cursor"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(filepath.Join(home, ".cursor", "mcp.json")); err != nil || got != target {
		t.Fatalf("user config link = %q, %v; want %q", got, err, target)
	}
	servers := readJSON(t, target)["mcpServers"].(map[string]any)
	if servers["other"] == nil || servers["nitpick"] == nil {
		t.Errorf("target servers = %v; want both other and nitpick", servers)
	}
}

func TestMCPProjectInstallRefusesSymlinkEscape(t *testing.T) {
	for _, rel := range []string{".cursor", filepath.Join(".cursor", "mcp.json")} {
		t.Run(rel, func(t *testing.T) {
			repo := t.TempDir()
			link := filepath.Join(repo, rel)
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(t.TempDir(), "unused"), link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			if err := runMCPInstall([]string{"-repo", repo, "cursor"}, io.Discard); err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("expected symlink refusal, got %v", err)
			}
		})
	}
}

func TestMCPInstallPrintDoesNotWriteAndRefusesUnknownClients(t *testing.T) {
	repo := t.TempDir()
	var out bytes.Buffer
	if err := runMCPInstall([]string{"-repo", repo, "-print", "cursor"}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".cursor", "mcp.json")); err == nil {
		t.Error("-print wrote the file")
	}
	if !strings.Contains(out.String(), `"nitpick"`) {
		t.Errorf("-print output: %s", out.String())
	}
	// A preview remains a preview after installation: scripts use its JSON,
	// while an ordinary install is the one that reports "already registered".
	if err := runMCPInstall([]string{"-repo", repo, "cursor"}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runMCPInstall([]string{"-repo", repo, "-print", "cursor"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"nitpick"`) {
		t.Errorf("current -print output: %s", out.String())
	}
	if err := runMCPInstall([]string{"-repo", repo, "zed"}, &out); err == nil || !strings.Contains(err.Error(), "unknown client") {
		t.Errorf("unknown client err = %v", err)
	}
	if err := runMCPInstall([]string{"-repo", repo, "windsurf"}, &out); err == nil || !strings.Contains(err.Error(), "-user") {
		t.Errorf("windsurf without -user err = %v", err)
	}
	if err := runMCPInstall([]string{"-repo", repo, "-print", "-user", "windsurf"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := mcpClientNames(); len(got) != 8 {
		t.Errorf("clients = %v", got)
	}
}

// TestMCPInstallTakesFlagsOnEitherSideOfTheClient holds the command to the
// usage line it prints, "<client> [flags]". Go's flag package stops at the
// first non-flag argument, so `mcp install codex -user` counted two
// positionals and was refused with the -user it had just been given listed in
// the usage it printed. docs/usage.md documents that order on the first
// command a day-one operator copies.
func TestMCPInstallTakesFlagsOnEitherSideOfTheClient(t *testing.T) {
	for _, args := range [][]string{
		{"claude-desktop", "-user", "-print"},
		{"-user", "-print", "claude-desktop"},
		{"-user", "claude-desktop", "-print"},
	} {
		var out bytes.Buffer
		if err := runMCPInstall(args, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out.String(), "claude_desktop_config.json") {
			t.Errorf("%v printed %q", args, out.String())
		}
	}

	// Two client names is still one too many, whichever side the flags sit on.
	var out bytes.Buffer
	if err := runMCPInstall([]string{"codex", "-user", "claude-desktop"}, &out); err == nil {
		t.Error("two client names were accepted")
	}
}
