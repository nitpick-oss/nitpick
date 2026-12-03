package signals

import (
	"encoding/json"
	"testing"
)

func fmtJSON(t *testing.T, r *Report) string {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
