package main

import (
	"testing"

	"github.com/nitpick-oss/nitpick/internal/execution"
)

func TestACheckTheSandboxCouldNotStartIsNoVerdictOnTheChange(t *testing.T) {
	for _, c := range []struct {
		name        string
		result      execution.Result
		ran, passed bool
	}{
		{"the container never started", execution.Result{Status: execution.Unavailable, ExitCode: 127}, false, false},
		{"the tests failed", execution.Result{Status: execution.Failed, ExitCode: 1}, true, false},
		{"the tests passed", execution.Result{Status: execution.Passed}, true, true},
		{"a pass whose output was cut", execution.Result{Status: execution.Passed, OutputTruncated: true}, true, false},
		{"a pass that exited non-zero", execution.Result{Status: execution.Passed, ExitCode: 2}, true, false},
	} {
		ran, passed := candidateVerdict(c.result)
		if ran != c.ran || passed != c.passed {
			t.Errorf("%s: ran=%v passed=%v, want ran=%v passed=%v", c.name, ran, passed, c.ran, c.passed)
		}
	}
}
