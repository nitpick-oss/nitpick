package inventory

import (
	"os"
	"path/filepath"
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
