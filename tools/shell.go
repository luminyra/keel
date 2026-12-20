package tools

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// shCommand is one simple command of a shell line.
type shCommand struct {
	// text is the command as written, without leading variable
	// assignments and redirections of the line it belongs to.
	text string
	// words are the command's words with quotes removed; redirection
	// targets are not words.
	words []string
	// dynamic reports, for each word, that the shell expands it into text
	// the line does not show: a parameter, a command substitution or an
	// unquoted glob.
	dynamic []bool
	// assigns reports leading variable assignments other than harmless
	// ones such as LANG, which can change what a command runs.
	assigns bool
	// writes reports an output redirection to a file other than
	// /dev/null.
	writes bool
}

// SplitCommands splits a shell command line into its simple commands, as
// written, at the operators && || ; | & and newlines. Commands inside
// $(...), backticks, <(...), subshell parentheses and those nested in
// ${...} and $((...)) are listed as commands of their own; here-document
// bodies are skipped. Keywords such as "if" and "do" are left out, and so
// are leading assignments of harmless variables such as LANG and TZ; other
// assignments stay part of the command, so that a rule for "git diff" does
// not cover "GIT_EXTERNAL_DIFF=x git diff". It fails on unterminated quotes
// and substitutions.
func SplitCommands(line string) ([]string, error) {
	cmds, err := shSplit(line)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, c.text)
	}
	return out, nil
}

var errShUnterminated = errors.New("unterminated quote or substitution in the command")

// shKeywords are reserved words that may start a command and are dropped.
var shKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true,
	"until": true, "!": true, "time": true, "{": true,
}

// shClosers are reserved words that end a compound command; alone they are
// not commands.
var shClosers = map[string]bool{"fi": true, "done": true, "esac": true, "}": true}

