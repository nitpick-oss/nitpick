package learnings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/knowledge"
)

// Limits on an entry drafted from a reply. They are tighter than validateEntry's, because the
// text is one person's sentence about one finding and is shown to a maintainer in a comment.
const (
	maxReplyBodyBytes      = 2000
	maxReplyRationaleBytes = 2000

	// maxActiveEntries is where Manifest.Add stops. Load refuses a manifest of more than
	// maxEntries and then every review of the repository fails, so a write stays well short.
	maxActiveEntries = 100
)

// ReplyClassifications are the verdicts a reply may carry. A reply that stops the reviewer
// repeating a finding is the most consequential thing a person can type here, so accepted_risk,
// which says to stop reporting, is not among them.
var ReplyClassifications = []string{"convention", "false_positive"}

// sensitiveClasses are the classes a learned entry may never silence. An accepted entry reaches
// the review prompt as data, and only a sentence in a prompt otherwise stops it from hiding a
// real defect, so the rule is in code.
var sensitiveClasses = []config.Class{config.ClassSecurity, config.ClassDataLoss}

// ReplyFacts is what the forge says about one reply on one finding. Every field is supplied by
// the caller from the forge's own record of the thread. None of it is read from model output,
// and the scope of the entry is derived from it, so a model cannot widen what it applies to.
type ReplyFacts struct {
	Repository string
	// Path and Class are the finding's, read from the thread's root comment.
	Path  string
	Class config.Class

	SourceURL      string
	SourceRevision string
	EvidenceDate   string

	// ReplyID is the forge's id of the reply the entry is drafted from.
	ReplyID int64
	// Classification is the verdict the person typed, one of ReplyClassifications.
	Classification string
	// Text is the person's reasoning, without the command that carried it.
	Text         string
	BotGenerated bool
}

// DraftFromReply drafts one entry from a reply. The model writes the title and the body. The
// scope (one exact path, its language, the finding's class), the id and the classification are
// set here, after the model answered, and replace anything it returned.
func DraftFromReply(ctx context.Context, facts ReplyFacts, consent bool, redact func(string) string, generate func(context.Context, string) (Entry, error)) (Draft, error) {
	if !slices.Contains(ReplyClassifications, facts.Classification) {
		return Draft{}, fmt.Errorf("a reply may classify feedback as %s", strings.Join(ReplyClassifications, " or "))
	}
	// Normalized first: Normalize maps vulnerability, injection and auth to security, so a class
	// checked as typed would let a synonym of a sensitive class through to the model.
	normalized, ok := facts.Class.Normalize()
	if !ok || normalized != facts.Class {
		return Draft{}, errors.New("the finding's class is not one a reference can be scoped to")
	}
	if slices.Contains(sensitiveClasses, normalized) {
		return Draft{}, fmt.Errorf("feedback on a %s finding cannot be learned", normalized)
	}
	if err := exactPath(facts.Path); err != nil {
		return Draft{}, err
	}
	if facts.ReplyID <= 0 {
		return Draft{}, errors.New("the reply the entry is drafted from has no identity")
	}
	if len(facts.Text) > maxReplyRationaleBytes {
		return Draft{}, fmt.Errorf("a reply may be at most %d bytes", maxReplyRationaleBytes)
	}

	id := replyEntryID(facts)
	language := replyLanguage(facts.Path)
	draft, err := Propose(ctx, Feedback{
		Repository: facts.Repository, SourceURL: facts.SourceURL, SourceRevision: facts.SourceRevision,
		EvidenceDate: facts.EvidenceDate, Classification: facts.Classification, Rationale: facts.Text,
		BotGenerated: facts.BotGenerated, Text: facts.Text,
	}, consent, redact, func(ctx context.Context, text string) (Entry, error) {
		entry, err := generate(ctx, text)
		if err != nil {
			return Entry{}, err
		}
		if len(entry.Body) > maxReplyBodyBytes {
			return Entry{}, fmt.Errorf("a drafted body may be at most %d bytes", maxReplyBodyBytes)
		}
		entry.ID = id
		entry.Paths = []string{facts.Path}
		entry.Languages = []string{language}
		entry.Classes = []config.Class{facts.Class}
		return entry, nil
	})
	return draft, err
}

// replyEntryID names an entry by the reply it came from, so drafting the same reply twice yields
// the same id and the second is refused as a duplicate and not added beside the first.
func replyEntryID(f ReplyFacts) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d", f.Repository, f.SourceURL, f.ReplyID))
	return "reply-" + hex.EncodeToString(sum[:])[:12]
}

// replyLanguage is the one language the path belongs to, or any when it has none the loader
// knows. The scope is still the one path, so any cannot widen it.
func replyLanguage(p string) string {
	for _, l := range []string{"go", "python", "typescript", "javascript", "rust", "shell"} {
		if knowledge.LanguagesOf([]string{p})[l] {
			return l
		}
	}
	return "any"
}

// exactPath refuses a path that is not one repository-relative file name. A glob metacharacter
// would turn the scope into a pattern that matches other files, and escaping it is refused by
// validateEntry, so such a path is not learned from.
func exactPath(p string) error {
	if p == "" || len(p) > 256 || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\\x00*?[]{}!") ||
		path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
		return errors.New("the finding's path is not one file a reference can be scoped to")
	}
	return nil
}

// Add returns the manifest with e in it, and does not change m. It refuses an entry that would
// not load, a duplicate id, and a manifest already at maxActiveEntries: each of those makes Load
// fail for the whole repository, so every later review would error far from the change that
// caused it.
func (m Manifest) Add(e Entry, repository string) (Manifest, error) {
	if m.Version != 1 {
		return Manifest{}, errors.New("learnings manifest version is unsupported")
	}
	if err := validateEntry(e, repository); err != nil {
		return Manifest{}, err
	}
	if slices.ContainsFunc(m.Entries, func(have Entry) bool { return have.ID == e.ID }) {
		return Manifest{}, fmt.Errorf("a learning with id %s already exists", e.ID)
	}
	if len(m.Entries) >= maxActiveEntries {
		return Manifest{}, fmt.Errorf("the manifest already holds %d learnings, which is as many as can be added", len(m.Entries))
	}
	entries := append(slices.Clone(m.Entries), e)
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.ID, b.ID) })
	return Manifest{Version: 1, Entries: entries}, nil
}

// Canonical is the bytes a manifest is written as: entries in id order, two-space indent and a
// final newline. One function, so a manifest written by the command line and one written by a
// handler are the same bytes for the same entries.
func (m Manifest) Canonical() ([]byte, error) {
	entries := slices.Clone(m.Entries)
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.ID, b.ID) })
	if entries == nil {
		entries = []Entry{}
	}
	raw, err := json.MarshalIndent(Manifest{Version: m.Version, Entries: entries}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}
