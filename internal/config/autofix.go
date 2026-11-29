package config

import (
	"fmt"
	"strings"
)

// Autofix lets findings that a review published be fixed without anyone asking. It is
// off by default. Turning it on is a decision to let a workflow write a branch and open a
// draft pull request, so it has the narrowest scope that does something: only findings
// of the severity and class named below, a handful at a time, only changes that pass the
// configured checks, and never a pull request from a fork.
type Autofix struct {
	// Enabled lets `nitpick autofix` run. Off, the command refuses.
	Enabled bool `yaml:"enabled"`

	// MinSeverity is the least severe finding that is fixed: critical, error, warning,
	// info or nit. Empty means error.
	MinSeverity string `yaml:"min_severity"`

	// Classes limits the fix to findings of these classes, such as correctness or security.
	// Empty means every class.
	Classes []string `yaml:"classes"`

	// MaxFindings caps how many findings one pass fixes, most severe first. Zero means 5.
	MaxFindings int `yaml:"max_findings"`

	// UseModel lets the models.fix model handle a finding that carries no suggestion to
	// apply. Off, only the exact replacement a finding publishes is applied, and no model
	// is called.
	UseModel bool `yaml:"use_model"`

	// MaxAttempts is how many times the model tries one set of findings, given what the
	// checks printed after a failure. Zero means 2. At most 5.
	MaxAttempts int `yaml:"max_attempts"`

	// RequireChecks refuses to propose a change that the checks did not pass, or that no
	// check was run for. Unset means true: an automatic fix is proposed only when
	// execution.checks ran and passed. Set it to false to propose changes that were
	// never run, which the pull request then says plainly.
	RequireChecks *bool `yaml:"require_checks"`

	// DeniedPaths are globs that no automatic fix may change, added to the built-in list
	// that covers workflows, the reviewer's own configuration, lock files, keys and
	// credentials.
	DeniedPaths []string `yaml:"denied_paths"`

	// MaxFiles bounds how many files one proposal changes. Zero means 10.
	MaxFiles int `yaml:"max_files"`

	// MaxChangedLines bounds the lines added and removed across a whole proposal. Zero
	// means 400.
	MaxChangedLines int `yaml:"max_changed_lines"`

	// MaxPerPullRequest bounds how many fix pull requests the reviewer opens for one
	// pull request, counting the branches it already made. Zero means 3.
	MaxPerPullRequest int `yaml:"max_per_pull_request"`
}

// severities are the names MinSeverity may take.
var autofixSeverities = map[string]bool{"critical": true, "error": true, "warning": true, "info": true, "nit": true}

func (a Autofix) validate() []error {
	var errs []error
	if sev := strings.ToLower(strings.TrimSpace(a.MinSeverity)); sev != "" && !autofixSeverities[sev] {
		errs = append(errs, fmt.Errorf("review.autofix.min_severity %q must be critical, error, warning, info or nit", a.MinSeverity))
	}
	for _, c := range a.Classes {
		if !knownClass(c) {
			errs = append(errs, fmt.Errorf("review.autofix.classes %q is not a finding class (one of %s); a class that matches nothing would fix nothing", c, classList()))
		}
	}
	if a.MaxFindings < 0 || a.MaxFiles < 0 || a.MaxChangedLines < 0 || a.MaxPerPullRequest < 0 {
		errs = append(errs, fmt.Errorf("review.autofix limits must not be negative"))
	}
	if a.MaxAttempts < 0 || a.MaxAttempts > 5 {
		errs = append(errs, fmt.Errorf("review.autofix.max_attempts must be from 0 to 5, got %d", a.MaxAttempts))
	}
	for _, g := range a.DeniedPaths {
		if strings.TrimSpace(g) == "" {
			errs = append(errs, fmt.Errorf("review.autofix.denied_paths has an empty entry, which would match nothing"))
		}
	}
	return errs
}

// PerPullRequest resolves the default cap on fix pull requests for one pull request.
func (a Autofix) PerPullRequest() int {
	if a.MaxPerPullRequest <= 0 {
		return 3
	}
	return a.MaxPerPullRequest
}

func knownClass(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, c := range Classes() {
		if string(c) == n {
			return true
		}
	}
	return false
}

func classList() string {
	names := make([]string, 0, len(Classes()))
	for _, c := range Classes() {
		names = append(names, string(c))
	}
	return strings.Join(names, ", ")
}
