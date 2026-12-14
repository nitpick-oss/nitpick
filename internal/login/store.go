package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// Credentials are what one sign-in left on this machine. They are one value, kept in one
// place, so a sign-in is stored whole or not at all and cannot leave a notary token
// beside an insights token that belongs to another sign-in.
type Credentials struct {
	Server     string     `json:"server"`
	ApprovedBy string     `json:"approved_by"`
	Notary     string     `json:"notary,omitempty"`
	Insights   string     `json:"insights,omitempty"`
	Gateway    string     `json:"gateway,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	SavedAt    time.Time  `json:"saved_at"`
}

// Expired reports whether the sign-in has run out at now. One with no expiry never does.
func (c Credentials) Expired(now time.Time) bool {
	return c.ExpiresAt != nil && !now.Before(*c.ExpiresAt)
}

// CredentialsFrom keeps the tokens a finished sign-in made. The earliest expiry is the
// sign-in's, since the person is signed in only as long as every token works.
func CredentialsFrom(server string, r Result, now time.Time) Credentials {
	c := Credentials{Server: server, ApprovedBy: r.ApprovedBy, SavedAt: now.UTC()}
	for _, t := range r.Tokens {
		switch t.Component {
		case "notary":
			c.Notary = t.Secret
		case "insights":
			c.Insights = t.Secret
		case "gateway":
			c.Gateway = t.Secret
		}
		if t.ExpiresAt != nil && (c.ExpiresAt == nil || t.ExpiresAt.Before(*c.ExpiresAt)) {
			e := *t.ExpiresAt
			c.ExpiresAt = &e
		}
	}
	return c
}

// Keyring is the operating-system keystore, as much of it as this package uses.
// llm.Keystore is the real one.
type Keyring interface {
	Get(ctx context.Context, account string) (value string, found bool, err error)
	Set(account, value string) error
	Delete(account string) (existed bool, err error)
}

// Store keeps credentials in the keystore and, where there is none, in a file that only
// its owner may read.
type Store struct {
	keyring Keyring
	// file is the fallback's path; empty means there is nowhere to put one.
	file string
}

// NewStore returns a store. dir is where the fallback file goes, normally the directory
// the user-level configuration lives in.
func NewStore(k Keyring, dir string) *Store {
	s := &Store{keyring: k}
	if dir != "" {
		s.file = filepath.Join(dir, "credentials.json")
	}
	return s
}

// DefaultDir is the directory the fallback file lives in.
func DefaultDir() string { return config.UserConfigDir(nil) }

// Where says where a save put the credentials, for a person to be told.
type Where struct {
	Keyring bool
	File    string
}

// String says where, in words a person can read in a message.
func (w Where) String() string {
	switch {
	case w.Keyring && w.File != "":
		return "the system keystore and " + w.File
	case w.Keyring:
		return "the system keystore"
	default:
		return w.File
	}
}

func account(server string) string { return "server:" + server }

// Save keeps the credentials, in the keystore when it takes them and otherwise in the
// fallback file. It never keeps them in both: a copy left in the file after the keystore
// took the new ones would be a second place a stale token lives.
func (s *Store) Save(c Credentials) (Where, error) {
	if c.Server == "" {
		return Where{}, errors.New("credentials with no server cannot be kept")
	}
	data, err := json.Marshal(c)
	if err != nil {
		return Where{}, err
	}
	if err := s.keyring.Set(account(c.Server), string(data)); err == nil {
		if rerr := s.dropFile(c.Server); rerr != nil {
			return Where{Keyring: true}, rerr
		}
		return Where{Keyring: true}, nil
	}
	if s.file == "" {
		return Where{}, errors.New("there is no system keystore here and no directory for a credential file")
	}
	if err := s.writeFile(c); err != nil {
		return Where{}, err
	}
	return Where{File: s.file}, nil
}

// Load reads the credentials for a server. A keystore that cannot be reached is a miss
// and not an error, since the file may hold them; a file that other users can read is an
// error, since a token anyone can read is not worth using.
func (s *Store) Load(ctx context.Context, server string) (Credentials, bool, error) {
	c, _, ok, err := s.LoadWhere(ctx, server)
	return c, ok, err
}

// LoadWhere reads the credentials for a server like Load and reports whether
// they came from the system keystore or the fallback file.
func (s *Store) LoadWhere(ctx context.Context, server string) (Credentials, Where, bool, error) {
	if v, found, err := s.keyring.Get(ctx, account(server)); err == nil && found {
		var c Credentials
		if err := json.Unmarshal([]byte(v), &c); err != nil {
			return Credentials{}, Where{}, false, fmt.Errorf("the keystore entry for %s is not a sign-in; run nitpick logout and sign in again", server)
		}
		return c, Where{Keyring: true}, true, nil
	}
	all, err := s.readFile()
	if err != nil {
		return Credentials{}, Where{}, false, err
	}
	c, ok := all[server]
	if !ok {
		return Credentials{}, Where{}, false, nil
	}
	return c, Where{File: s.file}, true, nil
}

// Delete forgets the credentials for a server wherever they are, and says what it removed.
func (s *Store) Delete(server string) (Where, error) {
	var w Where
	existed, err := s.keyring.Delete(account(server))
	if err == nil && existed {
		w.Keyring = true
	}
	all, ferr := s.readFile()
	if ferr != nil {
		return w, ferr
	}
	if _, ok := all[server]; ok {
		if derr := s.dropFile(server); derr != nil {
			return w, derr
		}
		w.File = s.file
	}
	return w, nil
}

func (s *Store) readFile() (map[string]Credentials, error) {
	out := map[string]Credentials{}
	if s.file == "" {
		return out, nil
	}
	info, err := os.Stat(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.file, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read by other users (mode %v); run chmod 600 on it, or sign in again", s.file, info.Mode().Perm())
	}
	data, err := os.ReadFile(s.file)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.file, err)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("%s is not a credential file: %w", s.file, err)
	}
	return out, nil
}

func (s *Store) writeFile(c Credentials) error {
	all, err := s.readFile()
	if err != nil {
		return err
	}
	all[c.Server] = c
	return s.replaceFile(all)
}

func (s *Store) dropFile(server string) error {
	all, err := s.readFile()
	if err != nil {
		return err
	}
	if _, ok := all[server]; !ok {
		return nil
	}
	delete(all, server)
	if len(all) == 0 {
		if err := os.Remove(s.file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", s.file, err)
		}
		return nil
	}
	return s.replaceFile(all)
}

func (s *Store) replaceFile(all map[string]Credentials) error {
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.file), 0o700); err != nil {
		return fmt.Errorf("make %s: %w", filepath.Dir(s.file), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.file), ".credentials-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	// The mode is set before the secret is written, so there is no moment at which a
	// token sits in a file others can read.
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	if err := os.Rename(name, s.file); err != nil {
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	return nil
}