var shAssignment = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(\[[^]]*\])?\+?=`)

// shHarmlessVars are variables whose assignment before a command changes
// nothing it runs or writes. LC_* variables count too.
var shHarmlessVars = map[string]bool{
	"LANG": true, "LANGUAGE": true, "TZ": true, "NO_COLOR": true, "FORCE_COLOR": true,
	"CLICOLOR": true, "CLICOLOR_FORCE": true, "COLUMNS": true, "LINES": true,
}

// shHarmless reports whether an assignment word sets a harmless variable.
func shHarmless(word string) bool {
	m := shAssignment.FindStringSubmatch(word)
	return m != nil && m[2] == "" && (shHarmlessVars[m[1]] || strings.HasPrefix(m[1], "LC_"))
}

// shLexer splits one line. Nested substitutions recurse with a new lexer.
type shLexer struct {
	src  string
	i    int
	out  []shCommand
	cmds []shCommand // substitutions found in the current command

	// The command being read.
	start    int         // source offset of the command's first byte
	words    []string    // unquoted words
	offsets  [][2]int    // source span of each word
	dynamic  []bool      // each word is expanded by the shell
	word     []byte      // the word being read, unquoted
	inWord   bool        // a word is being read
	dyn      bool        // the word being read is expanded by the shell
	wordAt   int         // source offset of the word being read
	redirect int         // 0 none, 1 output target expected, 2 input target expected
	writes   bool        // output redirected to a file
	heredocs []shHeredoc // here-documents whose bodies follow the line
}

type shHeredoc struct {
	delim string
	tabs  bool // <<- strips leading tabs
}

func shSplit(line string) ([]shCommand, error) {
	l := &shLexer{src: line}
	if err := l.run(); err != nil {
		return nil, err
	}
	return l.out, nil
}

func (l *shLexer) run() error {
	l.start = 0
	for l.i < len(l.src) {
		c := l.src[l.i]
		switch {
		case c == '\\':
			if l.i+1 < len(l.src) && l.src[l.i+1] == '\n' {
				l.endWord()
				l.i += 2
				continue
			}
			l.begin()
			if l.i+1 < len(l.src) {
				l.word = append(l.word, l.src[l.i+1])
				l.i += 2
			} else {
				l.i++
			}
		case c == '\'':
			l.begin()
			end := strings.IndexByte(l.src[l.i+1:], '\'')
			if end < 0 {
				return errShUnterminated
			}
			l.word = append(l.word, l.src[l.i+1:l.i+1+end]...)
			l.i += end + 2
		case c == '"':
			l.begin()
			if err := l.double(); err != nil {
				return err
			}
		case c == '`':
			l.begin()
			if err := l.backtick(); err != nil {
				return err
			}
		case c == '$' && l.peek(1) == '(':
			l.begin()
			if err := l.dollarParen(); err != nil {
				return err
			}
		case c == '$' && l.peek(1) == '{':
			l.begin()
			end, err := shMatch(l.src, l.i+2, '{', '}')
			if err != nil {
				return err
			}
			// ${x:-$(cmd)} runs cmd.
			if err := l.scan(l.src[l.i+2 : end]); err != nil {
				return err
			}
			l.dyn = true
			l.word = append(l.word, l.src[l.i:end+1]...)
			l.i = end + 1
		case (c == '<' || c == '>') && l.peek(1) == '(':
			// Process substitution: the inner command runs.
			l.begin()
			end, err := shMatch(l.src, l.i+2, '(', ')')
			if err != nil {
				return err
			}
			if err := l.nested(l.src[l.i+2 : end]); err != nil {
				return err
			}
			l.dyn = true
			l.word = append(l.word, l.src[l.i:end+1]...)
			l.i = end + 1
		case c == ' ' || c == '\t' || c == '\r':
			l.endWord()
			l.i++
		case c == '#' && !l.inWord:
			for l.i < len(l.src) && l.src[l.i] != '\n' {
				l.i++
			}
		case c == '\n':
			l.endCommand()
			l.i++
			l.skipHeredocs()
			l.start = l.i
		case c == ';' || c == '|' || c == '(' || c == ')':
			l.endCommand()
			l.i++
			for l.i < len(l.src) && (l.src[l.i] == ';' || l.src[l.i] == '|' || l.src[l.i] == '&') {
				l.i++
			}
			l.start = l.i
		case c == '&':
			if l.peek(1) == '>' {
				// &> and &>> redirect both outputs.
				l.endWord()
				l.i++
				l.redirOut()
				continue
			}
			l.endCommand()
			l.i++
			if l.i < len(l.src) && l.src[l.i] == '&' {
				l.i++
			}
			l.start = l.i
		case c == '>':
			l.fdPrefix()
			l.redirOut()
		case c == '<':
			l.fdPrefix()
			l.redirIn()
		default:
			l.begin()
			if c == '*' || c == '?' || c == '[' || c == '$' && shParamStart(l.peek(1)) {
				l.dyn = true
			}
			l.word = append(l.word, c)
			l.i++
		}
	}
	l.endCommand()
	return nil
}

// shParamStart reports whether c, after a "$", starts a parameter.
func shParamStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		strings.IndexByte("@*#?$!-", c) >= 0
}

func (l *shLexer) peek(n int) byte {
	if l.i+n < len(l.src) {
		return l.src[l.i+n]
	}
	return 0
}

// begin starts a word at the current position if none is being read.
func (l *shLexer) begin() {
	if !l.inWord {
		l.inWord, l.wordAt, l.word, l.dyn = true, l.i, l.word[:0], false
	}
}

// endWord finishes the current word: as a redirection target or a word.
func (l *shLexer) endWord() {
	if !l.inWord {
		return
	}
	w := string(l.word)
	l.inWord = false
	switch l.redirect {
	case 1:
		if w != "/dev/null" && w != "/dev/stdout" && w != "/dev/stderr" {
			l.writes = true
		}
		l.redirect = 0
		return
	case 2:
		l.redirect = 0
		return
	}
	l.words = append(l.words, w)
	l.offsets = append(l.offsets, [2]int{l.wordAt, l.i})
	l.dynamic = append(l.dynamic, l.dyn)
}

