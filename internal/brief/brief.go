// Package brief keeps output short enough for a coding agent and says what it left out.
package brief

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// Fit keeps, in order, the entries whose JSON fits in budget bytes together and
// counts the others. An entry that is too long is passed over, so that one huge
// entry does not hide the small ones after it. The result is never nil.
func Fit[T any](items []T, budget int) (kept []T, omitted int) {
	kept = []T{}
	for _, it := range items {
		b, err := Marshal(it, "      ") // as deep as an entry is indented in a report
		if n := len(b) + len(",\n      "); err == nil && n <= budget {
			budget -= n
			kept = append(kept, it)
		} else {
			omitted++
		}
	}
	return kept, omitted
}

// Cut shortens s to about max bytes at a character boundary and says by how much.
func Cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return fmt.Sprintf("%s... (%d more bytes)", s[:n], len(s)-n)
}

// Marshal is json.MarshalIndent without the escapes meant for HTML, which turn
// every -> and & of a path into six bytes.
func Marshal(v any, prefix string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent(prefix, "  ")
	err := enc.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), err
}
