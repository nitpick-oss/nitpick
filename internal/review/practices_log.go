package review

// logPractices says why the engineering practices gate failed the run, so a red check
// names its cause. The gate exits 1 on a blocking finding whatever fail_on says, and
// until this the run printed nothing about it. Each blocking finding is one error line,
// or each problem that made the report untrustworthy. A run whose gate passed logs
// nothing here, since the findings it holds did not decide the exit.
//
// The values are log attributes and not part of the message: the handler quotes them, so
// a newline in a commit subject or file name cannot start a line of its own, which a CI
// log would read as a command when it begins with two colons.
func (e *Engine) logPractices(report *Report) {
	if report == nil || report.Practices == nil {
		return
	}
	switch report.Practices.ExitCode() {
	case 1:
		for _, b := range report.Practices.Blocking() {
			e.log().Error("engineering practices gate: blocking finding",
				"check", b.Check, "rule", b.Finding.Rule, "path", b.Finding.Target.ID, "line", b.Finding.Target.Line, "title", b.Finding.Title)
		}
	case 2:
		for _, p := range report.Practices.Problems() {
			e.log().Error("engineering practices gate: the report cannot be trusted", "problem", p)
		}
	}
}
