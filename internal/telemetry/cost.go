package telemetry

import (
	"bytes"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
)

const (
	costDetailsKey = "langfuse.observation.cost_details"
	maxCostUSD     = 1e9
)

// CostDetails encodes USD costs per category into the JSON attribute Langfuse
// and OpenTelemetry backends read as a reported cost. Every value must be
// finite, non-negative, and within the backend ceiling; any invalid entry voids
// the map rather than understating the total.
func CostDetails(parts map[string]float64) (Attr, bool) {
	if len(parts) == 0 {
		return Attr{}, false
	}
	keys := make([]string, 0, len(parts))
	for k, v := range parts {
		if k == "" || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxCostUSD {
			return Attr{}, false
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return Attr{}, false
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.WriteString(formatUSD(parts[k]))
	}
	buf.WriteByte('}')
	return String(costDetailsKey, buf.String()), true
}

func formatUSD(v float64) string {
	s := strconv.FormatFloat(v, 'f', 9, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}
