package termtext

import (
	"strings"
	"testing"
)

var cases = map[string][2]string{
	"plain text":         {"naïve\tcafé 🙂\n", "naïve\tcafé 🙂\n"},
	"colors":             {"\x1b[1;31merror\x1b[0m", "error"},
	"window title BEL":   {"a\x1b]0;title\x07b", "ab"},
	"clipboard ST":       {"a\x1b]52;c;ZXZpbA==\x1b\\b", "ab"},
	"DCS":                {"a\x1bPq#0\x1b\\b", "ab"},
	"character set":      {"a\x1b(Bb\x1bcd", "abd"},
	"C1 in UTF-8":        {"a\u009b31mb\u009d0;x\u009cc", "abc"},
	"raw C1 byte":        {"a\x9b31m", "a\ufffd31m"},
	"line overwrite":     {"FAIL\rPASS\r\n", "FAIL\nPASS\n"},
	"backspace and bell": {"a\b\ab\x7f", "ab"},
	"reversed direction": {"a\u202eb\u2066c", "abc"},
	"unclosed OSC":       {"a\x1b]0;x\nvisible", "a\nvisible"},
	"ESC in OSC":         {"\x1b]0;x\x1b[31mb", "b"},
	"truncated CSI":      {"\x1b[3\nb", "\nb"},
}

func TestStrip(t *testing.T) {
	for name, c := range cases {
		if got := Strip(c[0]); got != c[1] {
			t.Errorf("%s: %q, want %q", name, got, c[1])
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
			t.Errorf("%s: %q, want %q", name, b.String(), c[1])
		}
	}
}
