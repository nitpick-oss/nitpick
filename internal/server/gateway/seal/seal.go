// Package seal keeps a secret in the database in a form a database dump does not
// reveal. The gateway uses it for the provider API keys an administrator enters in
// the hub: the key is sealed under a master key the operator supplies in a file, and
// opened only in memory, for the length of one upstream request.
//
// What this protects, and what it does not. A copy of the database alone (a backup,
// a replica, a stolen disk) holds ciphertext and reveals no key. The database plus
// the master key reveals every key, and so does the running server, which holds
// both. It is encryption at rest with the key kept apart, not a vault: an attacker
// who runs code in the server process has everything the server has.
//
// A sealed value is a string, "v1.<key id>.<nonce>.<ciphertext>", so it fits one
// text column. The cipher is AES-256-GCM with a fresh random 96-bit nonce per
// value. Random nonces are safe here because a deployment seals a handful of
// provider keys over its life, nowhere near the 2^32 values at which a collision
// becomes a concern. Each value is bound to a purpose, which is authenticated but
// not stored: a ciphertext copied from one provider's row to another's does not open.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

const (
	keyLen     = 32
	version    = "v1"
	maxKeyFile = 4 << 10
	// idDomain keeps a key's id from being a value that means anything else.
	idDomain = "nitpick-gateway-key-id\x00"
)

// Errors a caller can tell apart. None of them carries a secret, a key, or any part
// of either.
var (
	// ErrOpen means the value was altered, was sealed under a different key of the
	// same id, or was sealed for another purpose. It is one error on purpose: which
	// of those it was is not something a caller should be able to learn.
	ErrOpen = errors.New("the sealed value could not be opened")
	// ErrUnknownKey means the value names a key this Sealer was not given. The key
	// id is not secret and the message carries it, so an operator can find the file.
	ErrUnknownKey = errors.New("the sealed value names a key that is not configured")
	// ErrFormat is kept apart from ErrOpen so a value that was never sealed (a key stored in
	// plain text by mistake, a column cut short) is not mistaken for one that was attacked.
	ErrFormat = errors.New("not a sealed value")
)

// Key is one master key. It holds the cipher and an id, and not the key bytes.
type Key struct {
	id   string
	aead cipher.AEAD
}

// ID names the key without revealing it, so a stored value can say which key sealed it.
func (k Key) ID() string { return k.id }

// NewKey makes a key from exactly 32 bytes.
func NewKey(raw []byte) (Key, error) {
	if len(raw) != keyLen {
		return Key{}, fmt.Errorf("a master key is %d bytes, and this one is %d", keyLen, len(raw))
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return Key{}, fmt.Errorf("build the cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return Key{}, fmt.Errorf("build the cipher: %w", err)
	}
	sum := sha256.Sum256(append([]byte(idDomain), raw...))
	return Key{id: hex.EncodeToString(sum[:8]), aead: aead}, nil
}

var errKeyText = errors.New("the master key must be 32 random bytes, base64 encoded; make one with: openssl rand -base64 32")

// ParseKey reads a key written as base64, with or without padding and in either
// alphabet, and with surrounding whitespace such as a trailing newline. The error
// never echoes the text it was given.
func ParseKey(text string) (Key, error) {
	text = strings.TrimSpace(text)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if raw, err := enc.DecodeString(text); err == nil {
			if len(raw) != keyLen {
				return Key{}, errKeyText
			}
			return NewKey(raw)
		}
	}
	return Key{}, errKeyText
}

// GenerateKey returns a new random master key as text ParseKey reads.
func GenerateKey() (string, error) {
	raw := make([]byte, keyLen)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// ReadKeyFile reads a master key from a file. The file is read through a limit, so a
// path that names something huge is not read whole, and an error names the path and
// never the contents.
func ReadKeyFile(path string) (Key, error) {
	f, err := os.Open(path)
	if err != nil {
		return Key{}, fmt.Errorf("open the master key file: %w", err)
	}
	defer func() { _ = f.Close() }()
	return readKey(f, path)
}

// readKey reads a key from r, taking no more than maxKeyFile+1 bytes of it. The extra
// byte is how a file that is too large is told from one that is exactly the limit, and
// the limit is why a path that names a stream with no end is not read to exhaustion.
func readKey(r io.Reader, name string) (Key, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxKeyFile+1))
	if err != nil {
		return Key{}, fmt.Errorf("read the master key file %s: %w", name, err)
	}
	if len(data) > maxKeyFile {
		return Key{}, fmt.Errorf("%s is larger than %d bytes, so it is not a master key", name, maxKeyFile)
	}
	k, err := ParseKey(string(data))
	if err != nil {
		return Key{}, fmt.Errorf("%s: %w", name, err)
	}
	return k, nil
}

