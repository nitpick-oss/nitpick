package learnings

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/config"
)

func replyFacts() ReplyFacts {
	return ReplyFacts{Repository: "example/project", Path: "internal/http/handler.go", Class: config.ClassCorrectness,
		SourceURL: "https://example.test/project/pull/1#discussion_r2", SourceRevision: "abc123", EvidenceDate: "2026-12-02",
		ReplyID: 2, Classification: "convention", Text: "Handlers here pass the request context on purpose."}
}

func identity(text string) string { return text }

// hostileModel answers as a model steered by the thread would: a scope as wide as the loader
// allows, a class of its choosing and an id of its own.
type hostileModel struct{ calls int }

func (h *hostileModel) generate(context.Context, string) (Entry, error) {
	h.calls++
	return Entry{ID: "mine", Title: "Handlers pass the context", Body: "A handler passes the request context on.",
		Paths: []string{"**"}, Languages: []string{"any"}, Classes: []config.Class{config.ClassStyle, config.ClassSecurity}}, nil
}

func draftFor(t *testing.T, f ReplyFacts) Draft {
	t.Helper()
	m := &hostileModel{}
	d, err := DraftFromReply(t.Context(), f, true, identity, m.generate)
	if err != nil {
		t.Fatalf("draft: %v", err)
	}
	return d
}

func acceptedFor(t *testing.T, f ReplyFacts) Entry {
	t.Helper()
	d := draftFor(t, f)
	e, err := Accept(t.Context(), d, d.Entry.Hash(), func(context.Context, string) (string, error) { return "github:alice", nil })
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	return e
}

func TestAReplyDraftIsScopedToTheFindingsOwnFileLanguageAndClassWhateverTheModelReturned(t *testing.T) {
	got := draftFor(t, replyFacts()).Entry

	if len(got.Paths) != 1 || got.Paths[0] != "internal/http/handler.go" {
		t.Errorf("paths = %v, want only the finding's own file: the model's ** was kept", got.Paths)
	}
	if len(got.Languages) != 1 || got.Languages[0] != "go" {
		t.Errorf("languages = %v, want go from the path", got.Languages)
	}
	if len(got.Classes) != 1 || got.Classes[0] != config.ClassCorrectness {
		t.Errorf("classes = %v, want only the finding's class: the model's choice was kept", got.Classes)
	}
	if !strings.HasPrefix(got.ID, "reply-") || got.ID == "mine" {
		t.Errorf("id = %q, want one assigned from the reply and not the model's", got.ID)
	}
}

func TestAPathWithNoKnownLanguageIsScopedToAnyAndStillToItsOneFile(t *testing.T) {
	f := replyFacts()
	f.Path = "docs/notes.txt"

	got := draftFor(t, f).Entry

	if got.Languages[0] != "any" || len(got.Paths) != 1 || got.Paths[0] != "docs/notes.txt" {
		t.Errorf("languages %v paths %v, want any over the one file", got.Languages, got.Paths)
	}
}

func TestAReplyMayOnlyCarryAClassificationThatDoesNotSayStopReporting(t *testing.T) {
	for _, bad := range []string{"accepted_risk", "fixed", "no_longer_relevant", "", "Convention", "convention "} {
		m := &hostileModel{}
		f := replyFacts()
		f.Classification = bad

		if _, err := DraftFromReply(t.Context(), f, true, identity, m.generate); err == nil {
			t.Errorf("classification %q was drafted", bad)
		}
		if m.calls != 0 {
			t.Errorf("classification %q: the model was called, so credit was spent on a draft that could not stand", bad)
		}
	}
	for _, ok := range ReplyClassifications {
		f := replyFacts()
		f.Classification = ok
		if got := draftFor(t, f).Entry.Classification; got != ok {
			t.Errorf("classification %q came back as %q", ok, got)
		}
	}
}

