package login

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// memKeyring is a keystore in memory. fail makes every write fail, as a machine with no
// keystore does.
type memKeyring struct {
	m        map[string]string
	failSet  bool
	failGet  bool
	setCalls int
}

func newMem() *memKeyring { return &memKeyring{m: map[string]string{}} }

func (k *memKeyring) Get(_ context.Context, a string) (string, bool, error) {
	if k.failGet {
		return "", false, errors.New("keystore locked")
	}
	v, ok := k.m[a]
	return v, ok, nil
}
func (k *memKeyring) Set(a, v string) error {
	k.setCalls++
	if k.failSet {
		return errors.New("no keystore")
	}
	k.m[a] = v
	return nil
}
func (k *memKeyring) Delete(a string) (bool, error) {
	_, ok := k.m[a]
	delete(k.m, a)
	return ok, nil
}

var bg = context.Background()

func mustSave(t *testing.T, s *Store, c Credentials) {
	t.Helper()
	if _, err := s.Save(c); err != nil {
		t.Fatalf("Save(%s): %v", c.Server, err)
	}
}

func creds(server string) Credentials {
	exp := time.Now().Add(24 * time.Hour).UTC()
	return Credentials{Server: server, ApprovedBy: "password:ana", Notary: "npt_n", Insights: "npt_i", ExpiresAt: &exp, SavedAt: time.Now().UTC()}
}

func TestCredentialsGoToTheKeystoreAndNotToADiskFileWhenTheKeystoreWorks(t *testing.T) {
	dir, k := t.TempDir(), newMem()
	s := NewStore(k, dir)
	w, err := s.Save(creds("https://np.example.com"))
	if err != nil || !w.Keyring || w.File != "" {
		t.Fatalf("Save = %+v, %v", w, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "credentials.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a credential file was written although the keystore took them: %v", err)
	}
	got, where, ok, err := s.LoadWhere(bg, "https://np.example.com")
	if err != nil || !ok || !where.Keyring || where.File != "" || got.Notary != "npt_n" || got.Insights != "npt_i" || got.ApprovedBy != "password:ana" {
		t.Fatalf("LoadWhere = %+v %+v %v %v", got, where, ok, err)
	}
	if _, ok, _ := s.Load(bg, "https://other.example.com"); ok {
		t.Error("credentials for one server were returned for another")
	}
}

func TestWithNoKeystoreTheyGoToAFileOnlyTheOwnerCanRead(t *testing.T) {
	dir, k := t.TempDir(), newMem()
	k.failSet = true
	s := NewStore(k, dir)
	w, err := s.Save(creds("https://np.example.com"))
	if err != nil || w.Keyring || w.File != filepath.Join(dir, "credentials.json") {
		t.Fatalf("Save = %+v, %v", w, err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(w.File); info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v, want 0600", info.Mode().Perm())
		}
	}
	got, where, ok, err := s.LoadWhere(bg, "https://np.example.com")
	if err != nil || !ok || where.Keyring || where.File != w.File || got.Insights != "npt_i" {
		t.Fatalf("LoadWhere = %+v %+v %v %v", got, where, ok, err)
	}
}

func TestAFileOtherUsersCanReadIsRefusedAndNamed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are not the permission model on Windows")
	}
	dir, k := t.TempDir(), newMem()
	k.failSet = true
	s := NewStore(k, dir)
	if _, err := s.Save(creds("https://np.example.com")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "credentials.json")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	_, ok, err := s.Load(bg, "https://np.example.com")
	if err == nil || ok || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("Load = %v %v, want a refusal that names the file and the fix", ok, err)
	}
	// And saving does not quietly write through a file it would then have to trust.
	if _, err := s.Save(creds("https://other.example.com")); err == nil {
		t.Error("a save went through a file others can read")
	}
}

func TestSavingToTheKeystoreRemovesAStaleCopyInTheFile(t *testing.T) {
	dir, k := t.TempDir(), newMem()
	s := NewStore(k, dir)
	k.failSet = true
	if _, err := s.Save(creds("https://np.example.com")); err != nil {
		t.Fatal(err)
	}
	k.failSet = false
	fresh := creds("https://np.example.com")
	fresh.Notary = "npt_NEW"
	if w, err := s.Save(fresh); err != nil || !w.Keyring {
		t.Fatalf("Save = %+v %v", w, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "credentials.json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the old file copy was left beside the new keystore entry")
	}
	if got, _, _ := s.Load(bg, "https://np.example.com"); got.Notary != "npt_NEW" {
		t.Errorf("Load = %+v, want the new credentials", got)
	}
}

