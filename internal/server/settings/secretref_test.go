package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestASecretReferenceNamesAFileOrAnEnvironmentVariable(t *testing.T) {
	for in, ok := range map[string]bool{
		"file:/etc/nitpick/oidc-secret": true,
		"env:NITPICK_OIDC_SECRET":       true,
		"env:_X1":                       true,
		"":                              false,
		"file:":                         false,
		"file:relative/path":            false,
		"file:/etc/../etc/secret":       false,
		"env:":                          false,
		"env:lower":                     false,
		"env:HAS SPACE":                 false,
		"env:1LEADING":                  false,
		"vault:secret/x":                false,
		"s3cr3t-pasted-by-mistake":      false,
	} {
		_, err := ParseSecretRef(in)
		if (err == nil) != ok {
			t.Errorf("ParseSecretRef(%q) error = %v, want ok=%v", in, err, ok)
		}
	}
}

// A person may paste the secret itself into a field that wants a reference. The
// refusal reaches a log and a web page, so it must not carry what was pasted.
func TestARefusedSecretReferenceDoesNotRepeatWhatWasGiven(t *testing.T) {
	const pasted = "hunter2-the-real-client-secret"
	for _, in := range []string{pasted, "file:" + pasted, "env:" + pasted, "file:/a/../" + pasted} {
		_, err := ParseSecretRef(in)
		if err == nil {
			t.Fatalf("%q was accepted", in)
		}
		if strings.Contains(err.Error(), pasted) {
			t.Errorf("the error for %q repeats the secret: %v", in, err)
		}
	}
}

// A reference is followed each time it is read, so rotating the file or the
// variable takes effect without a restart or a change in the database.
func TestReadingASecretReferenceFollowsTheFileAndTheEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := mustRef(t, "file:"+path)
	if got, err := file.Read(); err != nil || got != "first" {
		t.Fatalf("Read = %q, %v; want the file's content without its trailing newline", got, err)
	}
	if err := os.WriteFile(path, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := file.Read(); got != "second" {
		t.Errorf("after the file changed, Read = %q", got)
	}

	t.Setenv("NITPICK_TEST_SECRET", "from-env")
	if got, err := mustRef(t, "env:NITPICK_TEST_SECRET").Read(); err != nil || got != "from-env" {
		t.Errorf("Read of an environment reference = %q, %v", got, err)
	}
}

// Nothing to read, and an empty secret, are failures. An empty client secret
// would otherwise be sent to the identity provider as if it were set.
func TestAnEmptyOrMissingSecretIsAnErrorAndNotAnEmptySecret(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	blank := filepath.Join(dir, "blank")
	for path, body := range map[string]string{empty: "", blank: " \n\t\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, ref := range map[string]string{
		"a missing file":        "file:" + filepath.Join(dir, "absent"),
		"an empty file":         "file:" + empty,
		"a blank file":          "file:" + blank,
		"an unset variable":     "env:NITPICK_TEST_UNSET_VARIABLE",
		"a directory, not file": "file:" + dir,
	} {
		got, err := mustRef(t, ref).Read()
		if err == nil || got != "" {
			t.Errorf("%s: Read = %q, %v; want an error and no secret", name, got, err)
		}
	}
	t.Setenv("NITPICK_TEST_EMPTY_VARIABLE", "")
	if got, err := mustRef(t, "env:NITPICK_TEST_EMPTY_VARIABLE").Read(); err == nil || got != "" {
		t.Errorf("an empty variable: Read = %q, %v; want an error", got, err)
	}
}

func mustRef(t *testing.T, s string) SecretRef {
	t.Helper()
	r, err := ParseSecretRef(s)
	if err != nil {
		t.Fatalf("ParseSecretRef(%q): %v", s, err)
	}
	return r
}
