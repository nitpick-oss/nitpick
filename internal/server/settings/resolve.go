package settings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// Source says which layer a setting's value came from.
type Source string

const (
	// SourceFile is the configuration file, which overrides the others.
	SourceFile Source = "file"
	// SourceDatabase is a value set at run time.
	SourceDatabase Source = "database"
	// SourceDefault is the value the setting has when nothing sets it.
	SourceDefault Source = "default"
	// SourceNone is a setting nothing sets and that has no default.
	SourceNone Source = ""
)

// Effective is one setting as it is in force, and where that came from.
type Effective struct {
	Raw    json.RawMessage // nil when no layer sets the setting
	Source Source

	// Overridden is the database's value when a file value hides a different one,
	// so the page can say "set by the configuration file" and show what it hides.
	Overridden json.RawMessage

	// UpdatedBy and UpdatedAt say who changed a database value and when. They are
	// empty for a value from the file or a default.
	UpdatedBy string
	UpdatedAt time.Time
}

// Resolved is every known setting as it is in force.
type Resolved struct {
	// Values has an entry for every spec, set or not, so a caller can tell a known
	// setting with no value from a key nobody knows.
	Values map[string]Effective

	// UnknownStored are database keys no spec knows, sorted. A newer server may
	// have written one, so they are reported and not used, and not refused.
	UnknownStored []string

	kinds map[string]Kind
}

// Resolve picks each setting's value: the file's if it names the key, else the
// database's, else the default. A file key no spec knows is an error, as is a
// value in either layer that fails its spec, and the database's is checked, with
// the policy for where its secret references may point, even
// when the file hides it, since the file may later be changed and the value would
// then take effect.
func Resolve(specs []Spec, pol Policy, file map[string]json.RawMessage, stored map[string]Stored) (Resolved, error) {
	bySpec := make(map[string]Spec, len(specs))
	for _, s := range specs {
		bySpec[s.Key] = s
	}
	for _, key := range sortedKeys(file) {
		if _, known := bySpec[key]; !known {
			return Resolved{}, fmt.Errorf("the configuration file sets %q, which is not a setting the server knows", key)
		}
	}

	out := Resolved{Values: make(map[string]Effective, len(specs)), kinds: make(map[string]Kind, len(specs))}
	for _, spec := range specs {
		fileRaw, inFile := file[spec.Key]
		st, inDB := stored[spec.Key]

		if inFile {
			if err := spec.Check(fileRaw); err != nil {
				return Resolved{}, fmt.Errorf("the configuration file: %w", err)
			}
		}
		if inDB {
			if err := pol.checkStored(spec, st.Raw); err != nil {
				return Resolved{}, fmt.Errorf("the database: %w", err)
			}
		}

		var e Effective
		switch {
		case inFile:
			e = Effective{Raw: fileRaw, Source: SourceFile}
			if inDB && !sameJSON(fileRaw, st.Raw) {
				e.Overridden = st.Raw
			}
		case inDB:
			e = Effective{Raw: st.Raw, Source: SourceDatabase, UpdatedBy: st.UpdatedBy, UpdatedAt: st.UpdatedAt}
		case spec.Default != nil:
			e = Effective{Raw: spec.Default, Source: SourceDefault}
		}
		out.Values[spec.Key] = e
		out.kinds[spec.Key] = spec.Kind
	}
	for _, key := range sortedKeys(stored) {
		if _, known := bySpec[key]; !known {
			out.UnknownStored = append(out.UnknownStored, key)
		}
	}
	return out, nil
}

// sameJSON compares two values as JSON, not as bytes, so a file's "45m" and the
// database's "45m" with different spacing are the same value.
func sameJSON(a, b json.RawMessage) bool {
	var x, y bytes.Buffer
	if json.Compact(&x, a) != nil || json.Compact(&y, b) != nil {
		return bytes.Equal(a, b)
	}
	return bytes.Equal(x.Bytes(), y.Bytes())
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
