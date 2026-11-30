// Package svgset holds the fixed set of SVG images that review comments link
// to, the check every one of them passes before it is published, and the
// generator that asks a model to draw them.
package svgset

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// MaxBytes bounds one image. A badge or a banner that needs more is not one.
const MaxBytes = 16 * 1024

const svgNamespace = "http://www.w3.org/2000/svg"

// elements is what a drawn badge needs and nothing a browser can run, load or
// navigate with. The set is closed on purpose: a model wrote the file, and the
// file is served from an origin of ours.
var elements = setOf(
	"svg", "g", "defs", "title", "desc",
	"path", "rect", "circle", "ellipse", "line", "polyline", "polygon",
	"text", "tspan",
	"linearGradient", "radialGradient", "stop", "clipPath",
)

// textElements are the only places character data may appear.
var textElements = setOf("text", "tspan", "title", "desc")

var attributes = setOf(
	"xmlns", "viewBox", "width", "height", "role", "aria-label", "aria-hidden",
	"id", "d", "x", "y", "x1", "x2", "y1", "y2", "cx", "cy", "r", "rx", "ry", "points",
	"fill", "fill-opacity", "fill-rule", "clip-rule", "opacity", "transform",
	"stroke", "stroke-width", "stroke-linecap", "stroke-linejoin", "stroke-opacity", "stroke-dasharray",
	"offset", "stop-color", "stop-opacity", "gradientUnits", "gradientTransform",
	"font-family", "font-size", "font-weight", "text-anchor", "dominant-baseline",
	"clip-path", "preserveAspectRatio",
)

// localRef is the one use of url() allowed: a reference to something in the
// same file.
var localRef = regexp.MustCompile(`url\(\s*#[A-Za-z][\w-]*\s*\)`)

// Validate returns nil when svg is safe to publish and a reason when it is not.
//
// It checks structure, not looks. Whether a drawing is good is a person's call
// when the set is generated; this decides whether it can be served at all.
func Validate(svg []byte) error {
	if len(svg) == 0 {
		return errors.New("svgset: empty file")
	}
	if len(svg) > MaxBytes {
		return fmt.Errorf("svgset: %d bytes, over the %d limit", len(svg), MaxBytes)
	}

	dec := xml.NewDecoder(bytes.NewReader(svg))
	dec.Strict = true
	// No entity table: a custom entity is how a small file becomes a large one.
	dec.Entity = nil

	var stack []string
	sawRoot := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("svgset: not well-formed: %w", err)
		}

		switch t := tok.(type) {
		case xml.ProcInst, xml.Directive:
			// A doctype is where entities are declared, and a processing
			// instruction can attach a stylesheet.
			return errors.New("svgset: doctype and processing instructions are not allowed")

		case xml.StartElement:
			if len(stack) == 0 {
				if sawRoot {
					return errors.New("svgset: more than one root element")
				}
				sawRoot = true
				if err := checkRoot(t); err != nil {
					return err
				}
			}
			if t.Name.Space != svgNamespace {
				return fmt.Errorf("svgset: element <%s> is not in the SVG namespace", t.Name.Local)
			}
			if !elements[t.Name.Local] {
				return fmt.Errorf("svgset: element <%s> is not allowed", t.Name.Local)
			}
			for _, a := range t.Attr {
				if err := checkAttr(a); err != nil {
					return fmt.Errorf("svgset: <%s>: %w", t.Name.Local, err)
				}
			}
			stack = append(stack, t.Name.Local)

		case xml.EndElement:
			stack = stack[:len(stack)-1]

		case xml.CharData:
			if strings.TrimSpace(string(t)) == "" {
				continue
			}
			if len(stack) == 0 || !textElements[stack[len(stack)-1]] {
				return errors.New("svgset: text outside a text element")
			}
		}
	}
	if !sawRoot {
		return errors.New("svgset: no <svg> element")
	}
	return nil
}

func checkRoot(t xml.StartElement) error {
	if t.Name.Local != "svg" {
		return fmt.Errorf("svgset: root is <%s>, want <svg>", t.Name.Local)
	}
	var ns, viewBox bool
	for _, a := range t.Attr {
		switch {
		case a.Name.Space == "" && a.Name.Local == "xmlns":
			ns = a.Value == svgNamespace
		case a.Name.Local == "viewBox":
			viewBox = strings.TrimSpace(a.Value) != ""
		}
	}
	if !ns {
		return fmt.Errorf("svgset: root needs xmlns=%q, or an <img> will not draw it", svgNamespace)
	}
	if !viewBox {
		return errors.New("svgset: root needs a viewBox, or the image will not scale")
	}
	return nil
}

func checkAttr(a xml.Attr) error {
	// A namespaced attribute is xlink:href or xml:*, the two ways to point
	// outside the file. The plain xmlns declaration has no prefix.
	if a.Name.Space != "" {
		return fmt.Errorf("attribute %s:%s is not allowed", a.Name.Space, a.Name.Local)
	}
	if !attributes[a.Name.Local] {
		return fmt.Errorf("attribute %q is not allowed", a.Name.Local)
	}
	v := strings.ToLower(a.Value)
	for _, bad := range []string{"javascript:", "data:", "http:", "https:", "//"} {
		if strings.Contains(v, bad) && a.Name.Local != "xmlns" {
			return fmt.Errorf("attribute %q reaches outside the file (%s)", a.Name.Local, bad)
		}
	}
	if strings.Contains(v, "url(") {
		rest := localRef.ReplaceAllString(v, "")
		if strings.Contains(rest, "url(") {
			return fmt.Errorf("attribute %q has a url() that is not a reference within the file", a.Name.Local)
		}
	}
	return nil
}

func setOf(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}
