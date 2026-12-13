package standards

import (
	"testing"
)

func probeResult(t *testing.T, rep Report, id string) Result {
	t.Helper()
	for _, r := range rep.Results {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("probe %q not found in report", id)
	return Result{}
}

func TestSkipPathAlwaysSkipsVendorNodeModulesAndGit(t *testing.T) {
	for _, p := range []string{"vendor/a/b.go", "sub/node_modules/pkg/index.js", ".git/config"} {
		if !skipPath(p, nil) {
			t.Errorf("skipPath(%q, nil) = false, want true", p)
		}
	}
	if skipPath("internal/app/main.go", nil) {
		t.Error("skipPath skipped regular source path")
	}
}

func TestLanguageProbesAvoidDunderCallsPropertyAccessAndCatchJavaRecords(t *testing.T) {
	py := `def good_fn():
    super().__init__()
    return x.__eq__(y)
`
	r := probeResult(t, Measure([]File{{Path: "a.py", Src: []byte(py)}}, Options{}), "python-function-snake-case")
	if r.Total != 1 {
		t.Errorf("python-function-snake-case total = %d, want 1 (dunder calls must not inflate sites)", r.Total)
	}

	rb := "class GoodClass\n  def f(obj)\n    c = obj.class\n    result = handle(c)\n    m = obj.module\n    other = m\n  end\nend\n"
	r = probeResult(t, Measure([]File{{Path: "a.rb", Src: []byte(rb)}}, Options{}), "ruby-type-pascal-case")
	if r.Total != 1 || r.Conforming != 1 {
		t.Errorf("ruby-type-pascal-case = %d/%d, want 1/1 (obj.class/obj.module must not match)", r.Conforming, r.Total)
	}

	js := "class GoodWidget {}\nconst c = el.class\nfoo()\n"
	r = probeResult(t, Measure([]File{{Path: "a.js", Src: []byte(js)}}, Options{}), "javascript-class-pascal-case")
	if r.Total != 1 || r.Conforming != 1 {
		t.Errorf("javascript-class-pascal-case = %d/%d, want 1/1 (el.class must not match)", r.Conforming, r.Total)
	}

	java := "class Outer {\n    @Deprecated public record User(String name) {}\n    final record pair(int a, int b) {}\n}\n"
	r = probeResult(t, Measure([]File{{Path: "A.java", Src: []byte(java)}}, Options{}), "java-type-pascal-case")
	if r.Total != 3 || r.Conforming != 2 {
		t.Errorf("java-type-pascal-case = %d/%d, want 2/3 (Outer, User conforming; pair non-conforming)", r.Conforming, r.Total)
	}
}

func TestBandHandlesLowSharesAndSmallSiteCountsAccurately(t *testing.T) {
	low := band(Result{Conforming: 72, Total: 100})
	if low != "70%+ of 100+ places" {
		t.Errorf("band(72/100) = %q, want 70%%+ of 100+ places", low)
	}
	small := band(Result{Conforming: 7, Total: 7})
	if small != "every site of 7 places" {
		t.Errorf("band(7/7) = %q, want every site of 7 places", small)
	}
}
