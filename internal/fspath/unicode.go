package fspath

import (
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// unicodeData is tables.go in the form it is used in. It is built when the
// first name that is not ASCII turns up.
type unicodeData struct {
	decomposed map[rune][2]rune
	composed   map[[2]rune]rune
	folded     map[rune][3]rune
	class      map[rune]rune
}

var unicodeTables = sync.OnceValue(func() *unicodeData {
	d := &unicodeData{decomposed: map[rune][2]rune{}, composed: map[[2]rune]rune{}, folded: map[rune][3]rune{}, class: map[rune]rune{}}
	for t := []rune(decompositions); len(t) > 0; t = t[3:] {
		d.decomposed[t[0]] = [2]rune{t[1], t[2]}
		if t[2] != 0 {
			d.composed[[2]rune{t[1], t[2]}] = t[0]
		}
	}
	for t := []rune(foldings); len(t) > 0; t = t[4:] {
		d.folded[t[0]] = [3]rune{t[1], t[2], t[3]}
	}
	for t := []rune(classes); len(t) > 0; t = t[3:] {
		for r := t[0]; r <= t[1]; r++ {
			d.class[r] = t[2]
		}
	}
	return d
})

// The syllables of Hangul are computed from their parts.
const (
	hangulS, hangulL, hangulV, hangulT = 0xAC00, 0x1100, 0x1161, 0x11A7
	hangulLs, hangulVs, hangulTs       = 19, 21, 28
)

// Form maps the canonically equivalent spellings of s, such as é written as
// one or as two characters, to one string.
func Form(s string) string {
	if ASCII(s) || !utf8.ValidString(s) {
		return s
	}
	d := unicodeTables()
	return string(d.compose(d.decompose([]rune(s))))
}

// Fold maps the spellings of s that differ only in case or in the sense of
// [Form] to one string, by the full case folding of Unicode: ß is ss, too.
func Fold(s string) string {
	if ASCII(s) {
		for i := range len(s) {
			if 'A' <= s[i] && s[i] <= 'Z' {
				return strings.ToLower(s)
			}
		}
		return s
	}
	if !utf8.ValidString(s) {
		return strings.ToLower(s)
	}
	d := unicodeTables()
	var out []rune
	for _, r := range d.decompose([]rune(s)) {
		if f, ok := d.folded[r]; ok {
			for _, r := range f {
				if r != 0 {
					out = append(out, foldRune(r))
				}
			}
			continue
		}
		out = append(out, foldRune(r))
	}
	return string(d.compose(d.decompose(out)))
}

// foldRune returns the lower-case ASCII letter among the runes that are
// equal to r but for case, or else the smallest of them.
func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		return unicode.ToLower(r)
	}
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	if least < utf8.RuneSelf {
		return unicode.ToLower(least)
	}
	return least
}

// decompose replaces characters by what they are composed of and puts
// combining marks in canonical order.
func (d *unicodeData) decompose(s []rune) []rune {
	out := make([]rune, 0, len(s)+8)
	var add func(r rune)
	add = func(r rune) {
		if i := r - hangulS; 0 <= i && i < hangulLs*hangulVs*hangulTs {
			out = append(out, hangulL+i/(hangulVs*hangulTs), hangulV+i%(hangulVs*hangulTs)/hangulTs)
			if t := i % hangulTs; t != 0 {
				out = append(out, hangulT+t)
			}
			return
		}
		if p, ok := d.decomposed[r]; ok {
			add(p[0])
			if p[1] != 0 {
				add(p[1])
			}
			return
		}
		out = append(out, r)
	}
	for _, r := range s {
		add(r)
	}
	for i := 0; i < len(out); {
		if d.class[out[i]] == 0 {
			i++
			continue
		}
		j := i
		for j < len(out) && d.class[out[j]] != 0 {
			j++
		}
		slices.SortStableFunc(out[i:j], func(a, b rune) int { return int(d.class[a] - d.class[b]) })
		i = j
	}
	return out
}

// compose joins what decompose took apart. It joins some characters that
// Unicode's composition leaves apart, which does not matter, as the result
// is only compared with others.
func (d *unicodeData) compose(s []rune) []rune {
	out := s[:0:0]
	starter := -1
	last := rune(0) // the class of the last mark kept after the starter
	for _, r := range s {
		class := d.class[r]
		if starter >= 0 && (last < class || last == 0 && starter == len(out)-1) {
			if c, ok := d.join(out[starter], r); ok {
				out[starter] = c
				continue
			}
		}
		out = append(out, r)
		last = class
		if class == 0 {
			starter = len(out) - 1
		}
	}
	return out
}

func (d *unicodeData) join(a, b rune) (rune, bool) {
	if l, v := a-hangulL, b-hangulV; 0 <= l && l < hangulLs && 0 <= v && v < hangulVs {
		return hangulS + (l*hangulVs+v)*hangulTs, true
	}
	if i, t := a-hangulS, b-hangulT; 0 <= i && i < hangulLs*hangulVs*hangulTs && i%hangulTs == 0 && 0 < t && t < hangulTs {
		return a + t, true
	}
	c, ok := d.composed[[2]rune{a, b}]
	return c, ok
}
