// Package shell splits shell command lines into the commands they run, as
// bash and sh read them.
package shell

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Command is one simple command of a line.
type Command struct {
	// Text is the command as written, without keywords, harmless leading
	// assignments and the redirections around it. That of a redirection
	// without a command is the redirection, and that of assignments without
	// a command are these, harmless or not.
	Text string
	// Words are the command's words with quotes removed; assignments before
	// it and redirection targets are not words.
	Words []string
	// Dynamic reports, for each word, that the shell expands it into text
	// the line does not show: a parameter, a command substitution, braces
	// or an unquoted glob.
	Dynamic []bool
	// Braces has, for each word, the length of what is before its first
	// brace expansion, such as {a,b}, or -1 if it has none.
	Braces []int
	// Assigns reports leading variable assignments that can change what a
	// command runs: any without a command, which hold for the rest of the
	// line, and those before one other than harmless ones such as LANG.
	Assigns bool
	// Writes reports an output redirection to a file other than
	// /dev/null.
	Writes bool
}

// Line is a parsed command line.
type Line struct {
	Commands []Command
	// Unclear reports syntax that this package does not follow in full, or
	// that shells read in different ways. Commands may then lack some that
	// run.
	Unclear bool
	// Complex reports syntax beyond words, quotes, plain parameters,
	// substitutions, operators and redirections. Some of it runs commands
	// that stand in the value of a variable or a quoted string, as
	// arithmetic does.
	Complex bool
}

// ErrUnterminated is the error for a line that ends in a quote or
// substitution.
var ErrUnterminated = errors.New("unterminated quote or substitution in the command")

// errDepth is for a line that no one writes by hand.
var errDepth = errors.New("substitutions in the command are nested too deeply")

const maxDepth = 50

// Parse splits a line into its simple commands. Those in substitutions
// follow the command that has them.
func Parse(line string) (Line, error) {
	p := &parser{src: line, flags: &flags{}}
	cmds, err := p.list(false)
	if err != nil {
		if !p.unclear || errors.Is(err, errDepth) {
			return Line{}, err
		}
		// The error may be this package's own.
		cmds = []Command{{Text: strings.TrimSpace(line)}}
	}
	if recodes(line) {
		p.unclear = true
	}
	return Line{Commands: cmds, Unclear: p.unclear, Complex: p.complex}, nil
}

// keywords are reserved words that may start a command and are dropped.
var keywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true,
	"until": true, "!": true, "time": true, "{": true,
}

// closers are reserved words that end a compound command; alone they are
// not commands.
var closers = map[string]bool{"fi": true, "done": true, "esac": true, "}": true}

// special are reserved words that start syntax of its own.
var special = map[string]bool{"case": true, "function": true, "coproc": true, "[[": true}

// assignment is the start of an assignment word. A plain sh takes one with the
// second part, a subscript or a plus sign, for the name of a program.
var assignment = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)((?:\[[^]]*\])?\+?)=`)

// harmlessVars are variables whose assignment before a command changes
// nothing it runs or writes. LC_* variables count too. Without a command
// they are not harmless: the shell itself goes by the locale, and evaluates
// values in arithmetic.
var harmlessVars = map[string]bool{
	"LANG": true, "LANGUAGE": true, "TZ": true, "NO_COLOR": true, "FORCE_COLOR": true,
	"CLICOLOR": true, "CLICOLOR_FORCE": true, "COLUMNS": true, "LINES": true,
}

// harmless reports whether an assignment word sets a harmless variable.
func harmless(word string) bool {
	m := assignment.FindStringSubmatch(word)
	return m != nil && m[2] == "" && (harmlessVars[m[1]] || strings.HasPrefix(m[1], "LC_"))
}

var (
	unquote     = strings.NewReplacer("\\\n", "", `\`, "", "'", "", `"`, "")
	localeVar   = regexp.MustCompile(`\b(?:LANG\b|LC_)`)
	plainLocale = regexp.MustCompile(`\b(?:LANG|LC_[A-Z]+)=(?:C|POSIX|\w+\.(?i:utf-?8))(?:[\s;]|$)`)
)

