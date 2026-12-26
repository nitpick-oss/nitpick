package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/redact"
	"github.com/zalando/go-keyring"
)

// Where a model credential comes from, and in which order.
//
// A key in an environment variable is a key in the process table, in every
// child process, and in whatever CI writes its environment to. The operating
// system already has somewhere better, so the keystore is consulted without
// being asked: with nothing configured at all, a key stored under the default
// name below is found and used. That is the point of it. A resolution that
// needed a config key to switch on would leave the environment as the default
// path forever.
//
// Order is explicit sources before implicit ones:
//
//  1. credential_command, a program whose output is the key
//  2. api_key_keyring, a named secret in the operating system's keystore
//  3. api_key_env, a named environment variable
//  4. the keystore under the default name, service "open-nitpick", account
//     equal to the provider, falling back to the owner-only credential file
//     in the user configuration directory when no keystore is reachable
//  5. nothing, leaving the SDK to read its own conventional variable
//
// The first three are what the operator wrote down for this model, so they
// come first and a failure in any of them is reported rather than skipped
// past. The fourth is a convenience, so a miss falls through in silence.

// KeyringService is the keystore service every default lookup uses.
const KeyringService = "open-nitpick"

// credentialTimeout bounds credential_command. A secret manager that prompts
// for a fingerprint takes seconds; one that hangs would otherwise hang the
// review before it had read a line of the diff.
const credentialTimeout = 2 * time.Minute

// keyringGet is the keystore read, replaced in tests.
var keyringGet = keyring.Get

// resolveCredential returns the credential for a model spec.
//
// ok is false when nothing supplied one and the SDK should resolve its own.
// An error means a source the operator NAMED could not be read, which is
// reported rather than fallen through: an operator who wrote down where their
// key lives has said they do not want the environment consulted instead.
func resolveCredential(ctx context.Context, spec config.ModelSpec, getenv func(string) string) (string, bool, error) {
	if getenv == nil {
		getenv = os.Getenv
	}

	if len(spec.CredentialCommand) > 0 {
		if strings.TrimSpace(spec.CredentialCommand[0]) == "" {
			return "", false, errors.New("credential_command names no program")
		}
		key, err := runCredentialCommand(ctx, spec.CredentialCommand)
		if err != nil {
			return "", false, err
		}
		return key, true, nil
	}

	if spec.APIKeyKeyring != "" {
		// The same rule the validator applies, restated rather than assumed.
		// A spec that reached here without going through Validate would
		// otherwise be looked up under an account the operator did not write.
		service, account, ok := strings.Cut(spec.APIKeyKeyring, "/")
		if !ok || strings.TrimSpace(service) == "" || strings.TrimSpace(account) == "" ||
			strings.Contains(account, "/") {
			return "", false, fmt.Errorf("api_key_keyring %q is not \"service/account\"", spec.APIKeyKeyring)
		}
		key, err := keystoreLookup(ctx, service, account)
		if err != nil {
			return "", false, fmt.Errorf("read %s from the keystore: %w", spec.APIKeyKeyring, err)
		}
		if key == "" {
			return "", false, fmt.Errorf("the keystore entry %s is empty", spec.APIKeyKeyring)
		}
		return key, true, nil
	}

	if spec.APIKeyEnv != "" {
		if key := strings.TrimSpace(getenv(spec.APIKeyEnv)); key != "" {
			return key, true, nil
		}
		return "", false, fmt.Errorf("%s is empty", spec.APIKeyEnv)
	}

	// The default lookup. Every failure here is a miss, including a Linux
	// session with no D-Bus and a machine with no keystore at all, because
	// nobody asked for this one and the environment is still to be tried.
	if provider := strings.TrimSpace(spec.Provider); provider != "" {
		if key, ok := defaultKeystoreLookup(ctx, provider); ok {
			return key, true, nil
		}
	}

	// Nothing here supplied one, which is not a failure: the SDK still has its
	// own conventional variable to read, and that is the path every
	// configuration took before this file existed.
	return "", false, nil
}

// keystoreTimeout bounds keystore operations.
//
// go-keyring's Secret Service call has no timeout of its own, so a locked
// keyring can sit on a D-Bus unlock prompt indefinitely. A lookup runs on
// every build, including for an operator who configured an environment
// variable and never wanted the keystore consulted, and a write must fail
// promptly so callers can fall back to the owner-only file instead of hanging.
var keystoreTimeout = 5 * time.Second

// keystoreLookup reads one entry, giving up when the keystore does not answer.
//
// The bound applies to a named entry as much as to the default one. A locked
// keyring waits on a D-Bus unlock prompt with no timeout of its own, and a
// review that hangs before its first request is the same outcome whether the
// operator named the entry or not. What differs is what the caller does with
// the failure, so this reports it and lets them decide.
func keystoreLookup(ctx context.Context, service, account string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := keystoreTimeout
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type answer struct {
		key string
		err error
	}
	// Buffered, and never read after the timeout, so the goroutine this leaves
	// behind on a hung keyring can finish and exit rather than block forever.
	done := make(chan answer, 1)
	go func() {
		key, err := keyringGet(service, account)
		done <- answer{key, err}
	}()

	select {
	case got := <-done:
		if got.err != nil {
			return "", got.err
		}
		return strings.TrimSpace(got.key), nil
	case <-ctx.Done():
		return "", fmt.Errorf("the keystore did not answer within %s", timeout)
	}
}

