// Package termtext usuwa z tekstu sekwencje sterujące terminala. Logi i
// odpowiedzi agenta nie są zaufane: mogłyby zmienić tytuł okna, schowek albo
// nadpisać na ekranie to, co człowiek ma zatwierdzić.
package termtext

import (
	"io"
	"strings"
	"sync"
	"unicode/utf8"
)

const esc = 0x1b

type mode int

const (
	text      mode = iota
	escape         // po ESC
	escapeMid      // ESC i znaki pośrednie, na przykład ESC ( B
	csi            // ESC [ parametry
	str            // OSC, DCS, SOS, PM, APC: treść aż do BEL lub ST
	strEscape      // ESC wewnątrz str, może zaczynać ST
)

// Writer przepuszcza zwykły tekst, tabulatory i końce linii. Sekwencja może
// być podzielona między kilka wywołań Write. Błędów zapisu nie zwraca, bo
// zamknięty terminal nie może przerwać pracy silnika.
type Writer struct {
	mu      sync.Mutex
	w       io.Writer
	mode    mode
	cr      bool
	pending []byte // niepełny znak UTF-8
	out     []byte
}

func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, p...)
	w.out = w.out[:0]
	for len(w.pending) > 0 && utf8.FullRune(w.pending) {
		r, size := utf8.DecodeRune(w.pending)
		w.pending = w.pending[size:]
		w.step(r)
	}
	if len(w.out) > 0 {
		_, _ = w.w.Write(w.out)
	}
	return len(p), nil
}

// Strip czyści cały tekst naraz.
func Strip(s string) string {
	var b strings.Builder
	_, _ = NewWriter(&b).Write([]byte(s))
	return b.String()
}

func (w *Writer) step(r rune) {
	switch w.mode {
	case text:
		w.text(r)
	case escape, escapeMid:
		switch {
		case r >= 0x20 && r <= 0x2f:
			w.mode = escapeMid
		case w.mode == escape && r == '[':
			w.mode = csi
		case w.mode == escape && strings.ContainsRune("]PX^_", r):
			w.mode = str
		case r >= 0x30 && r <= 0x7e:
			w.mode = text
		default:
			w.text(r)
		}
	case csi:
		switch {
		case r >= 0x20 && r <= 0x3f:
		case r >= 0x40 && r <= 0x7e:
			w.mode = text
		default:
			w.text(r)
		}
	case str:
		switch r {
		case 0x07, 0x9c:
			w.mode = text
		case esc:
			w.mode = strEscape
		case '\n':
			// Niedomknięta sekwencja nie może ukryć reszty logu.
			w.text(r)
		}
	case strEscape:
		if r == '\\' {
			w.mode = text
			return
		}
		w.mode = escape
		w.step(r)
	}
}

func (w *Writer) text(r rune) {
	w.mode = text
	switch {
	case r == esc:
		w.mode = escape
	case r == 0x9b:
		w.mode = csi
	case r == 0x90, r == 0x98, r >= 0x9d && r <= 0x9f:
		w.mode = str
	case r == '\r':
		// Sam powrót karetki nadpisałby linię, więc zamienia się w nową.
		w.cr = true
	case r < 0x20 && r != '\n' && r != '\t', r >= 0x7f && r <= 0x9f, bidi(r):
	default:
		if w.cr && r != '\n' {
			w.out = append(w.out, '\n')
		}
		w.cr = false
		w.out = utf8.AppendRune(w.out, r)
	}
}

// bidi: znaki zmieniające kierunek pisma potrafią pokazać tekst w innej
// kolejności, niż jest zapisany.
func bidi(r rune) bool {
	return r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}
