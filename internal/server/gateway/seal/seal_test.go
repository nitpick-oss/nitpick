package seal

import (
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const secret = "sk-live-4f9a1c0e-THE-PROVIDER-KEY-0042"

func mustKey(t *testing.T) (Key, string) {
	t.Helper()
	text, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	k, err := ParseKey(text)
	if err != nil {
		t.Fatal(err)
	}
	return k, text
}

func mustSealer(t *testing.T, current Key, previous ...Key) *Sealer {
	t.Helper()
	s, err := New(current, previous...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestASealedValueOpensToTheSecretForTheSamePurpose(t *testing.T) {
	k, _ := mustKey(t)
	s := mustSealer(t, k)
	sealed, err := s.Seal("gateway.provider:7", []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Open("gateway.provider:7", sealed)
	if err != nil || string(got) != secret {
		t.Fatalf("Open = %q, %v, want the secret back", got, err)
	}
}

func TestASealedValueRevealsNeitherTheSecretNorTheKey(t *testing.T) {
	k, keyText := mustKey(t)
	sealed, err := mustSealer(t, k).Seal("p", []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	for name, leak := range map[string]string{
		"the secret":                 secret,
		"the secret, base64":         base64.StdEncoding.EncodeToString([]byte(secret)),
		"the secret, base64 url":     base64.RawURLEncoding.EncodeToString([]byte(secret)),
		"the master key":             keyText,
		"the master key, no padding": strings.TrimRight(keyText, "="),
	} {
		if strings.Contains(sealed, leak) {
			t.Errorf("the sealed value contains %s: %s", name, sealed)
		}
	}
	// The id is public, so it must not be the key or a prefix of it.
	if strings.Contains(keyText, k.ID()) || strings.Contains(base64.RawURLEncoding.EncodeToString([]byte(k.ID())), keyText[:8]) {
		t.Errorf("the key id %q is derived in a way that shows key material", k.ID())
	}
	if len(k.ID()) != 16 {
		t.Errorf("key id %q is not 16 hex characters", k.ID())
	}
}

func TestEverySealOfTheSameSecretIsDifferent(t *testing.T) {
	k, _ := mustKey(t)
	s := mustSealer(t, k)
	seen := map[string]bool{}
	nonces := map[string]bool{}
	for range 500 {
		sealed, err := s.Seal("p", []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		seen[sealed] = true
		nonces[strings.Split(sealed, ".")[2]] = true
	}
	if len(seen) != 500 || len(nonces) != 500 {
		t.Fatalf("500 seals gave %d distinct values and %d distinct nonces: a nonce was reused", len(seen), len(nonces))
	}
}

func TestAValueSealedForOnePurposeDoesNotOpenForAnother(t *testing.T) {
	k, _ := mustKey(t)
	s := mustSealer(t, k)
	sealed, _ := s.Seal("gateway.provider:1", []byte(secret))
	// A ciphertext copied from one provider's row to another's must not open there.
	if _, err := s.Open("gateway.provider:2", sealed); !errors.Is(err, ErrOpen) {
		t.Fatalf("Open for another purpose = %v, want ErrOpen", err)
	}
	if _, err := s.Open("", sealed); !errors.Is(err, ErrOpen) {
		t.Fatalf("Open with no purpose = %v, want ErrOpen", err)
	}
}

func TestAlteringAnyPartOfASealedValueIsRefused(t *testing.T) {
	k, _ := mustKey(t)
	s := mustSealer(t, k)
	sealed, _ := s.Seal("p", []byte(secret))
	parts := strings.Split(sealed, ".")

	flip := func(seg string) string {
		raw, err := base64.RawURLEncoding.DecodeString(seg)
		if err != nil {
			t.Fatal(err)
		}
		raw[len(raw)/2] ^= 0x01
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	cases := map[string]string{
		"a flipped ciphertext bit": strings.Join([]string{parts[0], parts[1], parts[2], flip(parts[3])}, "."),
		"a flipped nonce bit":      strings.Join([]string{parts[0], parts[1], flip(parts[2]), parts[3]}, "."),
		"a truncated ciphertext":   strings.Join([]string{parts[0], parts[1], parts[2], parts[3][:len(parts[3])-4]}, "."),
		"an appended segment":      sealed + ".extra",
		"a missing segment":        strings.Join(parts[:3], "."),
		"another version":          strings.Join([]string{"v2", parts[1], parts[2], parts[3]}, "."),
		"nothing":                  "",
		"plain text":               secret,
	}
	for name, bad := range cases {
		got, err := s.Open("p", bad)
		if err == nil {
			t.Errorf("%s was opened to %q", name, got)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error carries the secret: %v", name, err)
		}
	}
	if _, err := s.Open("p", cases["a flipped ciphertext bit"]); !errors.Is(err, ErrOpen) {
		t.Errorf("a tampered ciphertext = %v, want ErrOpen", err)
	}
	if _, err := s.Open("p", cases["plain text"]); !errors.Is(err, ErrFormat) {
		t.Errorf("plain text = %v, want ErrFormat", err)
	}
}

func TestAValueNamingAnUnknownKeyIsToldApartFromATamperedOne(t *testing.T) {
	a, _ := mustKey(t)
	b, _ := mustKey(t)
	sealed, _ := mustSealer(t, a).Seal("p", []byte(secret))

	_, err := mustSealer(t, b).Open("p", sealed)
	if !errors.Is(err, ErrUnknownKey) || !strings.Contains(err.Error(), a.ID()) {
		t.Fatalf("a sealer without the key = %v, want ErrUnknownKey naming %s", err, a.ID())
	}

	// A value that claims b's id but was sealed under a: the key is known and the value is wrong.
	parts := strings.Split(sealed, ".")
	parts[1] = b.ID()
	if _, err := mustSealer(t, b).Open("p", strings.Join(parts, ".")); !errors.Is(err, ErrOpen) {
		t.Fatalf("a value claiming the wrong key = %v, want ErrOpen", err)
	}
}

func TestRotatingTheMasterKeyKeepsEveryStoredValueReadable(t *testing.T) {
	oldKey, _ := mustKey(t)
	newKey, _ := mustKey(t)
	stored, _ := mustSealer(t, oldKey).Seal("gateway.provider:3", []byte(secret))

	both := mustSealer(t, newKey, oldKey)
	if need, err := both.NeedsRotation(stored); err != nil || !need {
		t.Fatalf("NeedsRotation under the old key = %v, %v, want true", need, err)
	}
	if got, err := both.Open("gateway.provider:3", stored); err != nil || string(got) != secret {
		t.Fatalf("a value under the previous key does not open: %q %v", got, err)
	}

	moved, err := both.Reseal("gateway.provider:3", stored)
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := KeyID(moved); id != newKey.ID() {
		t.Fatalf("the resealed value names key %s, want %s", id, newKey.ID())
	}
	// The old key is no longer needed to read it, and does not read it.
	if got, err := mustSealer(t, newKey).Open("gateway.provider:3", moved); err != nil || string(got) != secret {
		t.Fatalf("the new key alone does not open the resealed value: %q %v", got, err)
	}
	if _, err := mustSealer(t, oldKey).Open("gateway.provider:3", moved); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("the old key alone opened a resealed value: %v", err)
	}
	// Rotating a value that is already current changes nothing, so a repeated rotation is harmless.
	again, err := both.Reseal("gateway.provider:3", moved)
	if err != nil || again != moved {
		t.Fatalf("resealing a current value changed it: %v", err)
	}
}

func TestAResealForTheWrongPurposeFailsAndKeepsTheOldValue(t *testing.T) {
	oldKey, _ := mustKey(t)
	newKey, _ := mustKey(t)
	stored, _ := mustSealer(t, oldKey).Seal("gateway.provider:3", []byte(secret))
	if got, err := mustSealer(t, newKey, oldKey).Reseal("gateway.provider:4", stored); err == nil {
		t.Fatalf("resealed a value for a purpose it was not sealed for: %q", got)
	}
}

func TestASealerRefusesNoKeyAndTheSameKeyTwice(t *testing.T) {
	k, _ := mustKey(t)
	if _, err := New(Key{}); err == nil {
		t.Error("a sealer with no key was made")
	}
	if _, err := New(k, Key{}); err == nil {
		t.Error("an empty previous key was accepted")
	}
	if _, err := New(k, k); err == nil || !strings.Contains(err.Error(), k.ID()) {
		t.Errorf("the same key twice = %v, want an error naming %s", err, k.ID())
	}
	if _, err := mustSealer(t, k).Seal("p", nil); err == nil {
		t.Error("nothing was sealed without complaint")
	}
}

func TestAKeyIsReadFromBase64InEveryUsualForm(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i * 7)
	}
	want, err := NewKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"standard":        base64.StdEncoding.EncodeToString(raw),
		"unpadded":        base64.RawStdEncoding.EncodeToString(raw),
		"url safe":        base64.URLEncoding.EncodeToString(raw),
		"url safe, bare":  base64.RawURLEncoding.EncodeToString(raw),
		"a trailing line": base64.StdEncoding.EncodeToString(raw) + "\n",
		"padded by space": "  " + base64.StdEncoding.EncodeToString(raw) + " \r\n",
	} {
		got, err := ParseKey(text)
		if err != nil || got.ID() != want.ID() {
			t.Errorf("%s: %v, id %q, want %q", name, err, got.ID(), want.ID())
		}
	}
}

func TestAKeyOfTheWrongSizeOrShapeIsRefusedWithoutEchoingIt(t *testing.T) {
	for name, text := range map[string]string{
		"sixteen bytes": base64.StdEncoding.EncodeToString(make([]byte, 16)),
		"thirty-three":  base64.StdEncoding.EncodeToString(make([]byte, 33)),
		"empty":         "",
		"not base64":    "this is not a key at all, it has spaces and !",
		"hex":           strings.Repeat("ab", 32),
	} {
		_, err := ParseKey(text)
		if err == nil {
			t.Errorf("%s was accepted as a key", name)
			continue
		}
		if text != "" && strings.Contains(err.Error(), text) {
			t.Errorf("%s: the error repeats the key text: %v", name, err)
		}
		if !strings.Contains(err.Error(), "openssl rand -base64 32") {
			t.Errorf("%s: the error does not say how to make a key: %v", name, err)
		}
	}
	if _, err := NewKey(make([]byte, 31)); err == nil {
		t.Error("a 31-byte key was accepted")
	}
}

func TestGeneratedKeysAreRandomAndTheRightSize(t *testing.T) {
	a, ta := mustKey(t)
	b, tb := mustKey(t)
	if ta == tb || a.ID() == b.ID() {
		t.Fatal("two generated keys were the same")
	}
	raw, err := base64.StdEncoding.DecodeString(ta)
	if err != nil || len(raw) != 32 {
		t.Fatalf("a generated key decodes to %d bytes, %v, want 32", len(raw), err)
	}
}

func TestAKeyFileIsReadAndAnErrorNamesTheFileButNeverItsContents(t *testing.T) {
	dir := t.TempDir()
	text, _ := GenerateKey()
	good := filepath.Join(dir, "key")
	if err := os.WriteFile(good, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := ReadKeyFile(good)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := ParseKey(text); k.ID() != want.ID() {
		t.Errorf("the file's key id = %s, want %s", k.ID(), want.ID())
	}

	garbage := filepath.Join(dir, "garbage")
	_ = os.WriteFile(garbage, []byte("hunter2-not-a-key"), 0o600)
	huge := filepath.Join(dir, "huge")
	_ = os.WriteFile(huge, []byte(strings.Repeat("A", maxKeyFile+10)), 0o600)
	for name, path := range map[string]string{"garbage": garbage, "huge": huge, "missing": filepath.Join(dir, "nope"), "a directory": dir} {
		_, err := ReadKeyFile(path)
		if err == nil {
			t.Errorf("%s was read as a key", name)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), strings.Repeat("A", 20)) {
			t.Errorf("%s: the error carries the file's contents: %v", name, err)
		}
	}
	if _, err := ReadKeyFile(garbage); err == nil || !strings.Contains(err.Error(), garbage) {
		t.Errorf("a bad key file's error = %v, want it to name %s", err, garbage)
	}
}

func TestAKeyFileOtherAccountsCanReadIsReportedAndNotRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are not the permission model on Windows")
	}
	dir := t.TempDir()
	text, _ := GenerateKey()
	for mode, want := range map[os.FileMode]string{0o600: "", 0o400: "", 0o640: "group", 0o644: "every account"} {
		path := filepath.Join(dir, "key-"+mode.String())
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		got := KeyFileExposure(path)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("mode %s: exposure = %q, want %q", mode, got, want)
		}
		if got != "" && !strings.Contains(got, path) {
			t.Errorf("mode %s: the warning does not name the file: %q", mode, got)
		}
		// Reporting is all it does: the key still loads, so a group-readable mount can deploy.
		if _, err := ReadKeyFile(path); err != nil {
			t.Errorf("mode %s: a readable key file was refused: %v", mode, err)
		}
	}
	if KeyFileExposure(filepath.Join(dir, "missing")) != "" {
		t.Error("a file that is not there was reported as exposed")
	}
}

