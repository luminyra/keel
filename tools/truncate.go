package tools

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Output limits shared by the file tools.
const (
	// maxOutputBytes caps the text a tool returns to the model.
	maxOutputBytes = 50 << 10
	// maxLineBytes caps one line of file content.
	maxLineBytes = 2000
)

// cutLine shortens a line to at most n bytes, at a rune boundary, marking
// the cut.
func cutLine(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "… [line truncated]"
}

// headLines joins lines into text of at most maxBytes, never cutting a
// line. It returns the text and how many lines it holds.
func headLines(lines []string, maxBytes int) (string, int) {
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

// paginate applies offset and limit to entries and caps their text,
// returning the text and a note about what was left out, if anything.
func paginate(entries []string, offset, limit int) string {
	total := len(entries)
	if offset > total {
		offset = total
	}
	entries = entries[offset:]
	limited := false
	if limit > 0 && len(entries) > limit {
		entries, limited = entries[:limit], true
	}
	text, n := headLines(entries, maxOutputBytes)
	shown := offset + n
	if n < len(entries) || limited {
		text += fmt.Sprintf("\n[Showing results %d-%d of %d. Use offset=%d to see more.]\n", offset+1, shown, total, shown)
	}
	return text
}
