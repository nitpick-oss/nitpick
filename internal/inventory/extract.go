// Package inventory extracts declared software dependencies from standard
// repository manifests without executing code or making network calls.
package inventory

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	maxManifestBytes = 2 << 20
	maxPackages      = 2000
)

// Package is one dependency declared in a repository manifest.
type Package struct {
	Ecosystem    string `json:"ecosystem"`
	Name         string `json:"name"`
	Version      string `json:"version"`
	ManifestPath string `json:"manifest_path"`
	Direct       bool   `json:"direct"`
}

// ExtractDir walks root (skipping vendor, node_modules, and hidden directories)
// and extracts dependencies from recognized manifests: go.mod, package.json,
// requirements.txt, and Cargo.toml.
func ExtractDir(root string) ([]Package, error) {
	if strings.TrimSpace(root) == "" {
		return nil, nil
	}
	var out []Package
	seen := map[string]bool{}
	add := func(p Package) {
		p.Ecosystem = strings.TrimSpace(p.Ecosystem)
		p.Name = strings.TrimSpace(p.Name)
		p.Version = strings.TrimSpace(p.Version)
		p.ManifestPath = filepath.ToSlash(strings.TrimPrefix(p.ManifestPath, "./"))
		if p.Ecosystem == "" || p.Name == "" || len(out) >= maxPackages {
			return
		}
		key := p.Ecosystem + "\x00" + p.Name + "\x00" + p.Version + "\x00" + p.ManifestPath
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, p)
	}

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if p == root {
				return werr
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "target" || name == "dist" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if len(out) >= maxPackages {
			return fs.SkipAll
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		switch name {
		case "go.mod":
			data, err := readBounded(p)
			if err == nil {
				for _, pkg := range parseGoMod(data, rel) {
					add(pkg)
				}
			}
		case "package.json":
			data, err := readBounded(p)
			if err == nil {
				for _, pkg := range parsePackageJSON(data, rel) {
					add(pkg)
				}
			}
		case "requirements.txt":
			data, err := readBounded(p)
			if err == nil {
				for _, pkg := range parseRequirementsTxt(data, rel) {
					add(pkg)
				}
			}
		case "Cargo.toml":
			data, err := readBounded(p)
			if err == nil {
				for _, pkg := range parseCargoToml(data, rel) {
					add(pkg)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Ecosystem != out[j].Ecosystem {
			return out[i].Ecosystem < out[j].Ecosystem
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		if out[i].ManifestPath != out[j].ManifestPath {
			return out[i].ManifestPath < out[j].ManifestPath
		}
		return out[i].Version < out[j].Version
	})
	return out, nil
}

func readBounded(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxManifestBytes {
		return nil, os.ErrInvalid
	}
	return os.ReadFile(path)
}

func parseGoMod(data []byte, manifest string) []Package {
	var out []Package
	inRequire := false
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		indirect := strings.Contains(line, "// indirect")
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "require (") || line == "require(" {
			inRequire = true
			continue
		}
		if inRequire && line == ")" {
			inRequire = false
			continue
		}
		if rest, ok := strings.CutPrefix(line, "require "); ok && !inRequire {
			fields := strings.Fields(rest)
			if len(fields) >= 2 {
				out = append(out, Package{Ecosystem: "go", Name: fields[0], Version: fields[1], ManifestPath: manifest, Direct: !indirect})
			}
			continue
		}
		if inRequire {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				out = append(out, Package{Ecosystem: "go", Name: fields[0], Version: fields[1], ManifestPath: manifest, Direct: !indirect})
			}
		}
	}
	return out
}

func parsePackageJSON(data []byte, manifest string) []Package {
	var parsed struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil
	}
	var out []Package
	for name, ver := range parsed.Dependencies {
		out = append(out, Package{Ecosystem: "npm", Name: name, Version: ver, ManifestPath: manifest, Direct: true})
	}
	for name, ver := range parsed.DevDependencies {
		out = append(out, Package{Ecosystem: "npm", Name: name, Version: ver, ManifestPath: manifest, Direct: true})
	}
	return out
}

var (
	reqLineRe  = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)(?:\[[^\]]+\])?\s*(?:(==|>=|<=|~=|!=|>|<)\s*([^\s;#]+))?(?:\s*(?:;.*)?)$`)
	reqDirectR = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)(?:\[[^\]]+\])?\s*@\s*(\S+)`)
)

func parseRequirementsTxt(data []byte, manifest string) []Package {
	var out []Package
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if idx := strings.Index(line, " #"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}
		// Skip bare VCS/URL/local path requirements (e.g. git+https://..., ./pkg, /abs/pkg).
		if strings.HasPrefix(line, ".") || strings.HasPrefix(line, "/") || strings.HasPrefix(line, "\\") {
			continue
		}
		if m := reqDirectR.FindStringSubmatch(line); m != nil {
			out = append(out, Package{Ecosystem: "pypi", Name: strings.ToLower(m[1]), Version: m[2], ManifestPath: manifest, Direct: true})
			continue
		}
		if strings.Contains(line, "://") || strings.Contains(line, "/") || strings.Contains(line, "\\") {
			continue
		}
		if m := reqLineRe.FindStringSubmatch(line); m != nil {
			ver := ""
			if m[2] != "" && m[3] != "" {
				ver = m[2] + m[3]
			}
			out = append(out, Package{Ecosystem: "pypi", Name: strings.ToLower(m[1]), Version: ver, ManifestPath: manifest, Direct: true})
		}
	}
	return out
}

var (
	cargoSimpleDep  = regexp.MustCompile(`^([A-Za-z0-9_-]+)\s*=\s*"([^"]+)"`)
	cargoTableDep   = regexp.MustCompile(`^([A-Za-z0-9_-]+)\s*=\s*\{[^}]*version\s*=\s*"([^"]+)"`)
	cargoVersionKey = regexp.MustCompile(`^version\s*=\s*"([^"]+)"`)
)

func parseCargoToml(data []byte, manifest string) []Package {
	var out []Package
	inDeps := false
	subPkg := ""
	subVersion := ""
	flushSub := func() {
		if subPkg != "" {
			out = append(out, Package{Ecosystem: "cargo", Name: subPkg, Version: subVersion, ManifestPath: manifest, Direct: true})
			subPkg = ""
			subVersion = ""
		}
	}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flushSub()
			sec := strings.TrimSpace(line[1 : len(line)-1])
			inDeps = sec == "dependencies" || sec == "dev-dependencies" || sec == "build-dependencies"
			for _, prefix := range []string{"dependencies.", "dev-dependencies.", "build-dependencies."} {
				if rest, ok := strings.CutPrefix(sec, prefix); ok && rest != "" && !strings.Contains(rest, ".") {
					subPkg = strings.Trim(rest, `"'`)
					break
				}
			}
			continue
		}
		if subPkg != "" {
			if m := cargoVersionKey.FindStringSubmatch(line); m != nil {
				subVersion = m[1]
			}
			continue
		}
		if !inDeps {
			continue
		}
		if m := cargoSimpleDep.FindStringSubmatch(line); m != nil {
			out = append(out, Package{Ecosystem: "cargo", Name: m[1], Version: m[2], ManifestPath: manifest, Direct: true})
		} else if m := cargoTableDep.FindStringSubmatch(line); m != nil {
			out = append(out, Package{Ecosystem: "cargo", Name: m[1], Version: m[2], ManifestPath: manifest, Direct: true})
		}
	}
	flushSub()
	return out
}