// KeyFileExposure says when a key file can be read by accounts other than its owner,
// and is empty when it cannot, or when the platform has no such mode. It reports and
// does not refuse: a Kubernetes secret mount is group-readable by default, and a
// server that would not start there is a server nobody could deploy. The caller logs it.
func KeyFileExposure(path string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if mode := info.Mode().Perm(); mode&0o007 != 0 {
		return fmt.Sprintf("the master key file %s is readable by every account on this machine (mode %s)", path, mode)
	} else if mode&0o070 != 0 {
		return fmt.Sprintf("the master key file %s is readable by its group (mode %s)", path, mode)
	}
	return ""
}

// Sealer seals under one current key and opens under the current key or any earlier
// one, so a key can be replaced without a moment at which stored values cannot be read.
type Sealer struct {
	current Key
	byID    map[string]Key
}

// New returns a Sealer that seals under current and opens under current and previous.
func New(current Key, previous ...Key) (*Sealer, error) {
	if current.aead == nil {
		return nil, errors.New("a sealer needs a current key")
	}
	s := &Sealer{current: current, byID: map[string]Key{current.id: current}}
	for _, k := range previous {
		if k.aead == nil {
			return nil, errors.New("a previous key is empty")
		}
		if _, dup := s.byID[k.id]; dup {
			// The same key listed twice is a mistake that would otherwise look like a rotation.
			return nil, fmt.Errorf("key %s is listed more than once", k.id)
		}
		s.byID[k.id] = k
	}
	return s, nil
}

// Knows reports whether a key id is one this Sealer can open. A value sealed under a key it does
// not know cannot be opened, and a server that finds one at start-up should say so then.
func (s *Sealer) Knows(id string) bool {
	_, ok := s.byID[id]
	return ok
}

// CurrentID is the id of the key new values are sealed under.
func (s *Sealer) CurrentID() string { return s.current.id }

func authenticated(id, purpose string) []byte {
	return []byte(version + "\x00" + id + "\x00" + purpose)
}

func encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// Seal seals plaintext for a purpose, such as "gateway.provider:7". Opening needs the
// same purpose. An empty plaintext is refused: a key that is not there is not worth sealing.
func (s *Sealer) Seal(purpose string, plaintext []byte) (string, error) {
	if len(plaintext) == 0 {
		return "", errors.New("there is nothing to seal")
	}
	nonce := make([]byte, s.current.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	ct := s.current.aead.Seal(nil, nonce, plaintext, authenticated(s.current.id, purpose))
	return strings.Join([]string{version, s.current.id, encode(nonce), encode(ct)}, "."), nil
}

func split(sealed string) (id string, rest []string, err error) {
	parts := strings.Split(sealed, ".")
	if len(parts) != 4 || parts[0] != version {
		return "", nil, ErrFormat
	}
	return parts[1], parts[2:], nil
}

// KeyID reports which key sealed a value, without opening it.
func KeyID(sealed string) (string, error) {
	id, _, err := split(sealed)
	return id, err
}

// Open returns the plaintext of a value sealed for the same purpose.
func (s *Sealer) Open(purpose, sealed string) ([]byte, error) {
	id, rest, err := split(sealed)
	if err != nil {
		return nil, err
	}
	key, ok := s.byID[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownKey, id)
	}
	nonce, err1 := base64.RawURLEncoding.DecodeString(rest[0])
	ct, err2 := base64.RawURLEncoding.DecodeString(rest[1])
	if err1 != nil || err2 != nil || len(nonce) != key.aead.NonceSize() {
		return nil, ErrFormat
	}
	plain, err := key.aead.Open(nil, nonce, ct, authenticated(id, purpose))
	if err != nil {
		return nil, ErrOpen
	}
	return plain, nil
}

// NeedsRotation reports whether a value was sealed under a key other than the current one.
func (s *Sealer) NeedsRotation(sealed string) (bool, error) {
	id, _, err := split(sealed)
	if err != nil {
		return false, err
	}
	return id != s.current.id, nil
}

// Reseal opens a value and seals it again under the current key. A value already under
// the current key is returned as it is, so rotating twice changes nothing.
func (s *Sealer) Reseal(purpose, sealed string) (string, error) {
	if need, err := s.NeedsRotation(sealed); err != nil || !need {
		return sealed, err
	}
	plain, err := s.Open(purpose, sealed)
	if err != nil {
		return "", err
	}
	return s.Seal(purpose, plain)
}
