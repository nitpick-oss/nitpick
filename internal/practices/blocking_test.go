package practices

import "testing"

func gateReport(findings ...Finding) Report {
	file := Target{Kind: FileTarget, ID: "a.yml"}
	return Report{SchemaVersion: SchemaVersion, Profile: "engineering", Revision: "fixture", PolicySource: "operator", PolicyDigest: "fixture",
		Checks: []Check{{ID: "linters", Version: "1", Instrument: Deterministic, State: Completed, Planned: []Target{file}, Examined: []Target{file}, Findings: findings}}}
}

func TestTheBlockingFindingsAreExactlyWhatMakesTheExitCodeOne(t *testing.T) {
	blocks := Finding{Rule: "yamllint(truthy)", Target: Target{Kind: FileTarget, ID: "a.yml", Line: 14}, Title: "truthy value", Blocking: true}
	excused := blocks
	excused.Exception = "known"
	unsure := blocks
	unsure.Uncertainty = "the model was unsure"
	advisory := blocks
	advisory.Blocking = false
	for name, tc := range map[string]struct {
		report Report
		want   int
		exit   int
	}{
		"one that blocks":                       {gateReport(blocks), 1, 1},
		"an exception, an unsure one, advisory": {gateReport(excused, unsure, advisory), 0, 0},
		"one that blocks among the others":      {gateReport(advisory, blocks, excused), 1, 1},
		"nothing at all":                        {gateReport(), 0, 0},
	} {
		got := tc.report.Blocking()
		if len(got) != tc.want || tc.report.ExitCode() != tc.exit {
			t.Errorf("%s: %d blocking, exit %d, want %d and %d", name, len(got), tc.report.ExitCode(), tc.want, tc.exit)
		}
		if tc.want == 1 && (got[0].Check != "linters" || got[0].Finding.Rule != "yamllint(truthy)") {
			t.Errorf("%s: the blocking finding does not say which check and rule it is: %+v", name, got)
		}
	}
}
