package search

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"math/rand/v2"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/lines"
)

func TestContentLinesSame(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	pieces := []string{"a", "b", "ab", "\n", "\n", "\r\n", "\r", "", "é", strings.Repeat("a", 498), strings.Repeat("é", 260)}
	patterns := []*regexp.Regexp{}
	for _, p := range []string{"a", "b$", "^a", "", "a.b", "(?s)a.*b", "(?s)b.a", "\\n", "(?s)\\n.?", "é+"} {
		patterns = append(patterns, regexp.MustCompile(p))
	}
	for range 1000 {
		var b strings.Builder
		for range r.IntN(24) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		data, re := []byte(b.String()), patterns[r.IntN(len(patterns))]
		multiline, before, after, numbers := r.IntN(2) == 0, r.IntN(4), r.IntN(4), r.IntN(2) == 0
		oldHits, oldN := oldMatchLines(re, data, multiline)
		hits, n := matchLines(re, data, multiline)
		if n != oldN {
			t.Fatalf("%q in %q: %d matches, want %d", re, data, n, oldN)
		}
		for i := range bytes.Count(data, []byte{'\n'}) + 2 {
			if hits.has(i) != oldHits[i] {
				t.Fatalf("%q in %q: line %d", re, data, i)
			}
		}
		var out lines.Pager
		contentLines(&out, "f", data, hits, before, after, numbers)
		if want := oldContentLines("f", data, oldHits, before, after, numbers); out.Text() != strings.Join(append(want, ""), "\n") || out.Len() != len(want) {
			t.Fatalf("%q in %q:\n%q\nwant\n%q", re, data, out.Text(), want)
		}
	}
}

func allocated(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// Rendering a file of nothing but matching lines costs no more memory than the
// text shown. The matching itself is left out: its garbage is the regexp's.
func TestGrepMemory(t *testing.T) {
	const count = 1 << 20
	data := bytes.Repeat([]byte("a\n"), count)
	hits := make(lineSet, count/64+1)
	for i := range count {
		hits.add(i)
	}
	for _, tt := range []struct{ context, offset, limit int }{{}, {context: 1 << 40}, {offset: count / 2, limit: 5}} {
		out := lines.Pager{Offset: tt.offset, Limit: tt.limit}
		if n := allocated(func() {
			for range 3 {
				contentLines(&out, "file", data, hits, tt.context, tt.context, true)
			}
		}); n > 2<<20 {
			t.Errorf("%+v: allocated %d KiB", tt, n>>10)
		}
		if !strings.Contains(out.Text(), fmt.Sprintf(" of %d. Use offset=", 3*count)) {
			t.Errorf("%+v: %q", tt, out.Text()[max(0, len(out.Text())-100):])
		}
	}
}

func TestGlobKeepsLatest(t *testing.T) {
	raw, err := json.Marshal(map[string]any{"pattern": "*"})
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGlob(&keel.Call{Args: raw})
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(5, 6))
	all := make([]hit, 5000)
	for i := range all {
		all[i] = hit{fmt.Sprintf("f%05d", i), time.Unix(int64(r.IntN(900)), 0)}
	}
	for _, h := range all {
		g.Add(h.path, h.mod)
	}
	if cap(g.hits) > 1000 {
		t.Errorf("holds %d files", cap(g.hits))
	}
	slices.SortStableFunc(all, func(x, y hit) int {
		if c := y.mod.Compare(x.mod); c != 0 {
			return c
		}
		return strings.Compare(x.path, y.path)
	})
	var want []string
	for _, h := range all[:maxGlobResults] {
		want = append(want, h.path)
	}
	if d := g.Result("").Details.(GlobDetails); !slices.Equal(d.Files, want) || d.Total != len(all) || !d.Truncated {
		t.Fatalf("%+v", d)
	}
}

// oldMatchLines and oldContentLines hold a slice or map entry per line. They
// define the output.
//
// oldMatchLines returns the 0-based indexes of the lines that hold a match, in
// order, and the number of matches.
func oldMatchLines(re *regexp.Regexp, data []byte, multiline bool) (map[int]bool, int) {
	found := map[int]bool{}
	if multiline {
		locs := re.FindAllIndex(data, -1)
		for _, l := range locs {
			first := bytes.Count(data[:l[0]], []byte{'\n'})
			last := first + bytes.Count(data[l[0]:max(l[1]-1, l[0])], []byte{'\n'})
			for i := first; i <= last; i++ {
				found[i] = true
			}
		}
		return found, len(locs)
	}
	n := 0
	for i, line := range bytes.Split(data, []byte{'\n'}) {
		if re.Match(bytes.TrimSuffix(line, []byte{'\r'})) {
			found[i] = true
			n++
		}
	}
	return found, n
}

// oldContentLines renders matching lines with context, grep style: "path:N:"
// for matches, "path-N-" for context, "--" between groups.
func oldContentLines(abs string, data []byte, hits map[int]bool, before, after int, numbers bool) []string {
	all := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	show := make([]bool, len(all))
	for i := range all {
		if !hits[i] {
			continue
		}
		for k := max(i-before, 0); k <= min(i+after, len(all)-1); k++ {
			show[k] = true
		}
	}
	var out []string
	last := -2
	for i, l := range all {
		if !show[i] {
			continue
		}
		if last >= 0 && i > last+1 && (before > 0 || after > 0) {
			out = append(out, "--")
		}
		last = i
		sep := "-"
		if hits[i] {
			sep = ":"
		}
		text := lines.Cut(strings.TrimSuffix(l, "\r"), maxLineBytes)
		if numbers {
			out = append(out, fmt.Sprintf("%s%s%d%s%s", abs, sep, i+1, sep, text))
		} else {
			out = append(out, abs+sep+text)
		}
	}
	return out
}
