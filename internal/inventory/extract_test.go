package inventory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractDirParsesGoNpmPythonAndCargoManifestsAndSkipsVendor(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/app\n\nrequire (\n\tgithub.com/acme/sdk v1.2.3\n\tgolang.org/x/sys v0.10.0 // indirect\n)\n")
	write("web/package.json", `{"dependencies":{"react":"^19.0.0"},"devDependencies":{"vitest":"^3.0.0"}}`)
	write("py/requirements.txt", "# comment\nrequests==2.32.0\n-r base.txt\ngit+https://github.com/org/repo.git#egg=foo\n./localpkg\nmylib @ https://example.com/mylib-1.0.whl\n")
	write("rust/Cargo.toml", "[package]\nname=\"demo\"\n[dependencies]\nserde = \"1.0\"\ntokio = { version = \"1.40\", features = [\"full\"] }\n[dependencies.clap]\nversion = \"4.5\"\nfeatures = [\"derive\"]\n")
	write("node_modules/ignored/package.json", `{"dependencies":{"should-not-appear":"1.0.0"}}`)

	pkgs, err := ExtractDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]Package{}
	for _, p := range pkgs {
		byKey[p.Ecosystem+":"+p.Name] = p
	}
	if p, ok := byKey["go:github.com/acme/sdk"]; !ok || !p.Direct || p.Version != "v1.2.3" {
		t.Errorf("go direct dep = %+v (ok=%v)", p, ok)
	}
	if p, ok := byKey["go:golang.org/x/sys"]; !ok || p.Direct {
		t.Errorf("go indirect dep = %+v (ok=%v)", p, ok)
	}
	if p, ok := byKey["npm:react"]; !ok || p.Version != "^19.0.0" {
		t.Errorf("npm dep = %+v (ok=%v)", p, ok)
	}
	if p, ok := byKey["pypi:requests"]; !ok || p.Version != "==2.32.0" {
		t.Errorf("pypi dep = %+v (ok=%v)", p, ok)
	}
	if p, ok := byKey["pypi:mylib"]; !ok || p.Version != "https://example.com/mylib-1.0.whl" {
		t.Errorf("pypi direct ref = %+v (ok=%v)", p, ok)
	}
	for _, phantom := range []string{"pypi:git", "pypi:localpkg", "pypi:."} {
		if _, found := byKey[phantom]; found {
			t.Errorf("unexpected phantom requirement %s", phantom)
		}
	}
	if p, ok := byKey["cargo:tokio"]; !ok || p.Version != "1.40" {
		t.Errorf("cargo dep = %+v (ok=%v)", p, ok)
	}
	if p, ok := byKey["cargo:clap"]; !ok || p.Version != "4.5" {
		t.Errorf("cargo table dep = %+v (ok=%v)", p, ok)
	}
	if _, leaked := byKey["npm:should-not-appear"]; leaked {
		t.Error("node_modules manifest was not skipped")
	}
	if _, err := ExtractDir(filepath.Join(dir, "does-not-exist")); err == nil {
		t.Error("ExtractDir on missing root returned nil error")
	}
}

func TestExtractDirSkipsLinkedManifests(t *testing.T) {
	root := t.TempDir()
	fixture := filepath.Join(t.TempDir(), "package.json")
	if err := os.WriteFile(fixture, []byte(`{"dependencies":{"linked-fixture":"1.0.0"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fixture, filepath.Join(root, "package.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "requirements.txt"), []byte("local-fixture==1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pkgs, err := ExtractDir(root)
	if err != nil || len(pkgs) != 1 || pkgs[0].Name != "local-fixture" {
		t.Fatalf("ExtractDir = %v, %v; want only the regular manifest's package", pkgs, err)
	}
}

func TestExtractDirEnforcesManifestSize(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "package.json")
	prefix := `{"dependencies":{"fixture":"1.0.0"}}`
	atLimit := prefix + strings.Repeat(" ", maxManifestBytes-len(prefix))
	for _, tc := range []struct {
		name, content string
		count         int
	}{
		{"at limit", atLimit, 1},
		{"over limit", atLimit + " ", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			pkgs, err := ExtractDir(root)
			if err != nil || len(pkgs) != tc.count {
				t.Fatalf("ExtractDir = %v, %v; want %d packages", pkgs, err, tc.count)
			}
		})
	}
}