// fdPrefix turns a word of digits right before a redirection into its file
// descriptor rather than an argument, as in 2>&1.
func (l *shLexer) fdPrefix() {
	if l.inWord && l.wordAt+len(l.word) == l.i && len(l.word) > 0 && strings.Trim(string(l.word), "0123456789") == "" {
		l.inWord = false
		return
	}
	l.endWord()
}

func (l *shLexer) redirOut() {
	l.i++ // '>'
	switch l.peek(0) {
	case '>', '|':
		l.i++
	case '&':
		// >&2 duplicates a descriptor; >&file (rare) is a file.
		l.i++
		j := l.i
		for j < len(l.src) && (l.src[j] >= '0' && l.src[j] <= '9' || l.src[j] == '-') {
			j++
		}
		if j > l.i {
			l.i = j
			return
		}
	}
	l.redirect = 1
}

func (l *shLexer) redirIn() {
	l.i++ // '<'
	switch {
	case l.peek(0) == '<' && l.peek(1) == '<':
		l.i += 2 // here-string: the next word is data
		l.redirect = 2
	case l.peek(0) == '<':
		l.i++
		tabs := false
		if l.peek(0) == '-' {
			tabs = true
			l.i++
		}
		for l.i < len(l.src) && (l.src[l.i] == ' ' || l.src[l.i] == '\t') {
			l.i++
		}
		j := l.i
		for j < len(l.src) && !strings.ContainsRune(" \t\n;&|<>()", rune(l.src[j])) {
			j++
		}
		delim := strings.NewReplacer(`'`, "", `"`, "", `\`, "").Replace(l.src[l.i:j])
		l.i = j
		if delim != "" {
			l.heredocs = append(l.heredocs, shHeredoc{delim: delim, tabs: tabs})
		}
	case l.peek(0) == '>':
		// <> opens the file for reading and writing, creating it.
		l.i++
		l.redirect = 1
	case l.peek(0) == '&':
		l.i++
		l.redirect = 2
	default:
		l.redirect = 2
	}
}

// skipHeredocs skips the bodies of the here-documents of the line just
// ended.
func (l *shLexer) skipHeredocs() {
	for _, h := range l.heredocs {
		for l.i < len(l.src) {
			end := strings.IndexByte(l.src[l.i:], '\n')
			line := l.src[l.i:]
			if end >= 0 {
				line = l.src[l.i : l.i+end]
				l.i += end + 1
			} else {
				l.i = len(l.src)
			}
			if h.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.delim {
				break
			}
		}
	}
	l.heredocs = nil
}

// double reads a double-quoted string, recursing into substitutions.
func (l *shLexer) double() error {
	l.i++ // opening quote
	for l.i < len(l.src) {
		c := l.src[l.i]
		switch {
		case c == '"':
			l.i++
			return nil
		case c == '\\' && l.i+1 < len(l.src):
			if strings.IndexByte("\"\\$`\n", l.src[l.i+1]) >= 0 {
				if l.src[l.i+1] != '\n' {
					l.word = append(l.word, l.src[l.i+1])
				}
			} else {
				l.word = append(l.word, c, l.src[l.i+1])
			}
			l.i += 2
		case c == '`':
			if err := l.backtick(); err != nil {
				return err
			}
		case c == '$' && l.peek(1) == '(':
			if err := l.dollarParen(); err != nil {
				return err
			}
		default:
			if c == '$' && (l.peek(1) == '{' || shParamStart(l.peek(1))) {
				l.dyn = true
			}
			l.word = append(l.word, c)
			l.i++
		}
	}
	return errShUnterminated
}

func (l *shLexer) backtick() error {
	j := l.i + 1
	for j < len(l.src) && l.src[j] != '`' {
		if l.src[j] == '\\' {
			j++
		}
		j++
	}
	if j >= len(l.src) {
		return errShUnterminated
	}
	inner := strings.ReplaceAll(l.src[l.i+1:j], "\\`", "`")
	if err := l.nested(inner); err != nil {
		return err
	}
	l.dyn = true
	l.word = append(l.word, l.src[l.i:j+1]...)
	l.i = j + 1
	return nil
}

