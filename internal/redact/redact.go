// Package redact removes credential-shaped text from a string. It is a leaf
// package, so a server can scrub what it shows without importing the review
// engine. internal/security delegates to it, which keeps one scrubber.
package redact

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

const redacted = "REDACTED"

var (
	pemBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)

	awsAccessKey = regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`)

	// AWS-ish secret key material: base64 after a secret-shaped label.
	// {40,} not {40}: a longer value must be fully scrubbed, not leave a suffix.
	awsSecretLabeled = regexp.MustCompile(`(?i)(?:aws_secret_access_key|secret_access_key|aws_secret)["'=\s:]+([A-Za-z0-9/+=]{40,})`)

	apiKeyLabeled = regexp.MustCompile(`(?i)(?:api[_-]?key|access[_-]?token|auth[_-]?token|bearer|password|secret)["'=\s:]+([^\s"'\\]{8,})`)

	// Common vendor prefixes that are never ordinary prose.
	vendorKey = regexp.MustCompile(`\b(?:sk_live_|sk_test_|sk-)[A-Za-z0-9]{20,}\b|\bghp_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{20,}\b|\bglpat-[A-Za-z0-9_-]{20,}\b|\bxox[baprs]-[A-Za-z0-9-]{10,}\b|\bAIza[A-Za-z0-9_-]{30,}\b`)

	// High-entropy token: long mixed alphanumeric run unlikely to be prose.
	highEntropy = regexp.MustCompile(`\b[A-Za-z0-9+/=_-]{32,}\b`)
)

// Secrets replaces credential-shaped and high-entropy spans with
// REDACTED. An input that is already exactly REDACTED is returned unchanged.
func Secrets(text string) string {
	if text == "" || text == redacted {
		return text
	}
	var b strings.Builder
	last := 0
	for _, span := range redactSpans(text) {
		if span[0] < last {
			continue
		}
		b.WriteString(text[last:span[0]])
		b.WriteString(redacted)
		last = span[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

func redactSpans(text string) [][]int {
	var spans [][]int
	spans = append(spans, pemBlock.FindAllStringIndex(text, -1)...)
	spans = append(spans, awsAccessKey.FindAllStringIndex(text, -1)...)
	spans = append(spans, vendorKey.FindAllStringIndex(text, -1)...)
	spans = append(spans, captureSpans(awsSecretLabeled, text)...)
	spans = append(spans, captureSpans(apiKeyLabeled, text)...)
	spans = append(spans, highEntropySpans(text)...)
	return mergeSpans(spans)
}

func highEntropySpans(text string) [][]int {
	var spans [][]int
	for _, loc := range highEntropy.FindAllStringIndex(text, -1) {
		token := text[loc[0]:loc[1]]
		if token == redacted {
			continue
		}
		if strings.ContainsRune(token, '/') {
			if !looksPathLike(token) && looksHighEntropy(token) {
				spans = append(spans, loc)
				continue
			}
			// Path-like runs can still embed a real credential in one segment.
			off := 0
			for _, seg := range strings.Split(token, "/") {
				if looksHighEntropy(seg) {
					spans = append(spans, []int{loc[0] + off, loc[0] + off + len(seg)})
				}
				off += len(seg) + 1
			}
			continue
		}
		if looksHighEntropy(token) {
			spans = append(spans, loc)
		}
	}
	return spans
}

func captureSpans(re *regexp.Regexp, text string) [][]int {
	var spans [][]int
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		if len(m) >= 4 && m[2] >= 0 {
			spans = append(spans, []int{m[2], m[3]})
		}
	}
	return spans
}

func looksPathLike(s string) bool {
	if !strings.ContainsRune(s, '/') || strings.ContainsAny(s, "+=") {
		return false
	}
	if strings.ContainsAny(s, "-_") {
		return true
	}
	segs := strings.Split(s, "/")
	nonEmpty, lowerWords := 0, 0
	hasDigit := false
	for _, seg := range segs {
		if seg == "" {
			continue
		}
		nonEmpty++
		if isLowerWord(seg) {
			lowerWords++
		}
		if !hasDigit && strings.ContainsAny(seg, "0123456789") {
			hasDigit = true
		}
	}
	return lowerWords >= 2 || (nonEmpty >= 2 && !hasDigit)
}

func isLowerWord(s string) bool {
	if len(s) < 2 {
		return false
	}
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

func looksHighEntropy(s string) bool {
	if len(s) < 32 || s == redacted {
		return false
	}
	// Pure hex clears only one or two character classes (digits + a-f), so the
	// mixed-class rule below would leave 128-bit (and longer) hex secrets in
	// findings. Treat hex as its own shape while rejecting degenerate all-zero runs.
	if isHexToken(s) {
		return shannonEntropy(s) >= 2.5
	}
	classes := charClasses(s)
	// Dual-class runs (e.g. lowercase + digits with g/z) are common unlabeled
	// API tokens; requiring three classes left them in security output.
	if classes >= 2 {
		return true
	}
	// Single-class lowercase alphabet soup still leaks when it is random-looking,
	// but kebab-case and snake_case words separated by '-' or '_' are identifiers.
	return classes == 1 && !strings.ContainsAny(s, "-_") && shannonEntropy(s) >= 3.5
}

func charClasses(s string) int {
	var lower, upper, digit, base64Punct bool
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= '0' && r <= '9':
			digit = true
		case r == '+' || r == '/' || r == '=':
			base64Punct = true
		}
	}
	n := 0
	for _, ok := range []bool{lower, upper, digit, base64Punct} {
		if ok {
			n++
		}
	}
	return n
}

func shannonEntropy(s string) float64 {
	if s == "" {
		return 0
	}
	var freq [256]int
	for i := 0; i < len(s); i++ {
		freq[s[i]]++
	}
	n := float64(len(s))
	var h float64
	for _, c := range freq {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h
}

func isHexToken(s string) bool {
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

func mergeSpans(spans [][]int) [][]int {
	if len(spans) == 0 {
		return nil
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i][0] != spans[j][0] {
			return spans[i][0] < spans[j][0]
		}
		return spans[i][1] < spans[j][1]
	})
	out := [][]int{{spans[0][0], spans[0][1]}}
	for _, s := range spans[1:] {
		last := out[len(out)-1]
		if s[0] <= last[1] {
			if s[1] > last[1] {
				last[1] = s[1]
			}
			continue
		}
		out = append(out, []int{s[0], s[1]})
	}
	return out
}
