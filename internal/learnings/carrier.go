package learnings

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
)

// maxCarrierBytes bounds the encoded payload, so a comment cannot make the accept step decode
// an arbitrarily large body.
const maxCarrierBytes = 8 * 1024

var carrierMarker = regexp.MustCompile(`<!-- nitpick:learning:v1 ([A-Za-z0-9+/=]*) -->`)

var carrierOpening = regexp.MustCompile(`nitpick:learning:`)

var replyEntryIDPattern = regexp.MustCompile(`^reply-[0-9a-f]{12}$`)

// EncodeDraft renders a draft as a hidden marker for a comment. The comment is the only place
// the draft lives between "propose" and "accept", and anyone who can edit it can change the
// marker, so DecodeDraft trusts nothing in it and EncodeDraft does not vouch for it.
func EncodeDraft(d Draft) (string, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	payload := base64.StdEncoding.EncodeToString(raw)
	if len(payload) > maxCarrierBytes {
		return "", errors.New("the draft is too large to carry in a comment")
	}
	return "<!-- nitpick:learning:v1 " + payload + " -->", nil
}

// DecodeDraft reads the one marker in body and returns the draft it holds, or an error naming
// why the marker cannot be acted on. It checks that the marker is well formed and that its scope
// is one a draft can have: one file, one class, one language, no approver. The hash is a
// consistency check and not proof of origin, since whoever edits the comment can recompute it.
// The caller must therefore rebuild the thread's path, class, classification and reply id from
// the forge, require them to equal the carried entry, and take the reviewed hash from the
// accepting person, never from the comment.
func DecodeDraft(body, repository string) (Draft, error) {
	found := carrierMarker.FindAllStringSubmatch(body, -1)
	// Every opening must be a well-formed marker, so a broken one beside a good one is refused
	// and one count settles both.
	if len(found) == 0 || len(carrierOpening.FindAllString(body, -1)) != 1 {
		return Draft{}, errors.New("a comment must hold exactly one well-formed learning marker")
	}
	if len(found[0][1]) > maxCarrierBytes {
		return Draft{}, errors.New("the learning marker is too large")
	}
	raw, err := base64.StdEncoding.DecodeString(found[0][1])
	if err != nil {
		return Draft{}, fmt.Errorf("the learning marker is not valid base64: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var d Draft
	if err := dec.Decode(&d); err != nil {
		return Draft{}, fmt.Errorf("the learning marker is not a draft: %w", err)
	}
	if dec.More() {
		return Draft{}, errors.New("the learning marker holds more than one document")
	}
	if err := checkCarriedDraft(d, repository); err != nil {
		return Draft{}, err
	}
	return d, nil
}

func checkCarriedDraft(d Draft, repository string) error {
	e := d.Entry
	switch {
	case d.Kind != "draft":
		return errors.New("the marker is not a draft")
	case e.ApprovedBy != "":
		return errors.New("a draft carries no approver")
	case e.ContentHash != e.Hash():
		return errors.New("the marker's hash does not match its content")
	case e.Repository != repository:
		return errors.New("the draft belongs to another repository")
	case !replyEntryIDPattern.MatchString(e.ID):
		return errors.New("the draft's id was not made from a reply")
	case !slices.Contains(ReplyClassifications, e.Classification):
		return errors.New("the draft's classification is not one a reply can set")
	case len(e.Paths) != 1 || exactPath(e.Paths[0]) != nil:
		return errors.New("the draft is not scoped to exactly one file")
	case len(e.Languages) != 1 || e.Languages[0] != replyLanguage(e.Paths[0]):
		return errors.New("the draft's language is not the one its path has")
	case len(e.Classes) != 1 || !carriedClassAllowed(e.Classes[0]):
		return errors.New("the draft's class is not one a reply can be learned for")
	case len(d.SourceExcerptHash) != 64 || !isHex(d.SourceExcerptHash):
		return errors.New("the draft's source hash is malformed")
	case strings.TrimSpace(e.Title) == "" || strings.TrimSpace(e.Body) == "":
		return errors.New("the draft has no text")
	}
	checked := e
	checked.ApprovedBy = "draft"
	checked.ContentHash = checked.Hash()
	return validateEntry(checked, repository)
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

// carriedClassAllowed refuses a class a learned entry may never silence, and a synonym of one:
// Normalize maps vulnerability and injection to security. validateEntry refuses a class that is
// not canonical, so this only has to see through the alias.
func carriedClassAllowed(c config.Class) bool {
	n, ok := c.Normalize()
	return ok && !slices.Contains(sensitiveClasses, n)
}