func (l *shLexer) dollarParen() error {
	end, err := shMatch(l.src, l.i+2, '(', ')')
	if err != nil {
		return err
	}
	if l.peek(2) == '(' {
		// $(( arithmetic )) is no command, but substitutions inside it run.
		err = l.scan(l.src[l.i+3 : end])
	} else {
		err = l.nested(l.src[l.i+2 : end])
	}
	if err != nil {
		return err
	}
	l.dyn = true
	l.word = append(l.word, l.src[l.i:end+1]...)
	l.i = end + 1
	return nil
}

// scan finds the substitutions in text that is not itself a command, such
// as an arithmetic expression or a parameter expansion, and keeps their
// commands for the current command.
func (l *shLexer) scan(s string) error {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return errShUnterminated
			}
			i += end + 1
		case c == '`':
			j := i + 1
			for j < len(s) && s[j] != '`' {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(s) {
				return errShUnterminated
			}
			if err := l.nested(strings.ReplaceAll(s[i+1:j], "\\`", "`")); err != nil {
				return err
			}
			i = j
		case (c == '$' || c == '<' || c == '>') && i+1 < len(s) && s[i+1] == '(':
			end, err := shMatch(s, i+2, '(', ')')
			if err != nil {
				return err
			}
			if c == '$' && i+2 < len(s) && s[i+2] == '(' {
				err = l.scan(s[i+3 : end])
			} else {
				err = l.nested(s[i+2 : end])
			}
			if err != nil {
				return err
			}
			i = end
		}
	}
	return nil
}

// nested splits a substitution's commands and keeps them for the current
// command.
func (l *shLexer) nested(inner string) error {
	cmds, err := shSplit(inner)
	if err != nil {
		return err
	}
	l.cmds = append(l.cmds, cmds...)
	return nil
}

// shMatch returns the index of the bracket that closes one opened just
// before from, skipping quotes.
func shMatch(s string, from int, open, close byte) (int, error) {
	depth := 1
	for i := from; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\':
			i++
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return 0, errShUnterminated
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
				return 0, errShUnterminated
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
	return 0, errShUnterminated
}

// endCommand finishes the current command and its substitutions.
func (l *shLexer) endCommand() {
	l.endWord()
	words, offsets, dynamic := l.words, l.offsets, l.dynamic
	// Drop keywords and harmless leading assignments. Other assignments
	// stay in the text.
	from, to, assigns := -1, 0, false
	for len(words) > 0 {
		if shAssignment.MatchString(words[0]) {
			if !shHarmless(words[0]) {
				assigns = true
				if from < 0 {
					from = offsets[0][0]
				}
				to = offsets[0][1]
			}
		} else if !shKeywords[words[0]] || from >= 0 {
			break
		}
		words, offsets, dynamic = words[1:], offsets[1:], dynamic[1:]
	}
	if len(words) > 0 && !(len(words) == 1 && shClosers[words[0]]) || assigns {
		if from < 0 {
			from = offsets[0][0]
		}
		if len(offsets) > 0 {
			to = offsets[len(offsets)-1][1]
		}
		text := strings.TrimSpace(l.src[from:to])
		l.out = append(l.out, shCommand{text: text, words: slices.Clone(words), dynamic: slices.Clone(dynamic), writes: l.writes, assigns: assigns})
	}
	l.out = append(l.out, l.cmds...)
	l.words, l.offsets, l.dynamic, l.cmds, l.writes, l.redirect = nil, nil, nil, nil, false, 0
}

// shSafe reports whether every command of a line only reads.
func shSafe(cmds []shCommand) bool {
	if len(cmds) == 0 {
		return false
	}
	for _, c := range cmds {
		if c.writes || c.assigns || !shReadOnly(c.words, c.dynamic) {
			return false
		}
	}
	return true
}