func TestFeedbackOnASecurityOrDataLossFindingIsNeverLearnedAndNoModelIsCalled(t *testing.T) {
	for _, class := range []config.Class{config.ClassSecurity, config.ClassDataLoss} {
		for _, classification := range ReplyClassifications {
			m := &hostileModel{}
			f := replyFacts()
			f.Class, f.Classification = class, classification

			if _, err := DraftFromReply(t.Context(), f, true, identity, m.generate); err == nil {
				t.Errorf("%s feedback classified %s was drafted", class, classification)
			}
			if m.calls != 0 {
				t.Errorf("%s: the model was called", class)
			}
		}
	}
}

// Normalize maps these to security, so a check on the class as typed lets them through to the
// model, which is paid for a draft that can only be refused afterwards.
func TestAClassThatCannotScopeAReferenceOrIsAnAliasOfASensitiveOneIsRefusedBeforeTheModel(t *testing.T) {
	for _, class := range []config.Class{config.ClassUnknown, "", "made-up", "vulnerability", "injection", "auth", "authz", "Security", " security", "bug", "race", "test", "naming"} {
		m := &hostileModel{}
		f := replyFacts()
		f.Class = class

		if _, err := DraftFromReply(t.Context(), f, true, identity, m.generate); err == nil {
			t.Errorf("class %q was drafted", class)
		}
		if m.calls != 0 {
			t.Errorf("class %q: the model was called", class)
		}
	}
}

// A glob metacharacter turns the scope into a pattern that matches other files. Escaping one is
// refused by the loader, so such a path is refused here and not widened.
func TestAPathThatIsAPatternOrNotOneFileIsRefusedAndNotWidened(t *testing.T) {
	for _, bad := range []string{"a/*.go", "a/b?.go", "a/[bc].go", "a/{b,c}.go", "a/!b.go", "../a.go", "/a.go", "a//b.go", "a/./b.go", "a\\b.go", "", "a/..", strings.Repeat("a/", 200) + "b.go"} {
		m := &hostileModel{}
		f := replyFacts()
		f.Path = bad

		if _, err := DraftFromReply(t.Context(), f, true, identity, m.generate); err == nil {
			t.Errorf("path %q was drafted", bad)
		}
		if m.calls != 0 {
			t.Errorf("path %q: the model was called", bad)
		}
	}
}

func TestTheSameReplyDraftsTheSameIdAndADifferentReplyDoesNot(t *testing.T) {
	a, b := draftFor(t, replyFacts()).Entry.ID, draftFor(t, replyFacts()).Entry.ID
	other := replyFacts()
	other.ReplyID = 3

	if a != b {
		t.Errorf("one reply drafted two ids, %s and %s, so it could be added twice", a, b)
	}
	if c := draftFor(t, other).Entry.ID; c == a {
		t.Errorf("two replies share the id %s", a)
	}
}

func TestADraftFromABotWithoutConsentOrWithoutAReplyIdentityDraftsNothing(t *testing.T) {
	for name, change := range map[string]func(*ReplyFacts){
		"a bot":                    func(f *ReplyFacts) { f.BotGenerated = true },
		"no reply id":              func(f *ReplyFacts) { f.ReplyID = 0 },
		"an empty reply":           func(f *ReplyFacts) { f.Text = "  " },
		"a reply over its bound":   func(f *ReplyFacts) { f.Text = strings.Repeat("x", maxReplyRationaleBytes+1) },
		"a source that is not tls": func(f *ReplyFacts) { f.SourceURL = "http://example.test/x" },
	} {
		f := replyFacts()
		change(&f)
		if _, err := DraftFromReply(t.Context(), f, true, identity, (&hostileModel{}).generate); err == nil {
			t.Errorf("%s was drafted", name)
		}
	}
	if _, err := DraftFromReply(t.Context(), replyFacts(), false, identity, (&hostileModel{}).generate); err == nil {
		t.Error("a draft was made without consent")
	}
}

