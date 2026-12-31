package tools

import (
	"strings"
	"unicode/utf8"
)

// shPlain reports whether a line keeps to the small part of the shell's
// language that all shells read alike: commands of plain words, joined by |,
// &&, ||, ; or a new line. A word may have quotes, $NAME, ${NAME}, $?
// and $(commands). Output goes to /dev/null or another descriptor.
//
// It shares no code with the shell package on purpose. A line runs without
// approval only if both agree, so that a mistake in reading the rest of the
// language there cannot let a command through.
func shPlain(line string) bool {
	if !utf8.ValidString(line) {
		return false
	}
	p := &plain{s: line}
	return p.list(0) && p.i == len(p.s)
}

type plain struct {
	s string
	i int
}

// peek returns the byte n places on, or 0 behind the end.
func (p *plain) peek(n int) byte {
	if p.i+n < len(p.s) {
		return p.s[p.i+n]
	}
	return 0
}

func (p *plain) take(prefix string) bool {
	if !strings.HasPrefix(p.s[p.i:], prefix) {
		return false
	}
	p.i += len(prefix)
	return true
}

func (p *plain) skip(set string) {
	for p.i < len(p.s) && strings.IndexByte(set, p.s[p.i]) >= 0 {
		p.i++
	}
}

// blank skips space and whole lines of comment. In a substitution a comment
// is not plain: bash 3.2 takes a quote or parenthesis in it for the shell's.
func (p *plain) blank(depth int) {
	for p.skip(" \t\n"); p.peek(0) == '#' && depth == 0; p.skip(" \t\n") {
		for p.i < len(p.s) && p.s[p.i] != '\n' {
			p.i++
		}
	}
}

// list reads commands up to the end, or up to the ) of a substitution.
func (p *plain) list(depth int) bool {
	if depth > 5 {
		return false
	}
	p.blank(depth)
	for {
		if !p.command(depth) {
			return false
		}
		joined := false
		switch {
		case p.take("&&"), p.take("||"), p.take("|"):
			joined = true
		case p.take(";"), p.take("\n"):
		default:
			return p.i == len(p.s) || depth > 0 && p.peek(0) == ')'
		}
		p.blank(depth)
		if p.i == len(p.s) || depth > 0 && p.peek(0) == ')' {
			return !joined
		}
	}
}

// shReserved are the words that are no command where one is expected.
var shReserved = map[string]bool{
	"if": true, "then": true, "elif": true, "else": true, "fi": true, "for": true, "in": true, "while": true, "until": true,
	"do": true, "done": true, "case": true, "esac": true, "select": true, "function": true, "coproc": true, "time": true,
}

// command reads a command, whose name is written out, and its arguments.
func (p *plain) command(depth int) bool {
	start := p.i
	for p.i < len(p.s) && (shNameByte(p.s[p.i]) || strings.IndexByte("./+-", p.s[p.i]) >= 0) {
		p.i++
	}
	if p.i == start || shReserved[p.s[start:p.i]] {
		return false
	}
	for {
		at := p.i
		p.skip(" \t")
		c := p.peek(0)
		if c == 0 && p.i == len(p.s) || strings.IndexByte("|;\n)", c) >= 0 || c == '&' && p.peek(1) == '&' {
			return true
		}
		if at == p.i {
			return false // the name or word goes on with something else
		}
		if ok, redirected := p.redirection(depth); redirected {
			if !ok {
				return false
			}
			continue
		}
		if !p.word(depth) {
			return false
		}
	}
}

// redirection reads a redirection, if one is next.
func (p *plain) redirection(depth int) (ok, redirected bool) {
	if c := p.peek(0); c == '<' {
		p.i++
		p.skip(" \t")
		return p.word(depth), true
	}
	n := 0
	if c := p.peek(0); c == '1' || c == '2' {
		n = 1
	}
	if p.peek(n) != '>' {
		return false, false
	}
	p.i += n
	return p.take(">&1") || p.take(">&2") || p.take(">/dev/null") || p.take("> /dev/null") ||
		p.take(">>/dev/null") || p.take(">> /dev/null"), true
}

func shNameByte(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// word reads an argument.
func (p *plain) word(depth int) bool {
	start := p.i
	for ; p.i < len(p.s); p.i++ {
		c := p.s[p.i]
		switch {
		case shNameByte(c) || c >= utf8.RuneSelf || strings.IndexByte("./-+:=,%@^~*?[]!", c) >= 0:
		case c == '{' || c == '}' || c == '#':
			// Alone or in front they are syntax.
			if p.i == start {
				return false
			}
		case c == '\\':
			p.i++
			if n := p.peek(0); n < ' ' || n >= 0x7f {
				return false
			}
		case c == '\'':
			end := strings.IndexByte(p.s[p.i+1:], '\'')
			if end < 0 || !shPrints(p.s[p.i+1:p.i+1+end]) {
				return false
			}
			p.i += 1 + end
		case c == '"':
			if !p.quoted(depth) {
				return false
			}
		case c == '$':
			if !p.dollar(depth) {
				return false
			}
		default:
			return p.i > start
		}
	}
	return p.i > start
}

// quoted reads "...", up to the closing quote.
func (p *plain) quoted(depth int) bool {
	for p.i++; p.i < len(p.s); p.i++ {
		switch c := p.s[p.i]; {
		case c == '"':
			return true
		case c == '`' || c < ' ' && c != '\t' && c != '\n' || c == 0x7f:
			return false
		case c == '\\':
			p.i++
			if n := p.peek(0); n < ' ' || n >= 0x7f {
				return false
			}
		case c == '$':
			// Before a blank or the closing quote it is a mere dollar.
			if n := p.peek(1); n == '"' || n == ' ' || n == '|' || n == ')' {
				continue
			}
			if !p.dollar(depth) {
				return false
			}
		}
	}
	return false
}

// dollar reads $NAME, ${NAME}, $? or $(commands), up to its last byte.
func (p *plain) dollar(depth int) bool {
	p.i++
	if p.take("(") {
		return p.peek(0) != '(' && p.list(depth+1) && p.peek(0) == ')'
	}
	if p.peek(0) == '?' {
		return true
	}
	braces := p.take("{")
	start := p.i
	for p.i < len(p.s) && shNameByte(p.s[p.i]) {
		p.i++
	}
	if c := p.s[start:p.i]; c == "" || '0' <= c[0] && c[0] <= '9' {
		return false
	}
	if braces {
		return p.peek(0) == '}'
	}
	p.i--
	return true
}

// shPrints reports whether s has no control characters but tabs and new
// lines.
func shPrints(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' && r != '\t' && r != '\n' || r == 0x7f })
}
