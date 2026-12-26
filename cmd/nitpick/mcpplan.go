package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// mcpPlan is what registering the server with one client would do, worked out
// before anything is written so setup can report what is already in place and
// ask before touching a repository.
type mcpPlan struct {
	path    string
	repo    string
	rel     string
	content []byte
	command string
	current bool   // the file already holds exactly this
	manual  string // set when the client has no file to write; the command to run instead
}

// planMCP resolves where a client keeps its server list and what the file
// would contain, without writing it.
func planMCP(client mcpClient, req mcpInstall) (mcpPlan, error) {
	global, command := req.user, req.command

	// A project file is shared through version control, so it names the
	// command a teammate will have on PATH; a user file is this machine's,
	// so it names the binary that is here, whether or not PATH finds it.
	if command == "" {
		command = "nitpick"
		if global {
			if exe, err := os.Executable(); err == nil {
				command = exe
			}
		}
	}
	serverArgs := []string{"mcp"}

	var path, repo string
	switch {
	case global && client.user != nil:
		p, err := client.user()
		if err != nil {
			return mcpPlan{}, err
		}
		path = p
	case global:
		if client.name == "claude-code" {
			return mcpPlan{command: command, manual: fmt.Sprintf("Claude Code keeps user-scoped servers in its own store; run:\n\n  claude mcp add --scope user nitpick -- %s mcp\n", command)}, nil
		}
		return mcpPlan{}, fmt.Errorf("%s has no user-wide file this command knows; drop -user", client.name)
	case client.project != "":
		root, err := filepath.Abs(req.repo)
		if err != nil {
			return mcpPlan{}, err
		}
		repo = root
		path = filepath.Join(repo, client.project)
	default:
		return mcpPlan{}, fmt.Errorf("%s has no project file; pass -user", client.name)
	}

	p := mcpPlan{path: path, repo: repo, rel: client.project, command: command}
	read := os.ReadFile
	if repo != "" {
		root, err := os.OpenRoot(repo)
		if err != nil {
			return mcpPlan{}, err
		}
		defer func() { _ = root.Close() }()
		if _, err := installFileInfo(root, p.rel); err != nil && !errors.Is(err, os.ErrNotExist) {
			return mcpPlan{}, err
		}
		read = func(string) ([]byte, error) { return root.ReadFile(p.rel) }
	}
	existing, err := read(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return mcpPlan{}, err
	}
	if client.toml {
		p.content, err = mergeTOML(path, command, serverArgs)
	} else {
		cfg := map[string]any{}
		if len(bytes.TrimSpace(existing)) > 0 {
			if err := json.Unmarshal(existing, &cfg); err != nil {
				return mcpPlan{}, fmt.Errorf("%s is not JSON this command can merge into: %w", path, err)
			}
			if cfg == nil {
				return mcpPlan{}, fmt.Errorf("%s is not a JSON object", path)
			}
		}
		client.write(cfg, command, serverArgs)
		p.content, err = json.MarshalIndent(cfg, "", "  ")
		p.content = append(p.content, '\n')
	}
	if err != nil {
		return mcpPlan{}, err
	}
	p.current = bytes.Equal(existing, p.content)
	return p, nil
}

// apply writes the planned file, or with dryRun says what it would write.
func (p mcpPlan) apply(req mcpInstall, stdout io.Writer) error {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(stdout, format, a...) }
	if p.manual != "" {
		say("%s", p.manual)
		return nil
	}
	if req.dryRun {
		if req.terse {
			// A user file can hold credentials for unrelated servers, so a
			// preview across every client names the file and leaves its
			// contents alone.
			say("would write %s (server nitpick: %s mcp)\n", p.path, p.command)
			return nil
		}
		say("%s:\n%s", p.path, p.content)
		return nil
	}
	wrote, err := p.write()
	if err != nil {
		return err
	}
	if !wrote {
		say("server already registered in %s\n", p.path)
		return nil
	}
	say("wrote %s (server nitpick: %s mcp)\n", p.path, p.command)
	if _, err := exec.LookPath(p.command); err != nil && !filepath.IsAbs(p.command) {
		say("note: %q is not on PATH here; the client needs it on PATH, or pass -command with the binary's path\n", p.command)
	}
	return nil
}

func (p mcpPlan) write() (bool, error) {
	if p.repo != "" {
		root, err := os.OpenRoot(p.repo)
		if err != nil {
			return false, err
		}
		defer func() { _ = root.Close() }()
		if p.current {
			_, err := installFileInfo(root, p.rel)
			return false, err
		}
		return true, writeInstallFile(root, p.rel, p.content, 0o644, false)
	}

	dir := filepath.Dir(p.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	path := p.path
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		// Replace the dotfiles target, not the link that points to it.
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return false, err
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	rel := filepath.Base(path)
	if p.current {
		if _, err := installFileInfo(root, rel); err != nil {
			return false, err
		}
		f, err := root.Open(rel)
		if err != nil {
			return false, err
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil {
			return false, err
		}
		if mode := info.Mode().Perm(); mode&^0o600 != 0 {
			return false, f.Chmod(mode & 0o600)
		}
		return false, nil
	}
	return true, writeInstallFile(root, rel, p.content, 0o600, true)
}

func installFileInfo(root *os.Root, rel string) (os.FileInfo, error) {
	return walkInstallPath(root, rel, false)
}

// walkInstallPath checks every component because os.Root permits links that stay inside it.
func walkInstallPath(root *os.Root, rel string, createDirs bool) (os.FileInfo, error) {
	if !filepath.IsLocal(rel) || filepath.Clean(rel) != rel || rel == "." {
		return nil, fmt.Errorf("invalid install path %q", rel)
	}
	var info os.FileInfo
	var prefix string
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		prefix = filepath.Join(prefix, part)
		last := i == len(parts)-1
		st, err := root.Lstat(prefix)
		if !last && createDirs && errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir(prefix, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				return nil, err
			}
			st, err = root.Lstat(prefix)
		}
		if err != nil {
			return nil, err
		}
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			return nil, fmt.Errorf("refusing symlink in install path %q", filepath.Join(root.Name(), prefix))
		case !last && !st.IsDir():
			return nil, fmt.Errorf("install path component %q is not a directory", prefix)
		case last && !st.Mode().IsRegular():
			return nil, fmt.Errorf("install target %q is not a regular file", rel)
		}
		info = st
	}
	return info, nil
}

// writeInstallFile replaces the destination without opening it for writing.
func writeInstallFile(root *os.Root, rel string, data []byte, mode os.FileMode, private bool) error {
	info, err := walkInstallPath(root, rel, true)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp := filepath.Join(filepath.Dir(rel), ".nitpick-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	_, writeErr := f.Write(data)
	if writeErr == nil && info != nil {
		perm := info.Mode().Perm()
		if private {
			perm &= mode
		}
		writeErr = f.Chmod(perm)
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if _, err := installFileInfo(root, rel); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return root.Rename(tmp, rel)
}

// installMCP writes, or with dryRun shows, the nitpick server in one client's
// configuration. mcp install and setup both plan with planMCP, so a client is
// written the same way whichever command asked.
func installMCP(client mcpClient, req mcpInstall, stdout io.Writer) error {
	p, err := planMCP(client, req)
	if err != nil {
		return err
	}
	return p.apply(req, stdout)
}
