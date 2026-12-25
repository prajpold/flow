package termtext

import (
	"strings"
	"testing"
)

var cases = map[string][2]string{
	"zwykły tekst":       {"zażółć\tgęślą 🙂\n", "zażółć\tgęślą 🙂\n"},
	"kolory":             {"\x1b[1;31mbłąd\x1b[0m", "błąd"},
	"tytuł okna BEL":     {"a\x1b]0;tytuł\x07b", "ab"},
	"schowek ST":         {"a\x1b]52;c;ZXZpbA==\x1b\\b", "ab"},
	"DCS":                {"a\x1bPq#0\x1b\\b", "ab"},
	"zestaw znaków":      {"a\x1b(Bb\x1bcd", "abd"},
	"C1 w UTF-8":         {"a\u009b31mb\u009d0;x\u009cc", "abc"},
	"surowy bajt C1":     {"a\x9b31m", "a\ufffd31m"},
	"nadpisanie linii":   {"FAIL\rPASS\r\n", "FAIL\nPASS\n"},
	"cofanie i dzwonek":  {"a\b\ab\x7f", "ab"},
	"odwrócony kierunek": {"a\u202eb\u2066c", "abc"},
	"niedomknięty OSC":   {"a\x1b]0;x\nwidać", "a\nwidać"},
	"ESC w OSC":          {"\x1b]0;x\x1b[31mb", "b"},
	"urwany CSI":         {"\x1b[3\nb", "\nb"},
}

func TestStrip(t *testing.T) {
	for name, c := range cases {
		if got := Strip(c[0]); got != c[1] {
			t.Errorf("%s: %q, chcę %q", name, got, c[1])
		}
	}
}

func TestWriterSplitAnywhere(t *testing.T) {
	for name, c := range cases {
		var b strings.Builder
		w := NewWriter(&b)
		for i := range len(c[0]) {
			w.Write([]byte{c[0][i]})
		}
		if b.String() != c[1] {
			t.Errorf("%s: %q, chcę %q", name, b.String(), c[1])
		}
	}
}
