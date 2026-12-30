package main

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// plainWriter writes text on which a terminal acts in no other way than by
// showing it. Models, tools, files and servers all have a say in what keel
// prints. Control characters other than newlines and tabs, and those that
// change the direction of text, come out as \u001b and the like, which is what
// they are in JSON, too.
type plainWriter struct{ w io.Writer }

func (p plainWriter) Write(b []byte) (int, error) {
	var out []byte
	done := 0 // up to where b is in out
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		switch {
		case r == '\r' && i+1 < len(b) && b[i+1] == '\n':
			out = append(out, b[done:i]...)
			done = i + n
		case r == utf8.RuneError && n == 1 && b[i] >= 0x80 && b[i] < 0xa0 && utf8.FullRune(b[i:]):
			r = rune(b[i]) // a control character outside UTF-8
			fallthrough
		case controls(r):
			out = append(append(out, b[done:i]...), escaped(r)...)
			done = i + n
		}
		i += n
	}
	if done == 0 {
		return p.w.Write(b)
	}
	if _, err := p.w.Write(append(out, b[done:]...)); err != nil {
		return 0, err
	}
	return len(b), nil
}

func controls(r rune) bool {
	return r < ' ' && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 ||
		r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

func escaped(r rune) string {
	if r > 0xffff {
		return fmt.Sprintf(`\U%08x`, r)
	}
	return fmt.Sprintf(`\u%04x`, r)
}

// visible returns s with all characters that do not show, or look like a
// space, written out, and tabs as spaces.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\t' {
			b.WriteString("    ")
		} else if r == '\n' || strconv.IsPrint(r) && r != '\u2800' && r != '\u3164' && r != '\u115f' && r != '\u1160' && r != '\uffa0' {
			b.WriteRune(r)
		} else {
			b.WriteString(escaped(r))
		}
	}
	return b.String()
}

// question is a call that needs approval.
type question struct {
	tool    string
	args    jsontext.Value
	paths   []string // that the call touches, and their aliases
	reason  string
	suggest string
}

const (
	// questionLines is how many lines of one argument a question shows
	// before the rest has to be asked for.
	questionLines = 40
	// questionWidth is where lines are broken, so that no part of one can
	// pass for a line of keel.
	questionWidth = 72
)

// print asks the question. Everything the call would do is in it, or it says
// what is left out and reports that; full leaves out nothing.
func (q question) print(w io.Writer, dir string, full bool) (cut bool) {
	var args map[string]any
	valid := json.Unmarshal(q.args, &args) == nil
	name, main := visible(q.tool), mainArg(args)
	title := name
	var given []string // the paths among them need no line of their own
	if v, ok := args[main].(string); ok && len([]rune(v)) <= 80 && visible(v) == v && strings.Join(strings.Fields(v), " ") == v {
		title += "(" + v + ")"
		given = append(given, v)
		delete(args, main)
	}
	fmt.Fprintf(w, "? Allow %s? %s\n", title, strings.ReplaceAll(visible(q.reason), "\n", " "))
	show := func(label, text string) {
		lines, hidden := wrapped(visible(text), full)
		cut = cut || hidden > 0
		if len(lines) == 1 {
			fmt.Fprintf(w, "    %s: %s\n", visible(label), lines[0].text)
			return
		}
		fmt.Fprintf(w, "    %s:\n", visible(label))
		for _, l := range lines {
			fmt.Fprintf(w, "    %s%s\n", l.mark, l.text)
		}
	}
	if !valid && len(q.args) > 0 {
		show("arguments", string(q.args))
	}
	for _, k := range slices.SortedFunc(maps.Keys(args), func(a, b string) int {
		// What matters most comes first, what the model says of it last.
		rank := func(k string) int {
			switch k {
			case main:
				return 0
			case "description":
				return 2
			}
			return 1
		}
		return cmp.Or(rank(a)-rank(b), strings.Compare(a, b))
	}) {
		if v, ok := args[k].(string); ok {
			given = append(given, v)
			show(k, v)
			continue
		}
		b, _ := json.Marshal(args[k], json.Deterministic(true))
		show(k, string(b))
	}
	for _, p := range q.paths {
		if !slices.ContainsFunc(given, func(g string) bool { return g == p || !filepath.IsAbs(g) && filepath.Join(dir, g) == p }) {
			show("touches", p)
		}
	}
	choices := "[y]es  "
	if q.suggest != "" {
		choices += "[a]lways (" + strings.ReplaceAll(visible(q.suggest), "\n", " ") + ")  "
	}
	if cut {
		choices += "[v]iew all of it  "
	}
	fmt.Fprintf(w, "  %s[n]o, or say what to do instead: ", choices)
	return cut
}

type markedLine struct{ mark, text string }

// wrapped breaks text into lines. Unless full is set, it leaves out the middle
// of a long one, says so there, and returns how many characters that are.
func wrapped(text string, full bool) (lines []markedLine, hidden int) {
	for l := range strings.SplitSeq(text, "\n") {
		mark, start, width := "| ", 0, 0
		for i, r := range l {
			n := 1
			if r >= 0x1100 {
				n = 2 // most of these are wide
			}
			if width += n; width > questionWidth {
				lines = append(lines, markedLine{mark, l[start:i]})
				mark, start, width = "↳ ", i, n
			}
		}
		lines = append(lines, markedLine{mark, l[start:]})
	}
	if full || len(lines) <= questionLines {
		return lines, 0
	}
	const tail = questionLines / 4
	head, rest := lines[:questionLines-tail], lines[questionLines-tail:len(lines)-tail]
	for _, l := range rest {
		hidden += len([]rune(l.text))
	}
	note := markedLine{"", fmt.Sprintf("--- %d lines with %d characters are not shown here ---", len(rest), hidden)}
	return slices.Concat(head, []markedLine{note}, lines[len(lines)-tail:]), max(hidden, 1)
}

// answer asks and waits for a line that is an answer. ok is false when there
// are no more lines, and interrupted when the user pressed Ctrl-C.
func (a *app) answer(q question, lines <-chan string, interrupt <-chan os.Signal) (l string, ok, interrupted bool) {
	cut := q.print(a.stdout, a.dir, false)
	for {
		select {
		case l, ok := <-lines:
			if v := strings.ToLower(strings.TrimSpace(l)); ok && cut && (v == "v" || v == "view") {
				cut = q.print(a.stdout, a.dir, true)
				continue
			}
			return l, ok, false
		case <-interrupt:
			return "", true, true
		}
	}
}

// mainArg returns the name of the argument that says most about a call.
func mainArg(args map[string]any) string {
	for _, k := range []string{"command", "file_path", "pattern", "url", "description", "skill", "path"} {
		if v, ok := args[k].(string); ok && v != "" {
			return k
		}
	}
	return ""
}

// indented returns text for a list entry, whose further lines cannot pass for
// other entries.
func indented(text string) string {
	return strings.ReplaceAll(text, "\n", "\n      | ")
}