// recodes reports whether the shell may read a part of the line in another
// character encoding than the rest. It reads later lines and substitutions
// only after it ran what is before them. In some encodings the end of a
// character looks like a backslash or another special character.
func recodes(line string) bool {
	return strings.ContainsAny(line, "\n`(") &&
		strings.ContainsFunc(line, func(r rune) bool { return r > 0x7f }) &&
		localeVar.MatchString(plainLocale.ReplaceAllString(unquote.Replace(line), ""))
}

type flags struct{ unclear, complex bool }

// parser reads one text: the line, the inside of backticks or the body of a
// here-document.
type parser struct {
	src   string
	i     int
	depth int
	*flags
}

// frame is the list of commands being read: the line's or that of a
// substitution.
type frame struct {
	*parser
	out  []Command
	cmds []Command // of substitutions in the current command

	// The command being read.
	words    []string
	spans    [][2]int // the source of each word
	dynamic  []bool
	braces   []int
	word     []byte // the word being read, unquoted
	inWord   bool
	dyn      bool // the word being read is dynamic
	brace    int  // open braces in the word being read
	braced   bool // it had one
	braceAt  int  // where in word the first of them is
	expands  bool // they are an expansion
	both     bool // the command had &>
	wordAt   int  // where the word being read starts
	redirect int  // the next word is 1 an output target, 2 an input target, 3 that of >&
	redirAt  int  // where the command's first redirection starts, or -1
	redirEnd int
	writes   bool

	heredocs  []heredoc // whose bodies follow the line
	heredocAt int       // where the first of them stands
}

type heredoc struct {
	delim        string
	tabs, quoted bool // <<- strips leading tabs; a quoted delimiter stops expansion
}

// list reads commands until the end of the source or, in a substitution,
// the parenthesis that closes it.
func (p *parser) list(sub bool) ([]Command, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, errDepth
	}
	defer func() { p.depth-- }()
	f := &frame{parser: p, redirAt: -1}
	parens := 0
	for p.i < len(p.src) {
		c := p.src[p.i]
		switch {
		case c == '\\':
			if p.peek(1) == '\n' {
				f.continued()
				continue
			}
			f.begin()
			if p.i++; p.i < len(p.src) {
				f.word = append(f.word, p.src[p.i])
				p.i++
			}
		case c == '\'':
			f.begin()
			end := strings.IndexByte(p.src[p.i+1:], '\'')
			if end < 0 {
				return nil, ErrUnterminated
			}
			f.word = append(f.word, p.src[p.i+1:p.i+1+end]...)
			p.i += end + 2
		case c == '"':
			f.begin()
			p.i++
			if err := f.double(true); err != nil {
				return nil, err
			}
		case c == '`':
			f.begin()
			if err := f.backtick(false); err != nil {
				return nil, err
			}
		case c == '$':
			f.begin()
			if err := f.dollar(false); err != nil {
				return nil, err
			}
		case (c == '<' || c == '>') && p.peek(1) == '(':
			f.begin()
			if err := f.nested(); err != nil {
				return nil, err
			}
		case c == ' ' || c == '\t':
			f.endWord()
			p.i++
		case c == '#' && !f.inWord:
			from := p.i
			for p.i < len(p.src) && p.src[p.i] != '\n' {
				p.i++
			}
			// In a substitution, old versions of bash read on in it for the
			// closing parenthesis.
			if p.depth > 1 && strings.ContainsAny(p.src[from:p.i], "()'\"`\\$") {
				p.unclear = true
			}
		case c == '\n':
			f.endCommand()
			p.i++
			if err := f.bodies(); err != nil {
				return nil, err
			}
		case c == ')' && sub && parens == 0:
			f.endCommand()
			if len(f.heredocs) > 0 {
				p.unclear = true
			}
			p.i++
			return f.out, nil
		case c == '(' || c == ')':
			if c == '(' {
				parens++
				if p.peek(1) == '(' {
					p.unclear = true // ((arithmetic))
				}
			} else if parens--; parens < 0 {
				p.unclear, parens = true, 0
			}
			f.endWord()
			if c == '(' && (f.named() || emptyParens.MatchString(p.src[p.i:])) {
				p.unclear = true // name() defines a function, name=() an array
			}
			f.endCommand()
			p.i++
		case c == '&' && p.peek(1) == '>':
			// &> and &>> redirect both outputs. A plain sh ends the command at
			// the "&", so that words after the target are another one.
			f.endWord()
			f.both = true
			f.redirects(p.i)
			p.i++
			f.redirOut()
		case c == ';' || c == '|' || c == '&':
			f.endCommand()
			p.i++
		case c == '>':
			f.fdPrefix()
			f.redirOut()
		case c == '<':
			f.fdPrefix()
			f.redirIn()
		default:
			f.begin()
			f.plain(c)
			p.i++
		}
	}
	if sub {
		return nil, ErrUnterminated
	}
	f.endCommand()
	return f.out, nil
}

