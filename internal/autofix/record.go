package autofix

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// RecordPrefix starts the marker a proposed fix leaves in its comment on the pull request.
const RecordPrefix = "<!-- nitpick-autofix"

var recordRE = regexp.MustCompile(`<!-- nitpick-autofix key=([0-9a-f]+) fp=([^ >]*) -->`)

// RecordFingerprint is a fingerprint as a record holds it, with only the characters that cannot
// end the marker. A fingerprint read from a finding is compared in this form.
func RecordFingerprint(fp string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == ':', r == '_', r == '.', r == '-':
			return r
		}
		return -1
	}, fp)
}

// Record is the marker for a proposed fix: the branch key and the fingerprints of the findings
// it fixed. It is the durable account of what was proposed. A branch can be deleted and a
// comment cannot be edited by a stranger, so reading these back is how a finding that was
// already fixed is left alone after its fix branch is gone.
func Record(key string, fingerprints []string) string {
	clean := make([]string, 0, len(fingerprints))
	for _, fp := range fingerprints {
		if fp = RecordFingerprint(fp); fp != "" {
			clean = append(clean, fp)
		}
	}
	sort.Strings(clean)
	return fmt.Sprintf("%s key=%s fp=%s -->", RecordPrefix, key, strings.Join(clean, ","))
}

// AlreadyProposed is the set of fingerprints that the records in comment bodies say were proposed.
func AlreadyProposed(bodies []string) map[string]bool {
	out := map[string]bool{}
	for _, b := range bodies {
		for _, m := range recordRE.FindAllStringSubmatch(b, -1) {
			for _, fp := range strings.Split(m[2], ",") {
				if fp != "" {
					out[fp] = true
				}
			}
		}
	}
	return out
}