// keystoreSet writes one entry, giving up when the keystore does not answer.
func keystoreSet(ctx context.Context, service, account, value string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := keystoreTimeout
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- keyringSet(service, account, value)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("the keystore did not answer within %s", timeout)
	}
}

// keystoreDelete removes one entry, giving up when the keystore does not answer.
func keystoreDelete(ctx context.Context, service, account string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := keystoreTimeout
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- keyringDelete(service, account)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("the keystore did not answer within %s", timeout)
	}
}

// defaultKeystoreLookup reads the default entry from the OS keystore, falling
// back to the owner-only credential file when the keystore has no entry or
// cannot be reached.
//
// Every failure is a miss: no keystore, no session bus, a locked keyring, an
// unreadable or world-readable file, or one that did not answer in time. The
// environment is still to be tried, and this lookup was not asked for.
func defaultKeystoreLookup(ctx context.Context, provider string) (string, bool) {
	if key, err := keystoreLookup(ctx, KeyringService, provider); err == nil && key != "" {
		return key, true
	}
	all, err := readProviderCredFile()
	if err != nil {
		return "", false
	}
	key := strings.TrimSpace(all[provider])
	return key, key != ""
}

// runCredentialCommand runs the command and takes its output as the key.
//
// No shell. The command is argv, so nothing in a config file is interpreted as
// a program by a shell that expands it. Standard error is captured for the
// error message and never for the key: a secret manager that prints a prompt
// or a warning there would otherwise become part of the credential.
func runCredentialCommand(ctx context.Context, argv []string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, credentialTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr strings.Builder
	// A credential is one line. Bounding both pipes means a command that
	// streams, whether by fault or because it was pointed at the wrong thing,
	// is cut off rather than buffered into the heap until the timeout fires.
	cmd.Stdout = &limitedWriter{w: &stdout, left: maxCredentialBytes}
	cmd.Stderr = &limitedWriter{w: &stderr, left: maxCredentialBytes}

	err := cmd.Run()
	out := []byte(stdout.String())
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("credential_command %s: %w: %s", argv[0], err, oneLine(redact.Secrets(msg)))
		}
		return "", fmt.Errorf("credential_command %s: %w", argv[0], err)
	}

	// The trailing newline every well-behaved command prints is not part of
	// the secret, and a bearer token with one in it fails as a puzzling 401.
	key := strings.TrimSpace(string(out))
	if key == "" {
		return "", fmt.Errorf("credential_command %s printed nothing", argv[0])
	}
	return key, nil
}

// maxCredentialBytes bounds what is kept from a credential command's output.
// A bearer token is a few hundred bytes; this leaves room for a long one and
// for a multi-line error on the other pipe.
const maxCredentialBytes = 64 << 10

// limitedWriter keeps the first left bytes and discards the rest, reporting
// success either way so the command is not killed by a broken pipe for
// printing more than was wanted.
type limitedWriter struct {
	w    *strings.Builder
	left int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.left > 0 {
		keep := p
		if len(keep) > l.left {
			keep = keep[:l.left]
		}
		if _, err := l.w.Write(keep); err != nil {
			return 0, err
		}
		l.left -= len(keep)
	}
	return len(p), nil
}

// oneLine flattens a message for a single-line error.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// keyringSet, keyringDelete and providerCredFile are replaced in tests.
var (
	keyringSet       = keyring.Set
	keyringDelete    = keyring.Delete
	providerCredFile = defaultProviderCredFile
)

const systemKeystoreLabel = "the system keystore"

func defaultProviderCredFile() string {
	dir := config.UserConfigDir(nil)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "provider-credentials.json")
}

// StoreCredential puts a provider's key in the operating system's keystore
// under the default name, falling back to an owner-only file in the user
// configuration directory when no keystore is reachable.
//
// It exists so that storing a key needs no second tool and still works on
// headless machines without a running keyring daemon.
func StoreCredential(provider, key string) error {
	_, err := StoreCredentialWhere(provider, key)
	return err
}

// StoreCredentialWhere stores a provider's key like StoreCredential and says
// where it was written ("the system keystore" or the fallback file path). It
// never keeps the same provider in both places: a successful keystore write
// removes any stale copy from the fallback file.
func StoreCredentialWhere(provider, key string) (string, error) {
	provider, key = strings.TrimSpace(provider), strings.TrimSpace(key)
	if provider == "" {
		return "", errors.New("a provider is required")
	}
	if key == "" {
		return "", errors.New("the credential is empty")
	}
	kerr := keystoreSet(context.Background(), KeyringService, provider, key)
	if kerr == nil {
		if _, _, err := dropProviderCredFile(provider); err != nil {
			return systemKeystoreLabel, err
		}
		return systemKeystoreLabel, nil
	}
	path, ferr := writeProviderCredFile(provider, key)
	if ferr != nil {
		return "", fmt.Errorf("store the %s credential: %w (fallback file: %w)", provider, kerr, ferr)
	}
	return path, nil
}

