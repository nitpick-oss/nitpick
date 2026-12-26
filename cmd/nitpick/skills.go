package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/plugins"
)

// skillPrefix namespaces the installed folders. The shipped names (security,
// code-smell) are ordinary words a person may already have a skill called,
// and a harness loading both would keep one. Claude Code's plugin form gets a
// namespace for free; a copied folder does not.
const skillPrefix = "nitpick-"

// skillSet is one skill's files as they will be written.
type skillSet struct {
	name  string
	files map[string][]byte // path relative to the skill folder
}

// bundledSkills reads the embedded skills and renames each to skillPrefix+name:
// the folder, the name in its front matter (a harness requires the two to
// match), and the backticked mentions of the other skills in its text.
func bundledSkills() ([]skillSet, error) {
	entries, err := fs.ReadDir(plugins.Skills, plugins.SkillsRoot)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	var oldNames []string
	oldNames = append(oldNames, names...)
	var out []skillSet
	for _, name := range names {
		set := skillSet{name: skillPrefix + name, files: map[string][]byte{}}
		root := path.Join(plugins.SkillsRoot, name)
		err := fs.WalkDir(plugins.Skills, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := fs.ReadFile(plugins.Skills, p)
			if err != nil {
				return err
			}
			rel := strings.TrimPrefix(p, root+"/")
			if rel == "SKILL.md" {
				data = []byte(renameSkill(string(data), name, oldNames))
			}
			set.files[rel] = data
			return nil
		})
		if err != nil {
			return nil, err
		}
		if _, ok := set.files["SKILL.md"]; !ok {
			return nil, fmt.Errorf("embedded skill %s has no SKILL.md", name)
		}
		out = append(out, set)
	}
	return out, nil
}

var frontName = regexp.MustCompile(`(?m)^name:\s*\S+`)

func renameSkill(text, name string, all []string) string {
	text = frontName.ReplaceAllString(text, "name: "+skillPrefix+name)
	for _, other := range all {
		text = strings.ReplaceAll(text, "`"+other+"`", "`"+skillPrefix+other+"`")
	}
	return text
}

// skillLocation leaves the root and relative folder empty for unsupported scopes.
func skillLocation(c mcpClient, req mcpInstall) (base, rel string, err error) {
	if req.user {
		if len(c.skillsUser) == 0 {
			return "", "", nil
		}
		base, err = homePath()
		return base, filepath.Join(c.skillsUser...), err
	}
	if len(c.skillsProject) == 0 {
		return "", "", nil
	}
	base, err = filepath.Abs(req.repo)
	return base, filepath.Join(c.skillsProject...), err
}

// skillPlan is what installing the bundled skills into one client would do:
// which are absent or differ from the bundled text, and which already match.
type skillPlan struct {
	dir      string // "" when the client has no skills folder in this scope
	repo     string
	rel      string
	pending  []skillSet
	replaced int // pending skills that exist on disk with other contents
	current  int // skills already identical to the bundled ones
}

func planSkills(c mcpClient, req mcpInstall) (skillPlan, error) {
	base, rel, err := skillLocation(c, req)
	if err != nil || rel == "" {
		return skillPlan{}, err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return skillPlan{}, err
	}
	defer func() { _ = root.Close() }()
	sets, err := bundledSkills()
	if err != nil {
		return skillPlan{}, err
	}
	p := skillPlan{dir: filepath.Join(base, rel), repo: base, rel: rel}
	for _, s := range sets {
		state, err := skillState(root, filepath.Join(rel, s.name), s)
		if err != nil {
			return skillPlan{}, err
		}
		switch state {
		case skillCurrent:
			p.current++
		case skillOutdated:
			p.replaced++
			p.pending = append(p.pending, s)
		default:
			p.pending = append(p.pending, s)
		}
	}
	return p, nil
}

const (
	skillMissing = iota
	skillCurrent
	skillOutdated
)

// skillState compares a skill folder on disk with the bundled files. A file
// the bundle does not carry is ignored, since the folder may hold the user's
// own additions; a missing or different bundled file makes it outdated.
func skillState(root *os.Root, folder string, s skillSet) (int, error) {
	state := skillCurrent
	for rel, want := range s.files {
		name := filepath.Join(folder, filepath.FromSlash(rel))
		_, err := installFileInfo(root, name)
		var got []byte
		if err == nil {
			got, err = root.ReadFile(name)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return skillMissing, err
		}
		if err != nil || !bytes.Equal(got, want) {
			state = skillOutdated
		}
	}
	if _, err := root.Stat(folder); errors.Is(err, os.ErrNotExist) {
		return skillMissing, nil
	} else if err != nil {
		return skillMissing, err
	}
	return state, nil
}

func (p skillPlan) apply(c mcpClient, req mcpInstall, stdout io.Writer) error {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(stdout, format, a...) }
	if p.dir == "" {
		scope := "project"
		if req.user {
			scope = "user"
		}
		say("  skills: %s has no %s skills folder; skipped\n", c.name, scope)
		return nil
	}
	if len(p.pending) == 0 {
		say("  skills: %d already up to date in %s\n", p.current, p.dir)
		return nil
	}
	if req.dryRun {
		say("  would write %d skills to %s\n", len(p.pending), p.dir)
		return nil
	}
	root, err := os.OpenRoot(p.repo)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, s := range p.pending {
		for rel, data := range s.files {
			name := filepath.Join(p.rel, s.name, filepath.FromSlash(rel))
			if err := writeInstallFile(root, name, data, 0o644, false); err != nil {
				return err
			}
		}
	}
	extra := ""
	if p.replaced > 0 {
		extra = fmt.Sprintf(" (%d updated)", p.replaced)
	}
	if p.current > 0 {
		extra += fmt.Sprintf(", %d already current", p.current)
	}
	say("  wrote %d skills to %s%s\n", len(p.pending), p.dir, extra)
	return nil
}