func (p *parser) peek(n int) byte {
	if p.i+n < len(p.src) {
		return p.src[p.i+n]
	}
	return 0
}

// begin starts a word at the current position if none is being read.
func (f *frame) begin() {
	if !f.inWord {
		f.inWord, f.wordAt, f.word, f.dyn, f.brace, f.braced, f.expands = true, f.i, f.word[:0], false, 0, false, false
	}
}

// plain adds an unquoted character to the word.
func (f *frame) plain(c byte) {
	switch {
	case c < ' ' || c == 0x7f:
		f.unclear = true
	case c == '*' || c == '?' || c == '[':
		f.dyn = true
	case c == '{':
		f.brace++
		if !f.braced {
			f.braced, f.braceAt = true, len(f.word)
		}
	case c == '}':
		f.brace = max(f.brace-1, 0)
	case c == ',' && f.braced, c == '.' && f.brace > 0 && f.src[f.i-1] == '.':
		f.dyn, f.expands = true, true // {a,b} or {1..3}
	}
	f.word = append(f.word, c)
}

// continued skips a backslash with a newline, which the shell drops: the
// text before and after belongs together.
func (f *frame) continued() {
	blank := func(i int) bool { return i < 0 || i >= len(f.src) || strings.IndexByte(" \t\n", f.src[i]) >= 0 }
	if (f.inWord || !blank(f.i-1)) && !blank(f.i+2) {
		f.unclear = true
	}
	f.i += 2
}

// endWord finishes the current word: as a redirection target or a word.
func (f *frame) endWord() {
	if !f.inWord {
		return
	}
	w := string(f.word)
	f.inWord = false
	switch f.redirect {
	case 3:
		// bash up to 5.2 expands this one a second time, without its quotes.
		if strings.ContainsAny(w, "$`") {
			f.unclear = true
		}
		fallthrough
	case 1:
		if w != "/dev/null" && w != "/dev/stdout" && w != "/dev/stderr" {
			f.writes = true
		}
	case 2:
		// bash connects to the host for /dev/tcp/host/port.
		if f.dyn || strings.HasPrefix(w, "/dev/") && w != "/dev/null" && w != "/dev/stdin" {
			f.complex = true
		}
	default:
		if f.both {
			f.unclear = true
		}
		brace := -1
		if f.expands {
			brace = f.braceAt
		}
		f.words = append(f.words, w)
		f.spans = append(f.spans, [2]int{f.wordAt, f.i})
		f.dynamic = append(f.dynamic, f.dyn)
		f.braces = append(f.braces, brace)
		return
	}
	f.redirect, f.redirEnd = 0, f.i
}

// emptyParens are the parentheses of a function definition.
var emptyParens = regexp.MustCompile(`^\((?:[ \t]|\\\n)*\)`)

// named reports whether the current command has a word other than keywords.
func (f *frame) named() bool {
	return slices.ContainsFunc(f.spans, func(s [2]int) bool { return !keywords[f.src[s[0]:s[1]]] })
}

var fdVariable = regexp.MustCompile(`^\{\w+\}$`)

// fdPrefix turns a word of digits right before a redirection into its file
// descriptor rather than an argument, as in 2>&1. With more than one digit
// that depends on the shell and on the number.
func (f *frame) fdPrefix() {
	at := f.i
	if f.inWord && f.wordAt+len(f.word) == f.i {
		switch w := string(f.word); {
		case strings.Trim(w, "0123456789") == "" && w != "":
			f.inWord, at = false, f.wordAt
			if len(w) > 1 {
				f.unclear = true
			}
		case fdVariable.MatchString(w):
			f.unclear = true // {fd}>file
		}
	}
	f.endWord()
	f.redirects(at)
}

// redirects notes a redirection that starts at the offset at.
func (f *frame) redirects(at int) {
	if f.redirAt < 0 {
		f.redirAt = at
	}
	f.redirEnd = f.i + 1
}

