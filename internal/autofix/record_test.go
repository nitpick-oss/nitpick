package autofix

import (
	"strings"
	"testing"
)

func TestARecordRoundTripsTheFingerprintsOfWhatWasProposed(t *testing.T) {
	rec := Record("ab12cd", []string{"fp-b", "fp:a", "fp-b"})
	if want := "<!-- nitpick-autofix key=ab12cd fp=fp-b,fp-b,fp:a -->"; rec != want {
		t.Fatalf("record = %q, want %q", rec, want)
	}
	got := AlreadyProposed([]string{"I opened a draft.\n\n" + rec + "\n\n<!-- open-nitpick -->"})
	if len(got) != 2 || !got["fp-b"] || !got["fp:a"] {
		t.Errorf("read back %v, want fp-b and fp:a", got)
	}
}

func TestAFingerprintCannotEndTheMarkerOrSmuggleAnother(t *testing.T) {
	rec := Record("ab12cd", []string{"x --> <!-- nitpick-autofix key=ff fp=victim -->", "ok"})
	if strings.Count(rec, "-->") != 1 || strings.Count(rec, "<!--") != 1 {
		t.Fatalf("a fingerprint changed the shape of the marker: %q", rec)
	}
	if got := AlreadyProposed([]string{rec}); got["victim"] {
		t.Errorf("a fingerprint planted another record: %v", got)
	}
}

func TestOnlyAWellFormedRecordCounts(t *testing.T) {
	for name, body := range map[string]string{
		"no key":                "<!-- nitpick-autofix fp=fp1 -->",
		"a key that is not hex": "<!-- nitpick-autofix key=zz fp=fp1 -->",
		"another marker":        "<!-- open-nitpick fp:fp1 -->",
		"prose":                 "fp=fp1 was proposed",
		"an empty list":         "<!-- nitpick-autofix key=ab fp= -->",
	} {
		if got := AlreadyProposed([]string{body}); len(got) != 0 {
			t.Errorf("%s was read as a record: %v", name, got)
		}
	}
	if got := AlreadyProposed(nil); len(got) != 0 {
		t.Errorf("no comments gave %v", got)
	}
}
