package indent

import "testing"

func TestRestoreGivesAnUnindentedReplacementTheIndentOfTheLinesItReplaces(t *testing.T) {
	for name, tc := range map[string]struct {
		replaced []string
		text     string
		want     string
	}{
		"a tab":                         {[]string{"\treturn a > b\n"}, "return a >= b\n", "\treturn a >= b\n"},
		"spaces":                        {[]string{"    return a > b\n"}, "return a >= b\n", "    return a >= b\n"},
		"a block keeps its own nesting": {[]string{"\tif x {\n", "\t\ty()\n", "\t}\n"}, "if x {\n\tz()\n}\n", "\tif x {\n\t\tz()\n\t}\n"},
		"CRLF lines":                    {[]string{"        return 1\r\n"}, "return 2\r\n", "        return 2\r\n"},
		"a blank line stays blank":      {[]string{"\ta()\n", "\tb()\n"}, "a()\n\nb()\n", "\ta()\n\n\tb()\n"},
	} {
		if got := Restore(tc.replaced, tc.text); got != tc.want {
			t.Errorf("%s: Restore = %q, want %q", name, got, tc.want)
		}
	}
}

func TestRestoreLeavesAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		replaced []string
		text     string
	}{
		"a replacement that kept a tab":                                          {[]string{"\treturn a\n"}, "\treturn b\n"},
		"a replacement that kept some spaces":                                    {[]string{"\t\treturn a\n"}, "  return b\n"},
		"lines with no indentation to restore":                                   {[]string{"func f() {\n"}, "func g() {\n"},
		"a first line that kept its indentation and two later lines at column 0": {[]string{"\t\ta\n"}, "\tb\nc\nd\n"},
		"nothing to replace with":                                                {[]string{"\treturn a\n"}, ""},
		"a replacement of only blank lines":                                      {[]string{"\treturn a\n"}, "\n"},
		"replaced lines that disagree entirely":                                  {[]string{"\ta\n", "b\n"}, "c\n"},
		// Only the first line was trimmed and the rest carry the file's indentation. Adding
		// the prefix everywhere would indent the rest twice.
		"a trimmed first line and absolute later lines": {[]string{"\t\tfoo(a)\n"}, "foo(a)\n\t\tbar(b)\n"},
		// Nothing says whether the later line is nested under the first or at the file's level.
		"a trimmed first line and a later line that may be nested": {[]string{"\t\tfoo\n"}, "foo\n\tbar\n"},
		// Restoring spaces in front of a tab would make a line that mixes them.
		"a prefix of spaces and a replacement that indents with a tab": {[]string{"    x = 1\n"}, "x = 1\n\ty = 2\n"},
		"a prefix of tabs and a replacement that indents with spaces":  {[]string{"\tx()\n"}, "if a {\n    y()\n}\n"},
		"no replaced lines known":                                      {nil, "return a\n"},
	} {
		if got := Restore(tc.replaced, tc.text); got != tc.text {
			t.Errorf("%s: Restore = %q, want it unchanged (%q)", name, got, tc.text)
		}
	}
}
