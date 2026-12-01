package autofix

import (
	"fmt"
	"strings"
	"testing"
)

func guardFor(t *testing.T, g Guards, before, after map[string]string) *Violation {
	t.Helper()
	return g.Check(before, after)
}

func TestAnEditToAGuardedPathIsRefusedWhateverItSays(t *testing.T) {
	for _, p := range []string{
		".github/workflows/ci.yml", ".github/CODEOWNERS", ".git/config", ".nitpick.yaml", ".nitpick/learnings/x.md",
		".env", "config/.env", ".env.production", "certs/server.pem", "deploy/tls.key", "home/id_rsa", "id_ed25519.pub",
		".npmrc", "go.sum", "web/package-lock.json", "yarn.lock", "sub/Cargo.lock",
	} {
		before := map[string]string{p: "old\n"}
		v := guardFor(t, DefaultGuards(), before, map[string]string{p: "new\n"})
		if v == nil || v.Guard != "denied" {
			t.Errorf("%s: %v, want the denied guard", p, v)
		}
	}
	for _, p := range []string{"main.go", "internal/auth/session.go", "docs/github.md", "src/envelope.ts", "keys.go", "README.md"} {
		before := map[string]string{p: "old\n"}
		if v := guardFor(t, DefaultGuards(), before, map[string]string{p: "new\n"}); v != nil {
			t.Errorf("%s was refused: %v", p, v)
		}
	}
}

func TestTheOperatorsDeniedPathsAddToTheBuiltInOnes(t *testing.T) {
	g := DefaultGuards()
	g.DeniedPaths = []string{"migrations", "internal/billing/*.go"}
	for p, want := range map[string]bool{"db/migrations/001.sql": true, "internal/billing/charge.go": true, "internal/billing/sub/x.go": false, "main.go": false} {
		v := guardFor(t, g, map[string]string{p: "a\n"}, map[string]string{p: "b\n"})
		if (v != nil) != want {
			t.Errorf("%s refused = %v, want %v", p, v != nil, want)
		}
	}
	if v := guardFor(t, g, map[string]string{".github/x": "a"}, map[string]string{".github/x": "b"}); v == nil {
		t.Error("an operator list removed a built-in denial")
	}
}

func TestAPathThatIsNotACleanRelativeOneIsRefused(t *testing.T) {
	for _, p := range []string{"../x.go", "a/../../x.go", "/etc/passwd", "a//b.go", "a/./b.go", `a\b.go`, "./x.go", "a/"} {
		before := map[string]string{p: "a\n"}
		if v := guardFor(t, DefaultGuards(), before, map[string]string{p: "b\n"}); v == nil {
			t.Errorf("%q was accepted", p)
		}
	}
}

func TestAnEditThatCreatesAFileIsRefusedUnlessAllowed(t *testing.T) {
	after := map[string]string{"new.go": "package x\n"}
	if v := guardFor(t, DefaultGuards(), map[string]string{}, after); v == nil || v.Guard != "create" {
		t.Errorf("creating a file: %v, want the create guard", v)
	}
	g := DefaultGuards()
	g.AllowCreate = true
	if v := guardFor(t, g, map[string]string{}, after); v != nil {
		t.Errorf("creating with AllowCreate: %v", v)
	}
}

func TestAnUnchangedFileIsNotAnEdit(t *testing.T) {
	g := DefaultGuards()
	g.MaxFiles = 1
	before := map[string]string{"a.go": "x\n", "b.go": "y\n", ".github/w.yml": "z\n"}
	after := map[string]string{"a.go": "X\n", "b.go": "y\n", ".github/w.yml": "z\n"}
	if v := guardFor(t, g, before, after); v != nil {
		t.Errorf("only a.go changed, but %v", v)
	}
	if v := guardFor(t, g, before, before); v != nil {
		t.Errorf("no change at all: %v", v)
	}
}

