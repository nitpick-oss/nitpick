// Package observability sets up trace export to an Investigation server: it
// finds the key, keeps it, and writes the user-level configuration that points
// at it. `nitpick observability` and, later, `nitpick login` both call Enable.
package observability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// Keyring is the operating-system keystore as much as this package uses.
// llm.Keystore is the real one.
type Keyring interface {
	Get(ctx context.Context, account string) (value string, found bool, err error)
	Set(account, value string) error
	Delete(account string) (existed bool, err error)
}

// Source says which of the three places a key came from.
type Source string

// The places a key can come from, in the order they are tried.
const (
	SourceEnv      Source = "env"
	SourceFile     Source = "file"
	SourceKeystore Source = "keystore"
	SourceNone     Source = "none"
)

// ErrNoKey means no source supplied a key. The error that wraps it names the
// sources tried and why each failed, never a key.
var ErrNoKey = errors.New("no Investigation key found")

const keyFileName = "investigation-keys.json"
const maxKeyBytes = 4096

// Keys keeps the key for each Investigation server in the keystore, and where
// there is none in a file only its owner may read. It is a separate entry kind
// from login's Credentials so a sign-in and a trace key cannot replace each
// other.
type Keys struct {
	ring Keyring
	file string
}

// NewKeys returns a store. dir is where the fallback file goes, normally the
// directory the user-level configuration lives in; empty means no fallback.
func NewKeys(ring Keyring, dir string) *Keys {
	k := &Keys{ring: ring}
	if dir != "" {
		k.file = filepath.Join(dir, keyFileName)
	}
	return k
}

// Save keeps the key in the keystore when it takes it and otherwise in the
// fallback file, never both, and says where it went.
func (k *Keys) Save(serverURL, key string) (string, error) {
	if strings.TrimSpace(key) == "" {
		return "", errors.New("the key is empty")
	}
	account := config.InvestigationAccount(serverURL)
	if k.ring != nil && k.ring.Set(account, key) == nil {
		if err := k.dropFile(serverURL); err != nil {
			return "", err
		}
		return "the system keystore", nil
	}
	if k.file == "" {
		return "", errors.New("there is no system keystore here and no directory for a key file")
	}
	all, err := k.readFile()
	if err != nil {
		return "", err
	}
	all[serverURL] = key
	if err := k.replaceFile(all); err != nil {
		return "", err
	}
	return k.file, nil
}

// Load reads the key for a server. A keystore that cannot be reached is a
// miss, since the file may hold the key.
func (k *Keys) Load(ctx context.Context, serverURL string) (key, where string, found bool, err error) {
	if k.ring != nil {
		if v, ok, rerr := k.ring.Get(ctx, config.InvestigationAccount(serverURL)); rerr == nil && ok && v != "" {
			return v, "the system keystore", true, nil
		}
	}
	all, err := k.readFile()
	if err != nil {
		return "", "", false, err
	}
	if v := all[serverURL]; v != "" {
		return v, k.file, true, nil
	}
	return "", "", false, nil
}

// Delete forgets the key wherever it is and says whether it removed one.
func (k *Keys) Delete(serverURL string) (bool, error) {
	removed := false
	if k.ring != nil {
		if existed, err := k.ring.Delete(config.InvestigationAccount(serverURL)); err == nil && existed {
			removed = true
		}
	}
	all, err := k.readFile()
	if err != nil {
		return removed, err
	}
	if _, ok := all[serverURL]; ok {
		if err := k.dropFile(serverURL); err != nil {
			return removed, err
		}
		removed = true
	}
	return removed, nil
}

func (k *Keys) readFile() (map[string]string, error) {
	out := map[string]string{}
	if k.file == "" {
		return out, nil
	}
	info, err := os.Stat(k.file)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", k.file, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read by other users (mode %v); run chmod 600 on it", k.file, info.Mode().Perm())
	}
	data, err := os.ReadFile(k.file)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", k.file, err)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("%s is not a key file", k.file)
	}
	return out, nil
}

func (k *Keys) dropFile(serverURL string) error {
	all, err := k.readFile()
	if err != nil {
		return err
	}
	if _, ok := all[serverURL]; !ok {
		return nil
	}
	delete(all, serverURL)
	if len(all) == 0 {
		if err := os.Remove(k.file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", k.file, err)
		}
		return nil
	}
	return k.replaceFile(all)
}

func (k *Keys) replaceFile(all map[string]string) error {
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(k.file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".investigation-key-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", k.file, err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	// Mode first, so the key is never in a file others can read.
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", k.file, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", k.file, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", k.file, err)
	}
	if err := os.Rename(name, k.file); err != nil {
		return fmt.Errorf("write %s: %w", k.file, err)
	}
	return nil
}

// Resolution is a found key and where it came from.
type Resolution struct {
	Key    string
	Source Source
	// Detail names the variable, path or store, never the key.
	Detail string
}

// ResolveKey finds the key for cfg: key_env, then key_file, then the keystore
// entry for cfg.URL. A source that fails is recorded and the next is tried, so
// the error, when none works, says what each source did.
func ResolveKey(ctx context.Context, cfg config.InvestigationExport, getenv func(string) string, keys *Keys) (Resolution, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	var tried []string
	if cfg.KeyEnv != "" {
		if v := strings.TrimSpace(getenv(cfg.KeyEnv)); v != "" {
			return Resolution{Key: v, Source: SourceEnv, Detail: cfg.KeyEnv}, nil
		}
		tried = append(tried, fmt.Sprintf("key_env %s (not set or empty)", cfg.KeyEnv))
	}
	if cfg.KeyFile != "" {
		v, err := readKeyFile(cfg.KeyFile)
		if err == nil {
			return Resolution{Key: v, Source: SourceFile, Detail: cfg.KeyFile}, nil
		}
		tried = append(tried, fmt.Sprintf("key_file %s (%v)", cfg.KeyFile, err))
	}
	if keys != nil {
		v, where, ok, err := keys.Load(ctx, cfg.URL)
		switch {
		case err != nil:
			tried = append(tried, fmt.Sprintf("keystore (%v)", err))
		case ok:
			return Resolution{Key: v, Source: SourceKeystore, Detail: where}, nil
		default:
			tried = append(tried, "keystore (no entry for this url)")
		}
	} else {
		tried = append(tried, "keystore (unavailable)")
	}
	return Resolution{Source: SourceNone}, fmt.Errorf("%w; tried %s", ErrNoKey, strings.Join(tried, ", "))
}

// readKeyFile reads a key from a file. Its errors describe the file and never
// quote its contents.
func readKeyFile(path string) (string, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", errors.New("does not exist")
	case err != nil:
		return "", errors.New("cannot be read")
	case !info.Mode().IsRegular():
		return "", errors.New("is not a regular file")
	case runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0:
		return "", fmt.Errorf("can be read by other users (mode %v); run chmod 600 on it", info.Mode().Perm())
	case info.Size() > maxKeyBytes:
		return "", errors.New("is too large to be a key")
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return "", errors.New("cannot be read")
	}
	v := strings.TrimSpace(string(data))
	if v == "" {
		return "", errors.New("is empty")
	}
	return v, nil
}