// DeleteCredential removes a provider's stored key from the keystore and any
// fallback file. Removing one that is not stored in either place is reported
// rather than swallowed, since the reason to run this is to be sure a key is gone.
func DeleteCredential(provider string) error {
	_, err := DeleteCredentialWhere(provider)
	return err
}

// DeleteCredentialWhere removes a provider's stored key like DeleteCredential
// and says where it was removed from.
func DeleteCredentialWhere(provider string) (string, error) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return "", errors.New("a provider is required")
	}
	var removedKeyring bool
	var keyringErr error
	switch err := keystoreDelete(context.Background(), KeyringService, provider); {
	case err == nil:
		removedKeyring = true
	case errors.Is(err, keyring.ErrNotFound):
	default:
		keyringErr = err
	}

	removedFile, path, fileErr := dropProviderCredFile(provider)
	if fileErr != nil {
		return "", fileErr
	}

	switch {
	case removedKeyring && removedFile:
		return systemKeystoreLabel + " and " + path, nil
	case removedKeyring:
		return systemKeystoreLabel, nil
	case removedFile:
		return path, nil
	case keyringErr != nil:
		return "", fmt.Errorf("remove the %s credential: %w", provider, keyringErr)
	default:
		return "", fmt.Errorf("remove the %s credential: %w", provider, keyring.ErrNotFound)
	}
}

// HasCredential reports whether a provider has a key stored under the default
// name in the keystore or fallback file. It never returns the key: the question
// a person asks of a list is which providers are configured, and answering it
// with the secret puts that secret on a terminal and in a scrollback buffer.
func HasCredential(provider string) bool {
	key, ok := defaultKeystoreLookup(context.Background(), strings.TrimSpace(provider))
	return ok && strings.TrimSpace(key) != ""
}

// CredentialWhere reports where a provider's stored credential lives without
// returning the secret itself.
func CredentialWhere(provider string) (string, bool) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return "", false
	}
	if key, err := keystoreLookup(context.Background(), KeyringService, provider); err == nil && key != "" {
		return systemKeystoreLabel, true
	}
	all, err := readProviderCredFile()
	if err != nil {
		return "", false
	}
	if strings.TrimSpace(all[provider]) != "" {
		return providerCredFile(), true
	}
	return "", false
}

func readProviderCredFile() (map[string]string, error) {
	out := map[string]string{}
	path := providerCredFile()
	if path == "" {
		return out, nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read by other users (mode %v); run chmod 600 on it", path, info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("%s is not a credential file: %w", path, err)
	}
	return out, nil
}

func writeProviderCredFile(provider, key string) (string, error) {
	path := providerCredFile()
	if path == "" {
		return "", errors.New("no directory is available for a credential file")
	}
	all, err := readProviderCredFile()
	if err != nil {
		return "", err
	}
	all[provider] = key
	if err := replaceProviderCredFile(path, all); err != nil {
		return "", err
	}
	return path, nil
}

func dropProviderCredFile(provider string) (bool, string, error) {
	path := providerCredFile()
	if path == "" {
		return false, "", nil
	}
	all, err := readProviderCredFile()
	if err != nil {
		return false, path, err
	}
	if _, ok := all[provider]; !ok {
		return false, path, nil
	}
	delete(all, provider)
	if len(all) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, path, fmt.Errorf("remove %s: %w", path, err)
		}
		return true, path, nil
	}
	if err := replaceProviderCredFile(path, all); err != nil {
		return false, path, err
	}
	return true, path, nil
}

func replaceProviderCredFile(path string, all map[string]string) error {
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".provider-credentials-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	// Mode is set before the secret is written so no token sits in a
	// group- or world-readable file.
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// Keystore keeps arbitrary secrets in the same operating-system keystore as the provider
// keys, under accounts that are not provider names (a provider name has no colon, so the
// two cannot collide). Every operation is bounded: a locked keyring that waits on an
// unlock prompt must not stall the command that asked.
type Keystore struct{}

// Get reads a secret. A secret that is not there is found=false and no error.
func (Keystore) Get(ctx context.Context, account string) (value string, found bool, err error) {
	v, err := keystoreLookup(ctx, KeyringService, account)
	switch {
	case errors.Is(err, keyring.ErrNotFound):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read %s from the keystore: %w", account, err)
	}
	return v, v != "", nil
}

// Set stores a secret, replacing any under the account.
func (Keystore) Set(account, value string) error {
	if strings.TrimSpace(account) == "" || value == "" {
		return errors.New("an account and a value are required")
	}
	if err := keystoreSet(context.Background(), KeyringService, account, value); err != nil {
		return fmt.Errorf("store %s in the keystore: %w", account, err)
	}
	return nil
}

// Delete removes a secret and says whether there was one.
func (Keystore) Delete(account string) (existed bool, err error) {
	switch err := keystoreDelete(context.Background(), KeyringService, account); {
	case errors.Is(err, keyring.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("remove %s from the keystore: %w", account, err)
	}
	return true, nil
}