func TestTooManyFilesTooBigAFileOrTooManyChangedLinesIsRefused(t *testing.T) {
	g := Guards{MaxFiles: 2, MaxFileBytes: 100, MaxChangedLines: 6}
	three := map[string]string{"a.go": "1\n", "b.go": "1\n", "c.go": "1\n"}
	changed := map[string]string{"a.go": "2\n", "b.go": "2\n", "c.go": "2\n"}
	if v := guardFor(t, g, three, changed); v == nil || v.Guard != "files" {
		t.Errorf("three files: %v", v)
	}
	if v := guardFor(t, g, map[string]string{"a.go": "1\n"}, map[string]string{"a.go": strings.Repeat("x", 101)}); v == nil || v.Guard != "size" {
		t.Errorf("a 101 byte file: %v", v)
	}
	many := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "line %d\n", i)
		}
		return b.String()
	}
	g = Guards{MaxChangedLines: 6}
	if v := guardFor(t, g, map[string]string{"a.go": many(50)}, map[string]string{"a.go": strings.Replace(many(50), "line 7\n", "changed 7\n", 1)}); v != nil {
		t.Errorf("one line changed (2 in the diff): %v", v)
	}
	if v := guardFor(t, g, map[string]string{"a.go": many(50)}, map[string]string{"a.go": many(50) + many(10)}); v == nil || v.Guard != "lines" {
		t.Errorf("ten added lines past a limit of six: %v", v)
	}
	// The limit counts the whole proposal, not each file.
	two := map[string]string{"a.go": many(10), "b.go": many(10)}
	edited := map[string]string{"a.go": strings.Replace(many(10), "line 1\n", "x\n", 1) + "extra\n", "b.go": strings.Replace(many(10), "line 2\n", "y\n", 1) + "more\n"}
	if v := guardFor(t, Guards{MaxChangedLines: 5}, two, edited); v == nil || v.Guard != "lines" {
		t.Errorf("two files of three changed lines each, past a total of five: %v", v)
	}
}

func TestTheChangedLineCountIsTheRealEditDistance(t *testing.T) {
	for name, tc := range map[string]struct {
		a, b string
		want int
	}{
		"same":            {"a\nb\n", "a\nb\n", 0},
		"one replaced":    {"a\nb\nc\n", "a\nX\nc\n", 2},
		"one added":       {"a\nc\n", "a\nb\nc\n", 1},
		"one removed":     {"a\nb\nc\n", "a\nc\n", 1},
		"reordered":       {"a\nb\n", "b\na\n", 2},
		"all new":         {"a\nb\n", "x\ny\nz\n", 5},
		"empty to some":   {"", "a\nb\n", 2},
		"some to empty":   {"a\nb\n", "", 2},
		"a newline added": {"a\nb", "a\nb\n", 2},
	} {
		got, over := changedLines(tc.a, tc.b, 0)
		if got != tc.want || over {
			t.Errorf("%s: %d (over %v), want %d", name, got, over, tc.want)
		}
	}
	if _, over := changedLines(strings.Repeat("a\n", 1000), strings.Repeat("b\n", 1000), 10); !over {
		t.Error("a rewrite of a thousand lines was not stopped at a budget of ten")
	}
}

func TestAnEditThatAddsACredentialIsRefusedAndOneThatKeepsAnExistingOneIsNot(t *testing.T) {
	secret := `password = "Zq8!vN2$kT9#mR4@xL7&pW3^"` + "\n"
	before := map[string]string{"cfg.go": "x := 1\n"}
	after := map[string]string{"cfg.go": "x := 1\n" + secret}
	if v := guardFor(t, DefaultGuards(), before, after); v == nil || v.Guard != "secret" {
		t.Errorf("an added credential: %v", v)
	}
	// A credential that was already there and is left alone is not this edit's to refuse.
	had := map[string]string{"cfg.go": secret + "x := 1\n"}
	if v := guardFor(t, DefaultGuards(), had, map[string]string{"cfg.go": secret + "x := 2\n"}); v != nil {
		t.Errorf("an existing credential left in place: %v", v)
	}
	// A credential-looking string moved to another line is added again.
	if v := guardFor(t, DefaultGuards(), had, map[string]string{"cfg.go": "x := 1\n" + secret + secret}); v == nil {
		t.Error("a second copy of a credential was accepted")
	}
}

func TestContentThatIsNotTextIsRefused(t *testing.T) {
	before := map[string]string{"a.go": "x\n"}
	for name, after := range map[string]string{"nul": "a\x00b\n", "invalid utf-8": "a\xff\xfe\n"} {
		if v := guardFor(t, DefaultGuards(), before, map[string]string{"a.go": after}); v == nil || v.Guard != "content" {
			t.Errorf("%s: %v", name, v)
		}
	}
}