// AES takes 16, 24 and 32 bytes, so a short key is not refused by the cipher: only the
// size check keeps a 128-bit key from sealing under a name that says 256.
func TestOnlyAFullSizeKeyIsAcceptedEvenWhenTheCipherWouldTakeLess(t *testing.T) {
	for _, n := range []int{0, 16, 24, 31, 33, 64} {
		if _, err := NewKey(make([]byte, n)); err == nil {
			t.Errorf("a %d-byte key was accepted", n)
		}
	}
	if _, err := NewKey(make([]byte, 32)); err != nil {
		t.Errorf("a 32-byte key was refused: %v", err)
	}
}

type endless struct{ read int }

func (e *endless) Read(p []byte) (int, error) {
	if e.read > 1<<20 {
		return 0, errors.New("the reader was drained past any sensible limit")
	}
	for i := range p {
		p[i] = 'A'
	}
	e.read += len(p)
	return len(p), nil
}

func TestAKeySourceWithNoEndIsNotReadToExhaustion(t *testing.T) {
	src := &endless{}
	_, err := readKey(src, "a stream")
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("readKey = %v, want it to say the source is too large", err)
	}
	if src.read > maxKeyFile+4096 {
		t.Fatalf("read %d bytes of a source with no end, want about %d", src.read, maxKeyFile)
	}
	var _ io.Reader = src
}