// shSimpleReaders are commands that only read whatever their arguments,
// even arguments the shell expands from a glob or substitution.
var shSimpleReaders = map[string]bool{
	"ls": true, "pwd": true, "cat": true, "head": true, "tail": true, "wc": true,
	"echo": true, "which": true, "whereis": true, "type": true,
	"stat": true, "du": true, "df": true, "cut": true,
	"tr": true, "diff": true, "cmp": true, "grep": true, "egrep": true, "fgrep": true,
	"true": true, "false": true, "whoami": true, "id": true, "uname": true,
	"basename": true, "dirname": true, "realpath": true, "readlink": true,
	"printenv": true, "seq": true, "nl": true, "column": true, "jq": true,
	"md5sum": true, "md5": true, "shasum": true, "sha1sum": true, "sha256sum": true,
	"od": true, "hexdump": true, "strings": true, "test": true, "[": true,
	"cd": true, "wait": true, "sleep": true, "uptime": true, "groups": true,
	"lsof": true, "ps": true, "pgrep": true, "comm": true,
}

// shVersionTools answer --version and nothing else safely.
var shVersionTools = map[string]bool{
	"node": true, "npm": true, "pnpm": true, "yarn": true, "bun": true, "deno": true,
	"python": true, "python3": true, "ruby": true, "rustc": true, "cargo": true,
	"java": true, "gcc": true, "clang": true, "make": true, "go": true, "git": true,
	"docker": true, "kubectl": true, "terraform": true, "swift": true, "dotnet": true,
}

// shSystemDirs are the directories a command named by its path may be in
// and still count as the system's.
var shSystemDirs = []string{"/bin/", "/usr/bin/", "/sbin/", "/usr/sbin/"}

var shSedScript = regexp.MustCompile(`^[0-9,$p;\s]+$`)

// shLong reports whether arg is a long option that getopt_long-style
// parsers read as one of names, which they accept abbreviated: "--out=f"
// is "--output=f".
func shLong(arg string, names ...string) bool {
	name, _, _ := strings.Cut(arg, "=")
	if len(name) < 3 || !strings.HasPrefix(name, "--") {
		return false
	}
	return slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, name) })
}

// shShort reports whether arg is a group of short options, as in "-uo",
// that includes one of letters.
func shShort(arg, letters string) bool {
	return len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.ContainsAny(arg[1:], letters)
}

// shGoFlag returns the name of a go command flag, which takes one or two
// dashes: "-toolexec=x" and "--toolexec" are both "toolexec".
func shGoFlag(arg string) string {
	if !strings.HasPrefix(arg, "-") {
		return ""
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(arg[1:], "-"), "=")
	return name
}

