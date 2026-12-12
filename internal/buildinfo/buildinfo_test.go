package buildinfo

import "testing"

func TestABuildThatWasNotStampedSaysSo(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "dev"
	if Read().Stamped {
		t.Errorf("a dev build reports itself as stamped")
	}
	Version = "3.7.0"
	got := Read()
	if !got.Stamped || got.Version != "3.7.0" {
		t.Errorf("a stamped build = %+v, want stamped at 3.7.0", got)
	}
}

func TestACommitTheLinkerSetIsKeptAndNotReplacedByTheVCSStamp(t *testing.T) {
	old := Commit
	t.Cleanup(func() { Commit = old })
	Commit = "abc123"
	if got := Read().Commit; got != "abc123" {
		t.Errorf("commit = %q, want the one the linker set", got)
	}
}
