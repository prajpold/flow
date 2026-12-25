package trust

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ParseJSONC czyta devcontainer.json, czyli JSON z komentarzami i przecinkami
// na końcu list.
func ParseJSONC(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(stripJSONC(data)))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("dodatkowa treść po końcu JSON")
	}
	if out == nil {
		return nil, fmt.Errorf("to nie jest obiekt JSON")
	}
	return out, nil
}

func stripJSONC(data []byte) []byte {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var out []byte
	comma := -1 // pozycja przecinka, po którym były dotąd tylko odstępy
	for i := 0; i < len(data); {
		switch c := data[i]; {
		case c == '"':
			end := i + 1
			for end < len(data) && data[end] != '"' {
				if data[end] == '\\' {
					end++
				}
				end++
			}
			end = min(end+1, len(data))
			out = append(out, data[i:end]...)
			i, comma = end, -1
		case bytes.HasPrefix(data[i:], []byte("//")):
			if n := bytes.IndexByte(data[i:], '\n'); n >= 0 {
				i += n
			} else {
				i = len(data)
			}
		case bytes.HasPrefix(data[i:], []byte("/*")):
			n := bytes.Index(data[i+2:], []byte("*/"))
			if n < 0 {
				// Niedomknięty komentarz to błąd, zgłosi go dekoder.
				return append(out, data[i:]...)
			}
			out = append(out, ' ')
			i += n + 4
		default:
			if (c == '}' || c == ']') && comma >= 0 {
				out[comma] = ' '
			}
			switch c {
			case ' ', '\t', '\r', '\n':
			case ',':
				comma = len(out)
			default:
				comma = -1
			}
			out = append(out, c)
			i++
		}
	}
	return out
}
