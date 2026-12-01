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
		"a replacement that kept a tab":         {[]string{"\treturn a\n"}, "\treturn b\n"},
		"a replacement that kept some spaces":   {[]string{"\t\treturn a\n"}, "  return b\n"},
		"lines with no indentation to restore":  {[]string{"func f() {\n"}, "func g() {\n"},
		"nothing to replace with":               {[]string{"\treturn a\n"}, ""},
		"a replacement of only blank lines":     {[]string{"\treturn a\n"}, "\n"},
		"replaced lines that disagree entirely": {[]string{"\ta\n", "b\n"}, "c\n"},
		"no replaced lines known":               {nil, "return a\n"},
	} {
		if got := Restore(tc.replaced, tc.text); got != tc.text {
			t.Errorf("%s: Restore = %q, want it unchanged (%q)", name, got, tc.text)
		}
	}
}
