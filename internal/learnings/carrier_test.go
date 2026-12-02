package learnings

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
)

const carrierRepo = "example/project"

func marker(t *testing.T, d Draft) string {
	t.Helper()
	m, err := EncodeDraft(d)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return m
}

// remark re-encodes a draft whose fields were changed after it was made, as a person editing the
// comment would, and leaves any hash it carried alone.
func remark(t *testing.T, d Draft, edit func(*Draft)) string {
	t.Helper()
	edit(&d)
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return "<!-- nitpick:learning:v1 " + base64.StdEncoding.EncodeToString(raw) + " -->"
}

func TestADraftSurvivesTheCommentRoundTripWithItsHash(t *testing.T) {
	d := draftFor(t, replyFacts())

	got, err := DecodeDraft("Draft below.\n"+marker(t, d)+"\nReply accept.", carrierRepo)

	if err != nil || got.Entry.Hash() != d.Entry.Hash() || got.Entry.ContentHash != d.Entry.ContentHash || got.Entry.Paths[0] != d.Entry.Paths[0] {
		t.Errorf("round trip = %+v, %v, want %+v", got.Entry, err, d.Entry)
	}
}

// Each edit is one a person with write access to the comment could make. Every one must be
// refused, and a refusal that came from the wrong rule would hide the edit that mattered, so the
// reason is asserted too.
func TestAnEditedMarkerIsRefusedForTheRuleItBreaks(t *testing.T) {
	d := draftFor(t, replyFacts())
	cases := []struct {
		name, reason string
		edit         func(*Draft)
	}{
		{"widened path", "hash", func(d *Draft) { d.Entry.Paths = []string{"**"} }},
		{"widened path with its hash recomputed", "exactly one file", func(d *Draft) {
			d.Entry.Paths = []string{"**"}
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"a second class", "class", func(d *Draft) {
			d.Entry.Classes = []config.Class{config.ClassCorrectness, config.ClassSecurity}
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"a second language", "language", func(d *Draft) {
			d.Entry.Languages = []string{"go", "python"}
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"a source hash one character short", "source hash", func(d *Draft) { d.SourceExcerptHash = d.SourceExcerptHash[:63] }},
		{"a source hash that is valid hex and too long", "source hash", func(d *Draft) { d.SourceExcerptHash = strings.Repeat("a", 66) }},
		{"a source hash that is not hex", "source hash", func(d *Draft) { d.SourceExcerptHash = strings.Repeat("g", 64) }},
		{"two paths", "exactly one file", func(d *Draft) {
			d.Entry.Paths = []string{"a.go", "b.go"}
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"an approver", "no approver", func(d *Draft) {
			d.Entry.ApprovedBy = "github:mallory"
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"security class", "class", func(d *Draft) {
			d.Entry.Classes = []config.Class{config.ClassSecurity}
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"alias of a security class", "class", func(d *Draft) {
			d.Entry.Classes = []config.Class{"injection"}
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"suppressing classification", "classification", func(d *Draft) {
			d.Entry.Classification = "accepted_risk"
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"another repository", "another repository", func(d *Draft) {
			d.Entry.Repository = "other/project"
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"an id of the editor's choosing", "id", func(d *Draft) {
			d.Entry.ID = "mine"
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"language that the path does not have", "language", func(d *Draft) {
			d.Entry.Languages = []string{"any"}
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"a synonym of an ordinary class", "class", func(d *Draft) {
			d.Entry.Classes = []config.Class{"bug"}
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"a source that is not an https citation", "HTTPS", func(d *Draft) {
			d.Entry.SourceURL = "http://example.test/x"
			d.Entry.ContentHash = d.Entry.Hash()
		}},
		{"not a draft", "not a draft", func(d *Draft) { d.Kind = "entry" }},
		{"malformed source hash", "source hash", func(d *Draft) { d.SourceExcerptHash = "zz" }},
		{"emptied body", "no text", func(d *Draft) {
			d.Entry.Body = " "
			d.Entry.ContentHash = d.Entry.Hash()
		}},
	}
	for _, c := range cases {
		_, err := DecodeDraft(remark(t, d, c.edit), carrierRepo)
		if err == nil || !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s: err = %v, want one naming %q", c.name, err, c.reason)
		}
	}
}

func TestACommentWithNoMarkerOrMoreThanOneIsRefused(t *testing.T) {
	m := marker(t, draftFor(t, replyFacts()))
	for name, body := range map[string]string{
		"none":           "accept",
		"two":            m + "\n" + m,
		"a broken one":   m + "\n<!-- nitpick:learning:v1 !!! -->",
		"an unversioned": strings.Replace(m, "v1", "v2", 1),
	} {
		if _, err := DecodeDraft(body, carrierRepo); err == nil {
			t.Errorf("%s: a comment that is not exactly one marker was accepted", name)
		}
	}
}

func TestAFieldTheDraftDoesNotDefineIsRefused(t *testing.T) {
	var fields map[string]any
	raw, _ := json.Marshal(draftFor(t, replyFacts()))
	_ = json.Unmarshal(raw, &fields)
	fields["extra"] = "smuggled"
	raw, _ = json.Marshal(fields)

	_, err := DecodeDraft("<!-- nitpick:learning:v1 "+base64.StdEncoding.EncodeToString(raw)+" -->", carrierRepo)

	if err == nil || !strings.Contains(err.Error(), "not a draft") {
		t.Errorf("err = %v, want the unknown field refused", err)
	}
}

func TestAMarkerThatIsNotJSONOfADraftIsRefused(t *testing.T) {
	enc := func(s string) string {
		return "<!-- nitpick:learning:v1 " + base64.StdEncoding.EncodeToString([]byte(s)) + " -->"
	}
	d := draftFor(t, replyFacts())
	one, _ := json.Marshal(d)
	for name, body := range map[string]string{
		"not json":         enc("nope"),
		"an unknown field": enc(`{"kind":"draft","entry":{},"source_excerpt_hash":"","extra":1}`),
		"two documents":    enc(string(one) + string(one)),
		"not base64":       "<!-- nitpick:learning:v1 a -->",
	} {
		if _, err := DecodeDraft(body, carrierRepo); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestAnOversizeMarkerIsRefusedBeforeItIsDecoded(t *testing.T) {
	big := "<!-- nitpick:learning:v1 " + strings.Repeat("A", maxCarrierBytes+4) + " -->"

	_, err := DecodeDraft(big, carrierRepo)

	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("err = %v, want the size refusal", err)
	}
}

func TestADraftTooLargeToCarryIsNotEncoded(t *testing.T) {
	d := draftFor(t, replyFacts())
	d.Entry.Body = strings.Repeat("x", maxCarrierBytes)

	if _, err := EncodeDraft(d); err == nil {
		t.Errorf("a draft over the carrier cap was encoded")
	}
}