func TestTestFilesAreRecognisedByTheConventionsOfTheCommonLanguages(t *testing.T) {
	for _, p := range []string{"a/b_test.go", "src/test_util.py", "web/x.test.ts", "web/x.spec.js", "spec/models/user_spec.rb",
		"app/src/test/java/FooTest.java", "tests/helpers.py", "pkg/__tests__/a.js", "Bar/BarTests.cs"} {
		if !isTestPath(p) {
			t.Errorf("%q was not taken for a test file", p)
		}
	}
	for _, p := range []string{"a/b.go", "src/util.py", "contest/x.go", "internal/latest.go", "docs/testing.md", "src/attestation.go"} {
		if isTestPath(p) {
			t.Errorf("%q was taken for a test file", p)
		}
	}
}

func TestOnlyAnInsertionIsAnAdditionAndAChangeARemovalOrAReorderingIsNot(t *testing.T) {
	old := "func A() {\n\tcheck(1)\n}\n\nfunc B() {\n\tcheck(2)\n}\n"
	for name, tc := range map[string]struct {
		new  string
		want bool
	}{
		"nothing changed":                     {old, true},
		"a function added at the end":         {old + "\nfunc C() {\n\tcheck(3)\n}\n", true},
		"a function added in the middle":      {"func A() {\n\tcheck(1)\n}\n\nfunc X() {\n}\n\nfunc B() {\n\tcheck(2)\n}\n", true},
		"added without a final newline":       {strings.TrimSuffix(old, "\n") + "\nfunc C() {}", true},
		"an assertion removed":                {strings.Replace(old, "\tcheck(2)\n", "", 1), false},
		"an assertion weakened":               {strings.Replace(old, "check(2)", "check(0)", 1), false},
		"an assertion replaced and one added": {strings.Replace(old, "\tcheck(2)\n", "\tcheck(9)\n", 1) + "\nfunc C() {}\n", false},
		"two functions swapped":               {"func B() {\n\tcheck(2)\n}\n\nfunc A() {\n\tcheck(1)\n}\n", false},
		"a whole test removed":                {"func A() {\n\tcheck(1)\n}\n", false},
		"indentation changed":                 {strings.Replace(old, "\tcheck(2)", "    check(2)", 1), false},
	} {
		if got := onlyAdditions(old, tc.new); got != tc.want {
			t.Errorf("%s: onlyAdditions = %v, want %v", name, got, tc.want)
		}
	}
}

func TestATestThatNeedsANewImportMayRewriteTheImportListWithoutWeakeningAnything(t *testing.T) {
	goOld := "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tcheck(1)\n}\n"
	goNew := "package p\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestA(t *testing.T) {\n\tcheck(1)\n}\n\nfunc TestB(t *testing.T) {\n\t_ = time.Second\n}\n"
	pyOld := "import os\n\ndef test_a():\n    assert os.sep\n"
	pyNew := "import os\nimport time\n\ndef test_a():\n    assert os.sep\n\ndef test_b():\n    assert time.time()\n"
	jsOld := "const a = require('a')\ntest('x', () => {\n  expect(a).toBe(1)\n})\n"
	jsNew := "const a = require('a')\nconst b = require('b')\ntest('x', () => {\n  expect(a).toBe(1)\n})\n\ntest('y', () => {\n  expect(b).toBe(2)\n})\n"
	for name, tc := range map[string][2]string{"go": {goOld, goNew}, "python": {pyOld, pyNew}, "javascript": {jsOld, jsNew}} {
		if !onlyAdditions(tc[0], tc[1]) {
			t.Errorf("%s: adding a test that needs a new import was refused", name)
		}
	}
	// An import line that is edited in place, in each language's own form.
	body := "\nfn a() {\n    assert_eq!(1, 1);\n}\n"
	for name, tc := range map[string][2]string{
		"rust":       {"use std::fmt;\n" + body, "use std::{fmt, time};\n" + body + "\nfn b() {\n    let _ = time::Duration::ZERO;\n}\n"},
		"python":     {"from os import path\n\ndef test_a():\n    assert path\n", "from os import path, sep\n\ndef test_a():\n    assert path\n\ndef test_b():\n    assert sep\n"},
		"csharp":     {"using System;\n\nclass T {\n    void A() { Assert(1); }\n}\n", "using System;\nusing System.Linq;\n\nclass T {\n    void A() { Assert(1); }\n    void B() { Assert(2); }\n}\n"},
		"c":          {"#include <stdio.h>\n\nvoid a() {\n    check(1);\n}\n", "#include <stdio.h>\n#include <string.h>\n\nvoid a() {\n    check(1);\n}\n\nvoid b() {\n    check(2);\n}\n"},
		"javascript": {"import a from 'a'\ntest('x', () => {\n  expect(a).toBe(1)\n})\n", "import a, { b } from 'a'\ntest('x', () => {\n  expect(a).toBe(1)\n})\n\ntest('y', () => {\n  expect(b).toBe(2)\n})\n"},
	} {
		if !onlyAdditions(tc[0], tc[1]) {
			t.Errorf("%s: editing an import line for a new test was refused", name)
		}
	}
	// A Go block import that gains a line keeps every line it had.
	block := "package p\n\nimport (\n\t\"testing\"\n)\n\nfunc TestA(t *testing.T) {\n\tcheck(1)\n}\n"
	if !onlyAdditions(block, strings.Replace(block, "\t\"testing\"\n", "\t\"testing\"\n\t\"time\"\n", 1)+"\nfunc TestB(t *testing.T) {\n\t_ = time.Second\n}\n") {
		t.Error("adding an import to a Go import block was refused")
	}
	// Rewriting the imports does not license touching what the file checks.
	if onlyAdditions(goOld, strings.Replace(goNew, "check(1)", "check(0)", 1)) {
		t.Error("a weakened assertion was allowed because the imports changed too")
	}
	// A line that only looks like an import is still a line.
	if onlyAdditions("func A() {\n\tuse(1)\n}\n", "func A() {\n}\n") {
		t.Error("removing a call named use was taken for removing an import")
	}
}

