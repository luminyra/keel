// Package lines cuts the text that tools return to a model.
package lines

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxBytes caps the text a tool returns to the model.
const MaxBytes = 50 << 10

// Cut shortens a line to at most n bytes, at a rune boundary, marking
// the cut.
func Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "… [line truncated]"
}

// head joins lines into text of at most maxBytes, never cutting a
// line. It returns the text and how many lines it holds.
func head(lines []string, maxBytes int) (string, int) {
	var b strings.Builder
	for i, l := range lines {
		if b.Len()+len(l)+1 > maxBytes && i > 0 {
			return b.String(), i
		}
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String(), len(lines)
}

// Page applies offset and limit to entries and caps their text,
// returning the text and a note about what was left out, if anything.
func Page(entries []string, offset, limit int) string {
	total := len(entries)
	if offset > total {
		offset = total
	}
	entries = entries[offset:]
	limited := false
	if limit > 0 && len(entries) > limit {
		entries, limited = entries[:limit], true
	}
	text, n := head(entries, MaxBytes)
	shown := offset + n
	if n < len(entries) || limited {
		text += fmt.Sprintf("\n[Showing results %d-%d of %d. Use offset=%d to see more.]\n", offset+1, shown, total, shown)
	}
	return text
}