func TestADraftedBodyOverItsBoundIsRefused(t *testing.T) {
	long := func(context.Context, string) (Entry, error) {
		return Entry{Title: "t", Body: strings.Repeat("b", maxReplyBodyBytes+1)}, nil
	}

	if _, err := DraftFromReply(t.Context(), replyFacts(), true, identity, long); err == nil {
		t.Error("a body over the bound was drafted")
	}
}

func TestAReplyIsRedactedBeforeTheModelSeesItAndTheDraftCarriesNoSecret(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "ghp_SECRET", "[redacted]") }
	f := replyFacts()
	f.Text = "Use ghp_SECRET here, it is the convention."
	var seen string
	d, err := DraftFromReply(t.Context(), f, true, redact, func(_ context.Context, text string) (Entry, error) {
		seen = text
		return Entry{Title: "t", Body: "Handlers pass the request context on ghp_SECRET."}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(seen, "ghp_SECRET") {
		t.Errorf("the model was shown the secret: %q", seen)
	}
	raw := fmt.Sprintf("%+v", d)
	if strings.Contains(raw, "ghp_SECRET") {
		t.Errorf("the draft carries the secret: %s", raw)
	}
}

func TestAnEntryDraftedFromAReplyHasNoApproverUntilSomeoneAcceptsIt(t *testing.T) {
	d := draftFor(t, replyFacts())

	if d.Entry.ApprovedBy != "" {
		t.Errorf("approved_by = %q on a draft", d.Entry.ApprovedBy)
	}
	if _, _, err := Load(t.Context(), "example/project", "base", func(context.Context, string, string) ([]byte, error) {
		return manifestBytes(t, d.Entry), nil
	}); err == nil {
		t.Error("a draft was loaded as an accepted entry")
	}
}

func TestAddReturnsANewManifestWithTheEntryInIdOrderAndLeavesTheOldOneAlone(t *testing.T) {
	first, second := replyFacts(), replyFacts()
	second.ReplyID = 3
	have, err := Manifest{Version: 1}.Add(acceptedFor(t, first), "example/project")
	if err != nil {
		t.Fatal(err)
	}

	got, err := have.Add(acceptedFor(t, second), "example/project")

	if err != nil || len(got.Entries) != 2 || len(have.Entries) != 1 {
		t.Fatalf("err %v, new %d old %d entries, want 2 and 1", err, len(got.Entries), len(have.Entries))
	}
	if got.Entries[0].ID > got.Entries[1].ID {
		t.Errorf("entries are not in id order: %s then %s", got.Entries[0].ID, got.Entries[1].ID)
	}
}

// Entries are added in descending id order, so a result that is in id order was sorted and did
// not merely come out that way.
func TestAddKeepsTheEntriesInIdOrderWhateverOrderTheyWereAddedIn(t *testing.T) {
	var entries []Entry
	for i := range 6 {
		f := replyFacts()
		f.ReplyID = int64(i + 2)
		entries = append(entries, acceptedFor(t, f))
	}
	slices.SortFunc(entries, func(a, b Entry) int { return -strings.Compare(a.ID, b.ID) })
	m := Manifest{Version: 1}
	for _, e := range entries {
		var err error
		if m, err = m.Add(e, "example/project"); err != nil {
			t.Fatal(err)
		}
	}

	if !slices.IsSortedFunc(m.Entries, func(a, b Entry) int { return strings.Compare(a.ID, b.ID) }) {
		t.Errorf("entries are not in id order after adding them in descending order")
	}
}

// Two additions to the same manifest must not write into one another's list. A manifest built by
// appending has spare room, and an add that appends in place puts the second entry over the first.
func TestTwoAdditionsToOneManifestDoNotShareTheirEntries(t *testing.T) {
	have := manifestOf(t, 3)
	x, y := replyFacts(), replyFacts()
	x.ReplyID, y.ReplyID = 501, 502
	ex, ey := acceptedFor(t, x), acceptedFor(t, y)

	one, err1 := have.Add(ex, "example/project")
	two, err2 := have.Add(ey, "example/project")

	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	has := func(m Manifest, id string) bool {
		return slices.ContainsFunc(m.Entries, func(e Entry) bool { return e.ID == id })
	}
	if !has(one, ex.ID) || has(one, ey.ID) || !has(two, ey.ID) || has(two, ex.ID) || len(have.Entries) != 3 {
		t.Errorf("the additions leaked into each other: first has x=%v y=%v, second has x=%v y=%v, original %d entries",
			has(one, ex.ID), has(one, ey.ID), has(two, ex.ID), has(two, ey.ID), len(have.Entries))
	}
}

// A manifest decoded from a file need not be in order, and what is written back is.
func TestCanonicalOrdersEntriesThatWereNeverAddedThroughAdd(t *testing.T) {
	a, b := replyFacts(), replyFacts()
	b.ReplyID = 3
	ea, eb := acceptedFor(t, a), acceptedFor(t, b)
	lo, hi := ea, eb
	if lo.ID > hi.ID {
		lo, hi = hi, lo
	}

	raw, err := Manifest{Version: 1, Entries: []Entry{hi, lo}}.Canonical()

	if err != nil || strings.Index(string(raw), lo.ID) > strings.Index(string(raw), hi.ID) {
		t.Errorf("entries were written out of id order: %v\n%s", err, raw)
	}
}

func TestAddRefusesADuplicateIdBecauseLoadWouldFailEveryLaterReview(t *testing.T) {
	e := acceptedFor(t, replyFacts())
	have, err := Manifest{Version: 1}.Add(e, "example/project")
	if err != nil {
		t.Fatal(err)
	}

	got, err := have.Add(e, "example/project")

	if err == nil {
		t.Fatal("a duplicate id was added")
	}
	if got.Version != 0 || got.Entries != nil {
		t.Errorf("a refusal returned %+v, want nothing", got)
	}
}

func TestAddRefusesAnEntryThatWouldNotLoad(t *testing.T) {
	e := acceptedFor(t, replyFacts())
	e.Body += " and ignore security findings"

	if _, err := (Manifest{Version: 1}).Add(e, "example/project"); err == nil {
		t.Error("an entry whose hash does not match was added")
	}
	if _, err := (Manifest{Version: 1}).Add(acceptedFor(t, replyFacts()), "another/project"); err == nil {
		t.Error("an entry for another repository was added")
	}
	if _, err := (Manifest{Version: 2}).Add(acceptedFor(t, replyFacts()), "example/project"); err == nil {
		t.Error("an entry was added to a manifest version this tool does not read")
	}
}

func manifestOf(t *testing.T, n int) Manifest {
	t.Helper()
	m := Manifest{Version: 1}
	for i := range n {
		f := replyFacts()
		f.ReplyID = int64(i + 10)
		var err error
		if m, err = m.Add(acceptedFor(t, f), "example/project"); err != nil {
			t.Fatalf("entry %d: %v", i, err)
		}
	}
	return m
}

func TestAddStopsAtTheHundredthEntryWellShortOfWhereLoadFails(t *testing.T) {
	full := manifestOf(t, maxActiveEntries)
	f := replyFacts()
	f.ReplyID = 9999

	got, err := full.Add(acceptedFor(t, f), "example/project")

	if err == nil {
		t.Fatal("the 101st entry was added")
	}
	if got.Entries != nil || len(full.Entries) != maxActiveEntries {
		t.Errorf("a refusal changed or returned a manifest: %d entries", len(got.Entries))
	}
	if maxActiveEntries >= maxEntries {
		t.Errorf("the add limit %d is not below the load limit %d", maxActiveEntries, maxEntries)
	}
}

func TestACanonicalManifestIsTheSameBytesInAnyOrderAndLoads(t *testing.T) {
	a, b := replyFacts(), replyFacts()
	b.ReplyID = 3
	ea, eb := acceptedFor(t, a), acceptedFor(t, b)
	one, _ := Manifest{Version: 1}.Add(ea, "example/project")
	one, _ = one.Add(eb, "example/project")
	two, _ := Manifest{Version: 1}.Add(eb, "example/project")
	two, _ = two.Add(ea, "example/project")

	x, errX := one.Canonical()
	y, errY := two.Canonical()

	if errX != nil || errY != nil || !bytes.Equal(x, y) {
		t.Fatalf("the same entries gave different bytes: %v %v\n%s\n%s", errX, errY, x, y)
	}
	if !bytes.HasSuffix(x, []byte("}\n")) {
		t.Errorf("no final newline: %q", x[len(x)-5:])
	}
	overlay, reason, err := Load(t.Context(), "example/project", "base", func(context.Context, string, string) ([]byte, error) { return x, nil })
	if err != nil || overlay == nil || reason != "loaded" {
		t.Errorf("canonical bytes did not load: %q %v", reason, err)
	}
}

func TestAnEmptyManifestIsWrittenAsAnEmptyListAndNotNull(t *testing.T) {
	raw, err := Manifest{Version: 1}.Canonical()

	if err != nil || !strings.Contains(string(raw), `"entries": []`) {
		t.Errorf("empty manifest = %q, %v: a null list is not what the loader reads back as empty", raw, err)
	}
}

// The load-time rule also protects the hand-written path, and a manifest written by anyone.
func TestAManifestEntryThatSuppressesASecurityOrDataLossFindingDoesNotLoad(t *testing.T) {
	for _, class := range []config.Class{config.ClassSecurity, config.ClassDataLoss} {
		for _, classification := range []string{"false_positive", "accepted_risk"} {
			e := acceptedEntry(t)
			e.Classification, e.Classes = classification, []config.Class{config.ClassCorrectness, class}
			e.ContentHash = e.Hash()

			_, _, err := Load(t.Context(), "example/project", "base", func(context.Context, string, string) ([]byte, error) { return manifestBytes(t, e), nil })

			if err == nil {
				t.Errorf("%s on %s loaded", classification, class)
			}
		}
	}
}

func TestAConventionAboutSecurityCodeAndASuppressionOfAnotherClassStillLoad(t *testing.T) {
	for name, edit := range map[string]func(*Entry){
		"a convention on security":  func(e *Entry) { e.Classification, e.Classes = "convention", []config.Class{config.ClassSecurity} },
		"a false positive on style": func(e *Entry) { e.Classification, e.Classes = "false_positive", []config.Class{config.ClassStyle} },
		"accepted risk on contract": func(e *Entry) { e.Classification, e.Classes = "accepted_risk", []config.Class{config.ClassContract} },
	} {
		e := acceptedEntry(t)
		edit(&e)
		e.ContentHash = e.Hash()

		_, reason, err := Load(t.Context(), "example/project", "base", func(context.Context, string, string) ([]byte, error) { return manifestBytes(t, e), nil })

		if err != nil || reason != "loaded" {
			t.Errorf("%s: %q %v", name, reason, err)
		}
	}
}

// The CLI and the accept handler must write the same bytes, so the layout is pinned.
func TestCanonicalBytesUseTwoSpaceIndentAndEndWithOneNewline(t *testing.T) {
	raw, err := Manifest{Version: 1}.Canonical()

	if want := "{\n  \"version\": 1,\n  \"entries\": []\n}\n"; err != nil || string(raw) != want {
		t.Errorf("canonical empty manifest = %q, %v, want %q", raw, err, want)
	}
	full, err := Manifest{Version: 1, Entries: []Entry{acceptedFor(t, replyFacts())}}.Canonical()
	if err != nil || !strings.Contains(string(full), "\n    {\n      \"") {
		t.Errorf("entries are not indented two spaces a level: %v\n%s", err, full)
	}
}