func TestTheImplementerMayAddToATestFileButNotWeakenOneAndMayNotWhenTestsAreOff(t *testing.T) {
	g := DefaultGuards()
	before := map[string]string{"a.go": "x\n", "a_test.go": "func TestA() {\n\tcheck(1)\n}\n"}
	added := map[string]string{"a.go": "y\n", "a_test.go": before["a_test.go"] + "\nfunc TestB() {\n\tcheck(2)\n}\n"}
	if v := g.CheckTestEdits(before, added, true); v != nil {
		t.Errorf("an added test was refused: %v", v)
	}
	if v := g.CheckTestEdits(before, added, false); v == nil || v.Guard != "tests" || v.Path != "a_test.go" {
		t.Errorf("with tests off an edit to a test file was allowed: %v", v)
	}
	weakened := map[string]string{"a.go": "y\n", "a_test.go": "func TestA() {\n}\n"}
	if v := g.CheckTestEdits(before, weakened, true); v == nil || v.Guard != "tests" {
		t.Errorf("a weakened test was allowed: %v", v)
	}
	sourceOnly := map[string]string{"a.go": "y\n", "a_test.go": before["a_test.go"]}
	if v := g.CheckTestEdits(before, sourceOnly, false); v != nil {
		t.Errorf("a change to source alone was refused by the test rule: %v", v)
	}
	// What the implementer changed is the whole question: a test line a suggestion
	// already changed is not the implementer's.
	if v := g.CheckTestEdits(weakened, weakened, true); v != nil {
		t.Errorf("an unchanged test file was refused: %v", v)
	}
}

func TestALongTestNameIsNotACredentialInATestFileButARandomStringStillIs(t *testing.T) {
	g := DefaultGuards()
	name := "func TestWritingAKeyAgainKeepsItFromBeingEvicted(t *testing.T) {\n}\n"
	if len(strings.Fields(name)[1]) < 40 {
		t.Fatal("the test name is not long enough to reach the entropy rule")
	}
	if v := g.Check(map[string]string{"c_test.go": "package c\n"}, map[string]string{"c_test.go": "package c\n\n" + name}); v != nil {
		t.Errorf("a long test name was refused in a test file: %v", v)
	}
	// The same line in a source file is still read as a credential: the rule is narrowed
	// to test files, where the names are written to be long.
	if v := g.Check(map[string]string{"c.go": "package c\n"}, map[string]string{"c.go": "package c\n\n" + name}); v == nil || v.Guard != "secret" {
		t.Errorf("a long identifier in a source file was allowed: %v", v)
	}
	random := `	token := "kJhGfDsAqWeRtYuIoPlKjHgFdSaZxCvBnMqWeRtYuIoP"` + "\n"
	if v := g.Check(map[string]string{"c_test.go": "package c\n"}, map[string]string{"c_test.go": "package c\n" + random}); v == nil || v.Guard != "secret" {
		t.Errorf("a random mixed-case string in a test file was allowed: %v", v)
	}
	withDigits := "	k := \"TestWritingAKeyAgainKeepsItFromBeingEvicted0123456789abcdef\"\n"
	if v := g.Check(map[string]string{"c_test.go": "package c\n"}, map[string]string{"c_test.go": "package c\n" + withDigits}); v == nil || v.Guard != "secret" {
		t.Errorf("a token with digits in a test file was allowed: %v", v)
	}
}

