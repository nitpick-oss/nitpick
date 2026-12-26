package security

import (
	"github.com/nitpick-oss/nitpick/internal/redact"
	"github.com/nitpick-oss/nitpick/internal/review"
)

// RedactSecrets replaces credential-shaped and high-entropy spans with
// REDACTED. The scrubber is internal/redact, shared with the server.
func RedactSecrets(text string) string { return redact.Secrets(text) }

// RedactFinding removes secrets from finding prose, including verbatim code citations.
func RedactFinding(f *review.Finding) {
	if f == nil {
		return
	}
	f.Title = RedactSecrets(f.Title)
	f.Category = RedactSecrets(f.Category)
	f.Citation = RedactSecrets(f.Citation)
	f.Rationale = RedactSecrets(f.Rationale)
	f.Suggestion = RedactSecrets(f.Suggestion)
	f.Unresolved = RedactSecrets(f.Unresolved)
	f.PartialView = RedactSecrets(f.PartialView)
}
