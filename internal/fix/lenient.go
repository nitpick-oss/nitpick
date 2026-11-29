package fix

import (
	"bytes"
	"encoding/json"
)

// list is a JSON array that also reads from a string holding one. Some models send a
// tool's array argument as text that is itself JSON, and a pass that stops at that has
// lost the work the model did.
type list[T any] []T

func (l *list[T]) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var inner string
		if err := json.Unmarshal(b, &inner); err != nil {
			return err
		}
		b = []byte(inner)
	}
	var out []T
	if err := json.Unmarshal(b, &out); err != nil {
		return err
	}
	*l = out
	return nil
}
