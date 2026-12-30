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

// Pager applies offset and limit to entries and caps their text at MaxBytes.
// It keeps only the text it will show, however many entries there are.
type Pager struct {
	// Offset is how many entries to skip, and Limit how many to show at
	// most. Zero is no limit.
	Offset, Limit int

	total, shown int
	full         bool
	text         strings.Builder
}

// Add adds an entry. It calls entry only for one that may be shown.
func (p *Pager) Add(entry func() string) {
	p.total++
	if p.full || p.total <= p.Offset {
		return
	}
	if p.Limit > 0 && p.shown == p.Limit {
		p.full = true
		return
	}
	e := entry()
	if p.shown > 0 && p.text.Len()+len(e)+1 > MaxBytes {
		p.full = true
		return
	}
	p.text.WriteString(e)
	p.text.WriteByte('\n')
	p.shown++
}

// Len returns how many entries were added.
func (p *Pager) Len() int { return p.total }

// Text returns the entries to show and a note about what was left out after
// them, if anything.
func (p *Pager) Text() string {
	text := p.text.String()
	if p.full {
		text += fmt.Sprintf("\n[Showing results %d-%d of %d. Use offset=%d to see more.]\n", p.Offset+1, p.Offset+p.shown, p.total, p.Offset+p.shown)
	}
	return text
}
