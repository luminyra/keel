package lines

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// TestPager compares the pager with Page, which holds all entries.
func TestPager(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		entries := make([]string, r.IntN(12))
		for i := range entries {
			entries[i] = strings.Repeat("é", r.IntN(3)*r.IntN(MaxBytes/3))
		}
		p := Pager{Offset: r.IntN(14), Limit: r.IntN(8)}
		for _, e := range entries {
			p.Add(func() string { return e })
		}
		if want := Page(entries, p.Offset, p.Limit); p.Text() != want || p.Len() != len(entries) {
			t.Fatalf("offset %d, limit %d of %d: got %d bytes, want %d", p.Offset, p.Limit, len(entries), len(p.Text()), len(want))
		}
	}
}

func TestPage(t *testing.T) {
	entries := []string{"a", "b", "c"}
	if got := Page(entries, 5, 0); got != "" {
		t.Fatalf("%q", got)
	}
	if got := Page(entries, 0, 0); got != "a\nb\nc\n" {
		t.Fatalf("%q", got)
	}
	long := []string{strings.Repeat("x", MaxBytes-1), "y"}
	if got := Page(long, 0, 0); !strings.Contains(got, "Showing results 1-1 of 2") {
		t.Fatalf("%q", got[len(got)-60:])
	}
	if Cut("héllo", 2) != "h… [line truncated]" {
		t.Fatal(Cut("héllo", 2))
	}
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
