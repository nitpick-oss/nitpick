package svgset

import (
	"strings"
	"testing"
)

const good = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 24" role="img" aria-label="Error">` +
	`<defs><linearGradient id="g"><stop offset="0" stop-color="#d33"/><stop offset="1" stop-color="#a11"/></linearGradient></defs>` +
	`<rect width="64" height="24" rx="4" fill="url(#g)"/>` +
	`<text x="32" y="16" text-anchor="middle" fill="#fff" font-size="11">Error</text></svg>`

func TestAPlainBadgePasses(t *testing.T) {
	if err := Validate([]byte(good)); err != nil {
		t.Fatalf("a plain badge was refused: %v", err)
	}
}

// Every case is the good file with one thing changed, so a failure here names a
// way into the page that the validator no longer closes.
func TestTheValidatorRefusesWhatABrowserCouldRunOrFetch(t *testing.T) {
	cases := map[string]string{
		"script element":      strings.Replace(good, "<defs>", "<script>alert(1)</script><defs>", 1),
		"empty script":        strings.Replace(good, "<defs>", "<script/><defs>", 1),
		"empty style":         strings.Replace(good, "<defs>", "<style/><defs>", 1),
		"foreignObject":       strings.Replace(good, "<defs>", "<foreignObject/><defs>", 1),
		"image element":       strings.Replace(good, "<defs>", `<image width="1" height="1"/><defs>`, 1),
		"use element":         strings.Replace(good, "<defs>", `<use/><defs>`, 1),
		"style element":       strings.Replace(good, "<defs>", `<style>rect{fill:red}</style><defs>`, 1),
		"anchor element":      strings.Replace(good, "<defs>", `<a/><defs>`, 1),
		"event handler":       strings.Replace(good, `<rect `, `<rect onload="x()" `, 1),
		"style attribute":     strings.Replace(good, `<rect `, `<rect style="fill:red" `, 1),
		"xlink href":          strings.Replace(good, `<svg `, `<svg xmlns:xlink="http://www.w3.org/1999/xlink" `, 1),
		"href attribute":      strings.Replace(good, `<rect `, `<rect href="#x" `, 1),
		"external url()":      strings.Replace(good, `url(#g)`, `url(https://evil.example/x.svg#g)`, 1),
		"data url()":          strings.Replace(good, `url(#g)`, `url(data:image/svg+xml;base64,AAAA)`, 1),
		"javascript value":    strings.Replace(good, `fill="#fff"`, `fill="javascript:alert(1)"`, 1),
		"protocol-relative":   strings.Replace(good, `fill="#fff"`, `fill="//evil.example/a"`, 1),
		"doctype":             `<!DOCTYPE svg [<!ENTITY x "y">]>` + good,
		"processing instr":    `<?xml-stylesheet href="x.css"?>` + good,
		"undefined entity":    strings.Replace(good, ">Error<", ">&lol;<", 1),
		"no namespace":        strings.Replace(good, ` xmlns="http://www.w3.org/2000/svg"`, "", 1),
		"wrong namespace":     strings.Replace(good, "http://www.w3.org/2000/svg", "http://example.com/svg", 1),
		"no viewBox":          strings.Replace(good, ` viewBox="0 0 64 24"`, "", 1),
		"not svg root":        `<html xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"/>`,
		"two roots":           good + good,
		"text outside text":   strings.Replace(good, "<defs>", "loose<defs>", 1),
		"not well formed":     strings.Replace(good, "</text>", "", 1),
		"empty":               "",
		"over the size limit": strings.Replace(good, "<defs>", "<desc>"+strings.Repeat("x", MaxBytes)+"</desc><defs>", 1),
	}
	for name, svg := range cases {
		if err := Validate([]byte(svg)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A reference within the file is how a gradient is used, and refusing every
// url() would refuse the set's own badges.
func TestAReferenceWithinTheFileIsAllowed(t *testing.T) {
	if err := Validate([]byte(good)); err != nil || !strings.Contains(good, "url(#g)") {
		t.Fatalf("a local gradient reference was refused: %v", err)
	}
	// A relative file reference has no scheme for the value check to see, so
	// only the url() rule can refuse it.
	for _, tail := range []string{`url(other.svg#g)`, `url( "x.svg" )`, `URL(x.svg)`} {
		mixed := strings.Replace(good, `fill="url(#g)"`, `fill="url(#g) `+tail+`"`, 1)
		if err := Validate([]byte(mixed)); err == nil {
			t.Errorf("a local reference was used to carry %s", tail)
		}
	}
}