// shReadOnly reports whether one command, as words, only reads. dynamic
// marks the words the shell expands.
func shReadOnly(w []string, dynamic []bool) bool {
	if len(w) == 0 || slices.Index(dynamic, true) == 0 {
		return false
	}
	name := w[0]
	if strings.Contains(name, "/") {
		// A path names this program only in the system's directories:
		// ./ls or bin/cat may be anything.
		dir, base, _ := strings.CutLast(name, "/")
		if !slices.Contains(shSystemDirs, dir+"/") {
			return false
		}
		name = base
	}
	args := w[1:]
	if len(args) == 1 && shVersionTools[name] {
		switch args[0] {
		case "--version", "-v", "-V", "version", "-version":
			return true
		}
	}
	if shSimpleReaders[name] {
		return true
	}
	// The other commands have options that write or run programs, and an
	// expanded word may turn out to be one: sort * with a file named
	// --compress-program=sh.
	if slices.Contains(dynamic, true) {
		return false
	}
	switch name {
	case "printf":
		// -v assigns a variable, such as PATH for the next command.
		return len(args) == 0 || !strings.HasPrefix(args[0], "-v")
	case "file":
		// -C compiles a magic file, writing it.
		return !slices.ContainsFunc(args, func(a string) bool { return shShort(a, "C") || shLong(a, "--compile") })
	case "tree":
		// -o writes the listing to a file; -R writes one in every directory.
		return !slices.ContainsFunc(args, func(a string) bool { return shShort(a, "oR") || shLong(a, "--output") })
	case "sort":
		return !slices.ContainsFunc(args, func(a string) bool {
			return shShort(a, "o") || shLong(a, "--output", "--compress-program")
		})
	case "uniq":
		n := 0
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				n++
			}
		}
		return n <= 1
	case "rg":
		return !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--pre") })
	case "find":
		for _, a := range args {
			switch a {
			case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
				return false
			}
		}
		return true
	case "date":
		return !slices.ContainsFunc(args, func(a string) bool { return shShort(a, "s") || shLong(a, "--set") })
	case "env":
		return len(args) == 0
	case "hostname":
		return len(args) == 0
	case "sed":
		n, script := false, ""
		for _, a := range args {
			switch {
			case a == "-n":
				n = true
			case strings.HasPrefix(a, "-"):
				return false
			case script == "":
				script = a
			}
		}
		return n && script != "" && shSedScript.MatchString(script)
	case "git":
		return shGitReadOnly(args)
	case "go":
		return shGoReadOnly(args)
	}
	return false
}

// shGoReadOnly reports whether a go command only reads.
func shGoReadOnly(args []string) bool {
	if len(args) == 0 {
		return false
	}
	flags := func(bad ...string) bool {
		return !slices.ContainsFunc(args[1:], func(a string) bool { return slices.Contains(bad, shGoFlag(a)) })
	}
	switch args[0] {
	case "version":
		return true
	case "list":
		// -export and -compiled build packages, -toolexec and -exec run
		// any program.
		return flags("toolexec", "exec", "export", "compiled")
	case "doc":
		// -http downloads and runs a documentation server.
		return flags("http")
	case "env":
		return flags("w", "u")
	}
	return false
}

func shGitReadOnly(args []string) bool {
	// Global options before the subcommand. --git-dir and --work-tree are
	// out: a repository the agent wrote can configure programs to run.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch {
		case args[0] == "-C" && len(args) > 1:
			args = args[2:]
		case args[0] == "--no-pager":
			args = args[1:]
		default:
			return false // -c can set a pager or an alias that runs anything
		}
	}
	if len(args) == 0 {
		return false
	}
	sub, rest := args[0], args[1:]
	if slices.ContainsFunc(rest, func(a string) bool {
		return a == "-o" || shLong(a, "--output", "--ext-diff", "--open-files-in-pager")
	}) {
		return false
	}
	switch sub {
	case "grep":
		// -O runs the given program on the matching files.
		return !slices.ContainsFunc(rest, func(a string) bool { return shShort(a, "O") })
	case "status", "diff", "log", "show", "rev-parse", "ls-files", "blame", "describe",
		"shortlog", "ls-tree", "cat-file", "rev-list", "show-ref", "reflog", "merge-base":
		return sub != "reflog" || len(rest) == 0 || rest[0] == "show"
	case "branch":
		takesValue := false
		for _, a := range rest {
			switch {
			case takesValue:
				takesValue = false
			case a == "--contains", a == "--no-contains", a == "--merged", a == "--no-merged", a == "--points-at":
				takesValue = true
			case slices.Contains([]string{"-a", "-r", "-v", "-vv", "--list", "-l", "--show-current", "--all", "--remotes", "--no-color", "--color"}, a),
				strings.HasPrefix(a, "--contains="), strings.HasPrefix(a, "--merged="), strings.HasPrefix(a, "--sort="), strings.HasPrefix(a, "--format="):
			default:
				return false
			}
		}
		return true
	case "tag":
		return len(rest) == 0 || rest[0] == "-l" || rest[0] == "--list"
	case "remote":
		return len(rest) == 0 || (len(rest) == 1 && rest[0] == "-v")
	}
	return false
}