func TestCamelCasedTellsWordsRunTogetherFromRandomLetters(t *testing.T) {
	for tok, want := range map[string]bool{
		"TestWritingAKeyAgainKeepsItFromBeingEvicted":  true,
		"TestAFailureLeavesNoGoroutinesBehindNow":      true,
		"kJhGfDsAqWeRtYuIoPlKjHgFdSaZxCvBnMqWeRtYuIoP": false,
		"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijkl":       false,
	} {
		if got := nameLike(tok); got != want {
			t.Errorf("nameLike(%q) = %v, want %v", tok, got, want)
		}
	}
}

func TestATestNameWithUnderscoresIsNotACredentialButARandomStringWithThemStillIs(t *testing.T) {
	g := DefaultGuards()
	before := map[string]string{"cron/parse_test.go": "package cron\n"}
	// The name a model wrote for a regression test in a benchmark run, refused as a credential.
	name := "func TestParseWeekdayField_MixedCaseName(t *testing.T) {\n}\n"
	if v := g.Check(before, map[string]string{"cron/parse_test.go": "package cron\n\n" + name}); v != nil {
		t.Errorf("a test name with an underscore was refused: %v", v)
	}
	for label, line := range map[string]string{
		"a random mixed-case token": "\ttoken := \"kJhGf_DsAqWeRtYuIoP_lKjHgFdSaZxCvBnMqWe\"\n",
		"a name with many digits":   "\tid := \"Test_Writing_A_Key_Again_0123456789_0123456789\"\n",
		"a long hex digest":         "\tsum := \"3f786850e387550fdab836ed7e6dc881de23001b\"\n",
	} {
		if v := g.Check(before, map[string]string{"cron/parse_test.go": "package cron\n" + line}); v == nil || v.Guard != "secret" {
			t.Errorf("%s in a test file was allowed: %v", label, v)
		}
	}
	// The same name in a source file is not given the test-file allowance.
	if v := g.Check(map[string]string{"cron/parse.go": "package cron\n"}, map[string]string{"cron/parse.go": "package cron\n\n" + name}); v == nil || v.Guard != "secret" {
		t.Errorf("a long name in a source file was allowed: %v", v)
	}
}

func TestALabelAssignedACallInATestFileIsNotACredentialButALiteralStillIs(t *testing.T) {
	g := DefaultGuards()
	before := map[string]string{"billing/store_test.go": "package billing\n"}
	// The line a model wrote for a path traversal test in a benchmark run, refused as a credential.
	for label, line := range map[string]string{
		"a path built by a call":   "\tsecret := filepath.Join(root, \"secret\", \"stmt\")\n",
		"a value read by a method": "\tpassword = cfg.Lookup(\"db\")\n",
	} {
		if v := g.Check(before, map[string]string{"billing/store_test.go": "package billing\n\nfunc f() {\n" + line + "}\n"}); v != nil {
			t.Errorf("%s in a test file was refused: %v", label, v)
		}
	}
	for label, line := range map[string]string{
		"a quoted secret":          "\tsecret := \"s3cr3t-value-here\"\n",
		"an api key in a constant": "\tconst apiKey = \"not-a-real-key\"\n",
		// Split so a push scanner does not take the fixture for a real key.
		"a live key inside a call": "\tsecret := strings.TrimSpace(\"sk_" + "live_51HfAKExQ9vR2LmZp7TnB4wYcD8sKeJ\")\n",
	} {
		if v := g.Check(before, map[string]string{"billing/store_test.go": "package billing\n\nfunc f() {\n" + line + "}\n"}); v == nil || v.Guard != "secret" {
			t.Errorf("%s in a test file was allowed: %v", label, v)
		}
	}
	// A source file does not get the test-file allowance.
	src := map[string]string{"billing/store.go": "package billing\n\nfunc f() {\n\tsecret := filepath.Join(root, \"secret\", \"stmt\")\n}\n"}
	if v := g.Check(map[string]string{"billing/store.go": "package billing\n"}, src); v == nil || v.Guard != "secret" {
		t.Errorf("a labelled call in a source file was allowed: %v", v)
	}
}
