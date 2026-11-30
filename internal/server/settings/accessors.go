package settings

import (
	"encoding/json"
	"strings"
	"time"
)

// The accessors read a setting as the kind it has. Each returns false for a setting
// nothing sets, for a key no spec knows, and for a call that asks for the wrong
// kind. None returns a zero value that a caller could take for a choice, which is
// what makes a setting that is off different from one that was set to off.

func (r Resolved) raw(key string) (json.RawMessage, bool) {
	e, known := r.Values[key]
	if !known || e.Raw == nil {
		return nil, false
	}
	return e.Raw, true
}

// String is a setting of kind string, URL or duration as its text.
func (r Resolved) String(key string) (string, bool) {
	raw, ok := r.raw(key)
	if !ok || r.kind(key) == KindDuration || r.kind(key) == KindSecretRef {
		return "", false
	}
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return "", false
	}
	return v, true
}

// Bool is a setting of kind bool.
func (r Resolved) Bool(key string) (bool, bool) {
	raw, ok := r.raw(key)
	if !ok {
		return false, false
	}
	var v bool
	if json.Unmarshal(raw, &v) != nil {
		return false, false
	}
	return v, true
}

// Duration is a setting of kind duration.
func (r Resolved) Duration(key string) (time.Duration, bool) {
	raw, ok := r.raw(key)
	if !ok || r.kind(key) != KindDuration {
		return 0, false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return 0, false
	}
	d, err := time.ParseDuration(s)
	return d, err == nil
}

// Strings is a setting of kind string list.
func (r Resolved) Strings(key string) ([]string, bool) {
	raw, ok := r.raw(key)
	if !ok {
		return nil, false
	}
	var v []string
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	return v, true
}

// Secret is a setting of kind secret reference.
func (r Resolved) Secret(key string) (SecretRef, bool) {
	raw, ok := r.raw(key)
	if !ok || r.kind(key) != KindSecretRef {
		return SecretRef{}, false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return SecretRef{}, false
	}
	ref, err := ParseSecretRef(s)
	return ref, err == nil
}

// Source says which layer a setting's value came from: none for one nothing sets
// and for a key no spec knows.
func (r Resolved) Source(key string) Source { return r.Values[key].Source }

// AnySet reports whether any setting whose key starts with prefix has a value from
// the file or the database. A default does not count, so a group of settings with
// defaults is not made configured by them.
func (r Resolved) AnySet(prefix string) bool {
	for k, e := range r.Values {
		if strings.HasPrefix(k, prefix) && (e.Source == SourceFile || e.Source == SourceDatabase) {
			return true
		}
	}
	return false
}

func (r Resolved) kind(key string) Kind { return r.kinds[key] }