func TestAKeystoreThatCannotBeReadFallsBackToTheFileInsteadOfFailing(t *testing.T) {
	dir, k := t.TempDir(), newMem()
	k.failSet = true
	s := NewStore(k, dir)
	if _, err := s.Save(creds("https://np.example.com")); err != nil {
		t.Fatal(err)
	}
	k.failGet = true
	if got, ok, err := s.Load(bg, "https://np.example.com"); err != nil || !ok || got.Notary != "npt_n" {
		t.Fatalf("Load with a locked keystore = %+v %v %v", got, ok, err)
	}
}

func TestDeleteRemovesTheCredentialsEverywhereAndSaysWhere(t *testing.T) {
	dir, k := t.TempDir(), newMem()
	s := NewStore(k, dir)
	mustSave(t, s, creds("https://one.example.com"))
	k.failSet = true
	mustSave(t, s, creds("https://two.example.com"))
	k.failSet = false
	// The first went to the keystore and the second, while it failed, to the file.
	if w, err := s.Delete("https://one.example.com"); err != nil || !w.Keyring || w.File != "" {
		t.Fatalf("Delete one = %+v %v", w, err)
	}
	if w, err := s.Delete("https://two.example.com"); err != nil || w.Keyring || w.File == "" {
		t.Fatalf("Delete two = %+v %v", w, err)
	}
	for _, server := range []string{"https://one.example.com", "https://two.example.com"} {
		if _, ok, _ := s.Load(bg, server); ok {
			t.Errorf("%s is still signed in after Delete", server)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "credentials.json")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the file was left behind empty")
	}
	if w, err := s.Delete("https://never.example.com"); err != nil || w.Keyring || w.File != "" {
		t.Errorf("deleting what was never kept = %+v %v, want nothing removed", w, err)
	}
}

func TestDeletingOneServerLeavesAnotherInTheSameFile(t *testing.T) {
	dir, k := t.TempDir(), newMem()
	k.failSet = true
	s := NewStore(k, dir)
	mustSave(t, s, creds("https://one.example.com"))
	mustSave(t, s, creds("https://two.example.com"))
	if _, err := s.Delete("https://one.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Load(bg, "https://two.example.com"); !ok {
		t.Error("deleting one server signed the other out")
	}
}

func TestACredentialFromASignInKeepsTheEarliestExpiryAndBothTokens(t *testing.T) {
	early, late := time.Now().Add(time.Hour).UTC(), time.Now().Add(48*time.Hour).UTC()
	c := CredentialsFrom("https://np.example.com", Result{ApprovedBy: "password:ana", Tokens: []Token{
		{Component: "insights", Secret: "npt_i", ExpiresAt: &late},
		{Component: "notary", Secret: "npt_n", ExpiresAt: &early},
		{Component: "scim", Secret: "npt_ignored"},
	}}, time.Now())
	if c.Notary != "npt_n" || c.Insights != "npt_i" || c.ExpiresAt == nil || !c.ExpiresAt.Equal(early) {
		t.Fatalf("credentials = %+v", c)
	}
	if strings.Contains(c.Notary+c.Insights, "ignored") {
		t.Error("a token for a component this client does not use was kept")
	}
	if c.Expired(time.Now()) || !c.Expired(early.Add(time.Second)) {
		t.Error("Expired disagrees with the earliest token")
	}
	none := Credentials{}
	if none.Expired(time.Now().Add(1000 * time.Hour)) {
		t.Error("credentials with no expiry reported as expired")
	}
}

func TestACorruptKeystoreEntryTellsThePersonHowToRecover(t *testing.T) {
	k := newMem()
	k.m["server:https://np.example.com"] = "not json"
	_, _, err := NewStore(k, t.TempDir()).Load(bg, "https://np.example.com")
	if err == nil || !strings.Contains(err.Error(), "nitpick logout") {
		t.Fatalf("err = %v, want it to name the recovery", err)
	}
}
