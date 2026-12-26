package installscript

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPublishedDocsUseOnlyTheCanonicalInstallURL(t *testing.T) {
	root := repoRoot(t)
	links := regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*:)?//[^/\s<>"'` + "`" + `()]+/[^\s<>"'` + "`" + `()]*install\.(?:sh|ps1)\b`)
	for _, scope := range []string{"README.md", "docs", "editors", "website/src"} {
		count := 0
		err := filepath.WalkDir(filepath.Join(root, scope), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || (scope != "website/src" && filepath.Ext(path) != ".md") {
				return nil
			}
			for _, link := range links.FindAllString(string(readFile(t, path)), -1) {
				count++
				if link != "https://nitpick-oss.github.io/nitpick/install.sh" && link != "https://nitpick-oss.github.io/nitpick/install.ps1" {
					t.Errorf("%s references noncanonical installer %s", path, link)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			t.Errorf("no install URLs checked in %s", scope)
		}
	}
}

func TestInstallerUsesSafeCleanupAndUniqueStaging(t *testing.T) {
	sh := readRepoFile(t, "website/install.sh")
	for _, want := range []string{`trap 'rm -rf -- "$tmp"' EXIT HUP INT TERM`, `mktemp "$dir/.nitpick.XXXXXX"`} {
		if !strings.Contains(sh, want) {
			t.Errorf("install.sh lacks %s", want)
		}
	}
	ps := readRepoFile(t, "website/install.ps1")
	if !strings.Contains(ps, `[guid]::NewGuid().ToString("N")`) || strings.Contains(ps, "$PID") {
		t.Error("PowerShell installer must stage under a fresh GUID")
	}
}

func TestInstallerCurlRequiresHTTPSAndModernTLS(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "curl-args")
	res := run(t, opts{
		version: testVersion,
		tools:   append(append([]string(nil), baseTools...), checksumTool(t)),
		fake: map[string]string{"curl": `printf '%s\n' "$@" > "$CURL_ARGS"
exit 1
`},
		extraEnv: []string{"CURL_ARGS=" + argsFile},
	})
	if res.code == 0 || !strings.Contains(res.stderr, "could not download") {
		t.Fatalf("expected download failure, got exit %d: %s", res.code, res.out())
	}
	args := string(readFile(t, argsFile))
	for _, want := range []string{"--proto\n=https\n", "--tlsv1.2\n", "https://github.com/"} {
		if !strings.Contains(args, want) {
			t.Errorf("HTTPS fetch lacks %q in %q", want, args)
		}
	}
}