// duplicate is what follows >& to copy, move or close a descriptor. Other
// words, such as 1-2, are files.
var duplicate = regexp.MustCompile(`^(?:[0-9]+-?|-)(?:[ \t\n;&|<>()]|$)`)

func (f *frame) redirOut() {
	f.i++ // '>'
	switch f.peek(0) {
	case '>', '|':
		f.i++
	case '&':
		// >&2 duplicates a descriptor; >&file (rare) is a file.
		f.i++
		if s := duplicate.FindString(f.src[f.i:]); s != "" {
			f.i += len(strings.TrimRight(s, " \t\n;&|<>()"))
			f.redirEnd = f.i
			return
		}
		f.redirect = 3
		return
	}
	f.redirect = 1
}

var delimiter = regexp.MustCompile(`^(?:\\?[\w.+-]+|'[\w .+-]+'|"[\w .+-]+")`)

func (f *frame) redirIn() {
	at := f.i
	f.i++ // '<'
	switch {
	case f.peek(0) == '<' && f.peek(1) == '<':
		f.i += 2 // here-string: the next word is data
		f.redirect = 2
	case f.peek(0) == '<':
		f.complex = true
		f.i++
		h := heredoc{}
		if f.peek(0) == '-' {
			h.tabs = true
			f.i++
		}
		for f.peek(0) == ' ' || f.peek(0) == '\t' {
			f.i++
		}
		raw := delimiter.FindString(f.src[f.i:])
		f.i += len(raw)
		if raw == "" || f.i < len(f.src) && strings.IndexByte(" \t\n;&|<>()", f.src[f.i]) < 0 {
			f.unclear = true
			return
		}
		h.delim = strings.Trim(raw, `'"\`)
		h.quoted = h.delim != raw
		if len(f.heredocs) == 0 {
			f.heredocAt = at
		}
		f.heredocs = append(f.heredocs, h)
	case f.peek(0) == '>':
		// <> opens the file for reading and writing, creating it.
		f.i++
		f.redirect = 1
	case f.peek(0) == '&':
		f.i++
		f.redirect = 2
	default:
		f.redirect = 2
	}
}

// bodies reads the here-documents of the line just ended.
func (f *frame) bodies() error {
	if len(f.heredocs) == 0 {
		return nil
	}
	if strings.Contains(f.src[f.heredocAt:f.i-1], "\n") {
		f.unclear = true // which newline the bodies follow is not obvious
	}
	for _, h := range f.heredocs {
		from, end := f.i, f.i
		for f.i < len(f.src) {
			line, _, more := strings.Cut(f.src[f.i:], "\n")
			f.i += len(line)
			if more {
				f.i++
			}
			if h.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.delim {
				break
			}
			end = f.i
		}
		if h.quoted {
			continue
		}
		body := &frame{parser: &parser{src: f.src[from:end], depth: f.depth, flags: f.flags}}
		if err := body.double(false); err != nil {
			return err
		}
		f.out = append(f.out, body.cmds...)
	}
	f.heredocs = nil
	return nil
}

// double reads text in which only a backslash and expansions are special: a
// string up to its double quote, or the rest of a here-document.
func (f *frame) double(quoted bool) error {
	for f.i < len(f.src) {
		c := f.src[f.i]
		switch {
		case c == '"' && quoted:
			f.i++
			return nil
		case c == '\\' && f.i+1 < len(f.src):
			next := f.src[f.i+1]
			switch {
			case next == '\n':
				if !quoted || f.i > 0 && f.src[f.i-1] == '$' {
					f.unclear = true
				}
			case strings.IndexByte("\"\\$`", next) >= 0:
				f.word = append(f.word, next)
			default:
				f.word = append(f.word, c, next)
			}
			f.i += 2
		case c == '`':
			if err := f.backtick(true); err != nil {
				return err
			}
		case c == '$':
			if err := f.dollar(true); err != nil {
				return err
			}
		default:
			f.word = append(f.word, c)
			f.i++
		}
	}
	if quoted {
		return ErrUnterminated
	}
	return nil
}

