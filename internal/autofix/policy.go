package autofix

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/fix"
)

// Comment is a published finding as the forge returns it.
type Comment struct {
	Path        string
	Line        int
	StartLine   int // the first line a suggestion replaces; zero means Line alone
	Fingerprint string
	Class       string
	Severity    string
	Body        string
	// Unsettled is set when a check could not decide about the finding or did not run, as
	// its comment says. No one has confirmed it, so it is not fixed without being asked.
	Unsettled bool
	// Partial is set when the comment is unsettled only because an expert confirmed it against
	// part of its evidence. It is never also Unsettled: a comment no check could decide about is
	// refused first.
	Partial bool
}

// Candidate is a finding the policy chose to fix.
type Candidate struct {
	Finding   fix.Finding
	Severity  string
	Class     string
	StartLine int
	// Partial is set when an expert confirmed the finding against part of its evidence only, so
	// the proposal can say what the fix was not checked against.
	Partial bool
}

// Skip is a finding the policy left alone, with the reason.
type Skip struct {
	Path        string
	Line        int
	Fingerprint string
	Reason      string
}

// Policy picks the findings to fix without being asked.
type Policy struct {
	// MinSeverity is the least severe finding to fix: critical, error, warning, info or
	// nit. Empty means error.
	MinSeverity string
	// Classes limits the fix to these classes. Empty means every class.
	Classes []string
	// MaxFindings caps how many findings one pass fixes, most severe first. Zero means 5.
	MaxFindings int
	// MaxAttempts is how many times the model tries one set before it gives up. Zero
	// means 2.
	MaxAttempts int
	// UseModel lets the fix model handle a finding that has no suggestion to apply.
	UseModel bool
	// Agentic sends a finding that has no suggestion through a reviewer, an implementer and
	// a critic in place of the fix model: the reviewer judges whether the finding is real
	// and what a fix must satisfy, the implementer writes the change, and the critic, which
	// has not seen how it was made, must accept it before it is proposed. It needs UseModel
	// and does nothing without Deps.Roles.
	Agentic bool
	// VerifyCompleteness runs Deps.Roles.Critic after checks pass on a non-agentic model
	// fix so partial or symptom-only patches are sent back or rejected.
	VerifyCompleteness bool
	// EscalateToAgent hands non-declined findings that exhausted tryModel to the agentic
	// pipeline when Deps.Roles is complete. Findings the model explicitly declined are
	// never escalated.
	EscalateToAgent bool
	// MaxRounds is how many times the implementer and critic go round before the findings
	// are left unfixed. Zero means 2. At most 4.
	MaxRounds int
	// AddTests lets the implementer add one regression test to an existing test file. It
	// may add and never change a line that is there.
	AddTests bool
	// FixPartial lets a finding that an expert confirmed against part of its evidence be fixed.
	FixPartial bool
	// RequireChecks refuses to propose a change that the checks did not pass, or that no
	// check was run for. Unset is true for an automatic fix.
	RequireChecks *bool
}

func (p Policy) minSeverity() string {
	if p.MinSeverity == "" {
		return "error"
	}
	return p.MinSeverity
}

func (p Policy) maxFindings() int {
	if p.MaxFindings <= 0 {
		return 5
	}
	return p.MaxFindings
}

func (p Policy) maxAttempts() int {
	if p.MaxAttempts <= 0 {
		return 2
	}
	return p.MaxAttempts
}

func (p Policy) rounds() int {
	if p.MaxRounds <= 0 {
		return 2
	}
	return p.MaxRounds
}

// ChecksRequired is whether an unverified change may not be proposed.
func (p Policy) ChecksRequired() bool { return p.RequireChecks == nil || *p.RequireChecks }

// rank orders severities. An unknown one is below every known one, and is refused: a
// finding whose severity cannot be read is not one to change code for.
func rank(sev string) int {
	switch strings.ToLower(sev) {
	case "critical":
		return 4
	case "error":
		return 3
	case "warning":
		return 2
	case "info":
		return 1
	case "nit":
		return 0
	}
	return -1
}

// Validate refuses a policy that names a severity that does not exist.
func (p Policy) Validate() error {
	if rank(p.minSeverity()) < 0 {
		return fmt.Errorf("min_severity %q is not critical, error, warning, info or nit", p.MinSeverity)
	}
	if p.MaxFindings < 0 || p.MaxAttempts < 0 || p.MaxAttempts > 5 {
		return fmt.Errorf("max_findings must not be negative and max_attempts must be from 0 to 5")
	}
	if p.MaxRounds < 0 || p.MaxRounds > 4 {
		return fmt.Errorf("max_rounds must be from 0 to 4")
	}
	return nil
}

// Select chooses what to fix and says why it left the rest. Every comment it is given
// is in one of the two results, so a pass that fixes nothing can say why.
func (p Policy) Select(comments []Comment) ([]Candidate, []Skip) {
	var chosen []Candidate
	var skipped []Skip
	skip := func(c Comment, why string) {
		skipped = append(skipped, Skip{Path: c.Path, Line: c.Line, Fingerprint: c.Fingerprint, Reason: why})
	}
	seen := map[string]bool{}
	floor := rank(p.minSeverity())
	classes := map[string]bool{}
	for _, c := range p.Classes {
		classes[strings.ToLower(c)] = true
	}
	for _, c := range comments {
		key := c.Fingerprint
		if key == "" {
			key = fmt.Sprintf("%s:%d", c.Path, c.Line)
		}
		switch {
		case c.Path == "" || c.Line <= 0:
			skip(c, "the forge no longer places it on the diff")
		case seen[key]:
			skip(c, "a duplicate of a finding already considered")
		case c.Unsettled:
			skip(c, "a check could not decide about it, so it is not settled")
		case c.Partial && !p.FixPartial:
			skip(c, "an expert confirmed it against part of the evidence, and review.autofix.fix_partial is off")
		case rank(c.Severity) < 0:
			skip(c, "its severity is unknown")
		case rank(c.Severity) < floor:
			skip(c, fmt.Sprintf("%s is below the minimum of %s", strings.ToLower(c.Severity), p.minSeverity()))
		case len(classes) > 0 && !classes[strings.ToLower(c.Class)]:
			skip(c, fmt.Sprintf("class %q is not one this policy fixes", c.Class))
		default:
			seen[key] = true
			chosen = append(chosen, Candidate{
				Finding:  fix.Finding{Path: c.Path, Line: c.Line, Body: c.Body, Fingerprint: c.Fingerprint},
				Severity: strings.ToLower(c.Severity), Class: c.Class, StartLine: c.StartLine, Partial: c.Partial,
			})
		}
	}
	sort.SliceStable(chosen, func(i, j int) bool {
		a, b := chosen[i], chosen[j]
		if ra, rb := rank(a.Severity), rank(b.Severity); ra != rb {
			return ra > rb
		}
		if a.Finding.Path != b.Finding.Path {
			return a.Finding.Path < b.Finding.Path
		}
		return a.Finding.Line < b.Finding.Line
	})
	if limit := p.maxFindings(); len(chosen) > limit {
		for _, c := range chosen[limit:] {
			skipped = append(skipped, Skip{Path: c.Finding.Path, Line: c.Finding.Line, Fingerprint: c.Finding.Fingerprint, Reason: fmt.Sprintf("over the cap of %d findings a pass fixes", limit)})
		}
		chosen = chosen[:limit]
	}
	return chosen, skipped
}
