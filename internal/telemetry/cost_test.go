package telemetry

import (
	"math"
	"testing"
)

func TestCostDetailsFormatsDeterministicDecimalJSON(t *testing.T) {
	a, ok := CostDetails(map[string]float64{
		"total":      0.00204,
		"output":     0.001,
		"input":      0.001,
		"cache_read": 3 * 0.1 / 1e6,
	})
	if !ok {
		t.Fatal("CostDetails returned false for valid costs")
	}
	if a.Key != "langfuse.observation.cost_details" {
		t.Fatalf("key = %q, want langfuse.observation.cost_details", a.Key)
	}
	want := `{"cache_read":0.0000003,"input":0.001,"output":0.001,"total":0.00204}`
	if a.Value != want {
		t.Fatalf("value = %v, want %s", a.Value, want)
	}

	zero, ok := CostDetails(map[string]float64{"total": 0})
	if !ok || zero.Value != `{"total":0}` {
		t.Fatalf("zero cost = (%v, %v), want {\"total\":0}", zero.Value, ok)
	}
}

func TestCostDetailsRejectsEmptyOrInvalidEntries(t *testing.T) {
	bad := []map[string]float64{
		nil,
		{},
		{"": 0.1},
		{"total": -0.001},
		{"total": math.NaN()},
		{"total": math.Inf(1)},
		{"total": 1e9 + 1},
		{"input": 0.01, "output": -1},
	}
	for i, parts := range bad {
		if a, ok := CostDetails(parts); ok {
			t.Errorf("case %d (%v): got (%+v, true), want false", i, parts, a)
		}
	}
}