func (f *frame) backtick(quoted bool) error {
	j := f.i + 1
	for j < len(f.src) && f.src[j] != '`' {
		if f.src[j] == '\\' {
			j++
		}
		j++
	}
	if j >= len(f.src) {
		return ErrUnterminated
	}
	inner := f.src[f.i+1 : j]
	if strings.Contains(inner, `\`) || quoted && strings.Contains(inner, `"`) {
		f.unclear = true // which of them the shell drops depends on it
		inner = strings.ReplaceAll(inner, "\\`", "`")
	}
	if err := f.parse(inner); err != nil {
		return err
	}
	f.expanded(j + 1)
	return nil
}

// parse reads text that stands for commands of its own and keeps them for
// the current command.
func (f *frame) parse(s string) error {
	cmds, err := (&parser{src: s, depth: f.depth, flags: f.flags}).list(false)
	f.cmds = append(f.cmds, cmds...)
	return err
}

// expanded adds the source up to end to the word, as something that the
// shell replaces.
func (f *frame) expanded(end int) {
	f.dyn = true
	f.word = append(f.word, f.src[f.i:end]...)
	f.i = end
}

// nested reads a substitution $(...), <(...) or >(...).
func (f *frame) nested() error {
	at := f.i
	f.i += 2
	cmds, err := f.list(true)
	if err != nil {
		return err
	}
	f.cmds = append(f.cmds, cmds...)
	end := f.i
	// Old versions of bash, such as that of macOS, look for the closing
	// parenthesis without regard for comments and here-documents.
	if !f.unclear {
		if i, err := match(f.src, at+2, '(', ')'); err != nil || i+1 != end {
			f.unclear = true
		}
	}
	f.i = at
	f.expanded(end)
	return nil
}

var (
	plainParam = regexp.MustCompile(`^\$\{[A-Za-z_]\w*\}`)
	// simpleParam has no part that the shell evaluates: subscripts and
	// offsets are numbers, and operators are not @, nor ! or a space at the
	// start.
	simpleParam = regexp.MustCompile("^\\$\\{(?:#?(?:[A-Za-z_]\\w*|[0-9]+|[@*])(?:\\[(?:[0-9]+|[@*])\\])?|" +
		"(?:[A-Za-z_]\\w*|[0-9]+|[@*])(?:\\[(?:[0-9]+|[@*])\\])?" +
		"(?:(?::?[-=?+]|[#%/^,])[^'\"\\\\$`{}()<>\\n]*|:[ \\t]*-?[0-9]+(?::[ \\t]*-?[0-9]+)?))\\}")
	// arithmetic has only numbers: the value of a variable can hold a
	// subscript with a command.
	arithmetic = regexp.MustCompile(`^\$\(\([0-9\s+*/%<>=!&|^~?:,-]*\)\)`)
)