func TestAMalformedSealedValueIsAFormatErrorAndNotATamperedOne(t *testing.T) {
	k, _ := mustKey(t)
	s := mustSealer(t, k)
	sealed, _ := s.Seal("p", []byte(secret))
	parts := strings.Split(sealed, ".")
	for name, bad := range map[string]string{
		"a ciphertext that is not base64": strings.Join([]string{parts[0], parts[1], parts[2], "!!not base64!!"}, "."),
		"a nonce that is not base64":      strings.Join([]string{parts[0], parts[1], "***", parts[3]}, "."),
		"a nonce of the wrong length":     strings.Join([]string{parts[0], parts[1], base64.RawURLEncoding.EncodeToString([]byte("short")), parts[3]}, "."),
	} {
		if _, err := s.Open("p", bad); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: Open = %v, want ErrFormat", name, err)
		}
	}
}

// Stored values name their key by id and are read by a later build of the server. If the
// id derivation, the layout of the authenticated data, or the encoding ever changes, every
// provider key already sealed becomes unreadable. These vectors were made once and are
// never regenerated: a change that breaks them is a migration, and must be written as one.
func TestAValueSealedByAnEarlierBuildStillOpens(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i*7 + 3)
	}
	k, err := NewKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	if k.ID() != "ba7f0cc87a0bfeef" {
		t.Fatalf("the key id derivation changed: got %s, want ba7f0cc87a0bfeef", k.ID())
	}
	const sealed = "v1.ba7f0cc87a0bfeef.oZ8mrzwxbgiyncc9.3rezPSXTwAxZJBsGrBGWI1JGq7c_A3XyFbtpY_p1kmt_dHBx0A"
	got, err := mustSealer(t, k).Open("gateway.provider:vector", sealed)
	if err != nil || string(got) != "sk-vector-secret-1234" {
		t.Fatalf("a stored value no longer opens: %q, %v", got, err)
	}
	if _, err := mustSealer(t, k).Open("gateway.provider:other", sealed); !errors.Is(err, ErrOpen) {
		t.Fatalf("the vector opened for another purpose: %v", err)
	}
}