// dollar reads what a "$" starts.
func (f *frame) dollar(quoted bool) error {
	rest := f.src[f.i:]
	next := f.peek(1)
	switch {
	case next == '(' && f.peek(2) == '(':
		f.complex = true
		if s := arithmetic.FindString(rest); s != "" {
			f.expanded(f.i + len(s))
			return nil
		}
		end, err := match(f.src, f.i+2, '(', ')')
		if err != nil {
			return err
		}
		return f.skip(f.i+3, end)
	case next == '(':
		return f.nested()
	case next == '{':
		if s := plainParam.FindString(rest); s != "" {
			f.expanded(f.i + len(s))
			return nil
		}
		f.complex = true
		if s := simpleParam.FindString(rest); s != "" {
			f.expanded(f.i + len(s))
			return nil
		}
		end, err := match(f.src, f.i+2, '{', '}')
		if err != nil {
			return err
		}
		return f.skip(f.i+2, end)
	case next == '[':
		f.unclear, f.complex = true, true // $[arithmetic]
	case next == '\'' && !quoted:
		// $'...' has escapes, among them that of a quote. A plain sh does
		// not know it, so one with a backslash can end in two places.
		f.complex = true
		if s, _, _ := strings.Cut(rest[2:], "'"); strings.Contains(s, `\`) {
			f.unclear = true
		}
		f.i++
		return nil
	case next == '"' && !quoted:
		f.complex = true // a string to translate
		f.i++
		return nil
	case next == '$':
		if strings.IndexByte("({['\"", f.peek(2)) >= 0 {
			f.unclear = true
		}
		f.expanded(f.i + 2)
		return nil
	case next == '_' || next >= 'a' && next <= 'z' || next >= 'A' && next <= 'Z' || next >= '0' && next <= '9' ||
		next != 0 && strings.IndexByte("@*#?!-", next) >= 0:
		f.expanded(f.i + 2)
		return nil
	}
	f.word = append(f.word, '$')
	f.i++
	return nil
}

// skip passes an expansion that ends at end, whose inside starts at
// from, and keeps the commands that are obvious in it.
func (f *frame) skip(from, end int) error {
	f.unclear = true
	if err := f.scan(f.src[from:end]); err != nil {
		return err
	}
	f.expanded(end + 1)
	return nil
}

// scan finds the substitutions in text that is not itself a command, such
// as an arithmetic expression or a parameter expansion.
func (f *frame) scan(s string) error {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return ErrUnterminated
			}
			i += end + 1
		case c == '`' || (c == '$' || c == '<' || c == '>') && i+1 < len(s) && s[i+1] == '(':
			in := &frame{parser: &parser{src: s, i: i, depth: f.depth + 1, flags: f.flags}}
			if in.depth > maxDepth {
				return errDepth
			}
			var err error
			switch c {
			case '`':
				err = in.backtick(false)
			case '$':
				err = in.dollar(false)
			default:
				err = in.nested()
			}
			if err != nil {
				return err
			}
			f.cmds = append(f.cmds, in.cmds...)
			i = in.i - 1
		}
	}
	return nil
}

// match returns the index of the bracket that closes one opened just
// before from, skipping quotes.
func match(s string, from int, open, close byte) (int, error) {
	depth := 1
	for i := from; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\':
			i++
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return 0, ErrUnterminated
			}
			i += end + 1
		case '"':
			j := i + 1
			for j < len(s) && s[j] != '"' {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(s) {
				return 0, ErrUnterminated
			}
			i = j
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return 0, ErrUnterminated
}

// endCommand finishes the current command and its substitutions.
func (f *frame) endCommand() {
	f.endWord()
	words, spans, dynamic, braces := f.words, f.spans, f.dynamic, f.braces
	// Keywords and assignments are such only without quotes.
	raw := func() string { return f.src[spans[0][0]:spans[0][1]] }
	// Drop keywords and harmless leading assignments. Other assignments
	// stay in the text.
	from, to, assigns := -1, 0, false
	first, last := -1, 0 // the assignments, with harmless ones
	timed := false       // the word before is time
	for len(words) > 0 {
		if m := assignment.FindStringSubmatch(raw()); m != nil {
			// Where time is not a keyword, as in a plain sh, after a pipe or
			// after another assignment, it is a program that runs the next
			// word, even one such as LANG=/x.
			if timed || m[2] != "" {
				f.unclear = true
			}
			if first < 0 {
				first = spans[0][0]
			}
			last = spans[0][1]
			if !harmless(raw()) {
				assigns = true
				if from < 0 {
					from = spans[0][0]
				}
				to = spans[0][1]
			}
		} else if !keywords[raw()] || from >= 0 {
			break
		}
		timed = raw() == "time"
		words, spans, dynamic, braces = words[1:], spans[1:], dynamic[1:], braces[1:]
	}
	if len(words) == 0 && first >= 0 {
		assigns, from, to = true, first, last
	}
	if len(words) > 0 && (special[raw()] || strings.HasPrefix(raw(), "-")) {
		f.unclear = true // the latter are options of time
	}
	c := Command{Assigns: assigns, Writes: f.writes}
	switch {
	case len(words) > 0 && !(len(words) == 1 && closers[raw()]) || assigns:
		if from < 0 {
			from = spans[0][0]
		}
		if len(spans) > 0 {
			to = spans[len(spans)-1][1]
		}
		c.Words, c.Dynamic, c.Braces = slices.Clone(words), slices.Clone(dynamic), slices.Clone(braces)
		c.Text = strings.TrimSpace(f.src[from:to])
		f.out = append(f.out, c)
	case f.writes:
		// > file, or that of a group: { ...; } > file.
		c.Text = strings.TrimSpace(f.src[f.redirAt:f.redirEnd])
		f.out = append(f.out, c)
	}
	f.out = append(f.out, f.cmds...)
	f.words, f.spans, f.dynamic, f.braces, f.cmds = nil, nil, nil, nil, nil
	f.writes, f.redirect, f.redirAt, f.both = false, 0, -1, false
}
