package tools

import (
	"regexp"
	"slices"
	"strings"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/program"
	"github.com/luminyra/keel/internal/shell"
)

// SplitCommands splits a shell command line into its simple commands, as
// written, at the operators && || ; | & and newlines. Commands inside
// $(...), backticks, <(...), subshell parentheses, here-documents and those
// nested in ${...} and $((...)) are listed as commands of their own. Keywords
// such as "if" and "do" are left out, and so are assignments of harmless
// variables such as LANG and TZ before a command; other assignments stay part
// of the command, so that a rule for "git diff" does not cover
// "GIT_EXTERNAL_DIFF=x git diff". Assignments without a command are listed,
// and so is a redirection to a file that belongs to no command, or to a group
// of them. It fails on unterminated quotes and substitutions.
//
// The list may lack commands when the line has syntax that keel does not
// follow in full. For permission rules, use [CommandScope], which says so.
func SplitCommands(line string) ([]string, error) {
	l, err := shell.Parse(line)
	if err != nil {
		return nil, err
	}
	return shTexts(l), nil
}

func shTexts(l shell.Line) []string {
	out := make([]string, 0, len(l.Commands))
	for _, c := range l.Commands {
		out = append(out, c.Text)
	}
	return out
}

// CommandScope returns what a shell command line touches, for the scope of
// tools that run command lines by other means than [Bash]: its Commands, and
// whether they are Unclear. It never reports the line as Safe.
func CommandScope(line string) (keel.Scope, error) {
	l, err := shell.Parse(line)
	if err != nil {
		return keel.Scope{}, err
	}
	return shScope(line, l), nil
}

func shScope(line string, l shell.Line) keel.Scope {
	// Which program runs is not known if the shell expands its name.
	expands := func(c shell.Command) bool { return len(c.Dynamic) > 0 && c.Dynamic[0] }
	sc := keel.Scope{Commands: shTexts(l), Unclear: l.Unclear || slices.ContainsFunc(l.Commands, expands)}
	if len(sc.Commands) == 0 {
		sc.Commands = []string{strings.TrimSpace(line)}
	}
	return sc
}

// shSafe reports whether line, which l is of, is plain, keel follows it in
// full and every command of it only reads.
func shSafe(line string, l shell.Line) bool {
	if !shPlain(line) || l.Unclear || l.Complex || len(l.Commands) == 0 {
		return false
	}
	for _, c := range l.Commands {
		if c.Writes || c.Assigns || !shReadOnly(c.Words, c.Dynamic) {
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
	"od": true, "hexdump": true, "strings": true,
	"cd": true, "sleep": true, "uptime": true, "groups": true,
	"ps": true, "pgrep": true, "comm": true,
}

// shVersionArgs are the arguments with which tools only print their
// version. Many take "version" for a script or target of that name, and
// some, such as docker and npm, ask a server. Tools that a file in the
// project can replace with another version of themselves, such as yarn, pnpm,
// cargo and dotnet, are not here, nor are terraform and kubectl, which go
// to the network.
var shVersionArgs = map[string][]string{
	"node": {"--version", "-v"}, "npm": {"--version", "-v"},
	"bun": {"--version", "-v"}, "deno": {"--version", "-V"},
	"python": {"--version", "-V"}, "python3": {"--version", "-V"},
	"ruby": {"--version", "-v"}, "java": {"--version", "-version"},
	"gcc": {"--version"}, "clang": {"--version"}, "swift": {"--version"},
	"make": {"--version", "-v"}, "go": {"version"}, "git": {"--version", "version", "-v"},
	"docker": {"--version", "-v"},
}

// shSedScript matches scripts of p, q and = with addresses. In a regular
// expression there is no backslash or bracket, as not every sed agrees on
// where it ends then.
var shSedScript = regexp.MustCompile(`^\s*(?:(?:[0-9]+|\$|/[^/\\\[\n]*/)(?:,(?:[0-9]+|\$|/[^/\\\[\n]*/))?\s*)?[pq=]?\s*(?:[;\n]\s*(?:(?:[0-9]+|\$|/[^/\\\[\n]*/)(?:,(?:[0-9]+|\$|/[^/\\\[\n]*/))?\s*)?[pq=]?\s*)*$`)

// shLsofNumeric matches a first argument of lsof with the option n. Later
// ones may be the value of another option.
var shLsofNumeric = regexp.MustCompile(`^-[bltP]*n`)

// shGitSignature matches the placeholders of git's formats that run gpg.
var shGitSignature = regexp.MustCompile(`%[-+ ]?G|%\(\*?signature`)

var shGitBranchFlags = regexp.MustCompile(`^-[arv]+$`)

var shPrintfAssigns = regexp.MustCompile(`%[^A-Za-z%\\]*[hlLjtzq]*n`)

const shDigits = "0123456789"

// shOptions are the options of a command that neither write nor run
// anything.
type shOptions struct {
	flags  string          // short options
	valued string          // short options that take the rest of the word as value
	long   map[string]bool // long options, without the dashes
}

func shLong(names string) map[string]bool {
	m := map[string]bool{}
	for n := range strings.FieldsSeq(names) {
		m[n] = true
	}
	return m
}

// cover reports whether all options among args are known. It takes every
// word with a dash for an option, also after "--" and as the value of
// another option: which of them are is up to the command.
func (o shOptions) cover(args []string) bool {
	for _, a := range args {
		if name, ok := strings.CutPrefix(a, "--"); ok {
			if name, _, _ = strings.Cut(name, "="); name != "" && !o.long[name] {
				return false
			}
			continue
		}
		short, ok := strings.CutPrefix(a, "-")
		for i := 0; ok && i < len(short); i++ {
			if strings.IndexByte(o.valued, short[i]) >= 0 {
				break
			}
			if strings.IndexByte(o.flags, short[i]) < 0 {
				return false
			}
		}
	}
	return true
}

var (
	// Not here: --compress-program, -o and -T.
	shSortOptions = shOptions{"bdfghiMnRrVcCmsuz" + shDigits, "ktS", shLong(`ignore-leading-blanks dictionary-order
		ignore-case general-numeric-sort ignore-nonprinting month-sort human-numeric-sort numeric-sort random-sort
		reverse sort version-sort check key merge stable field-separator unique zero-terminated buffer-size parallel`)}
	// Not here: -C, which writes a compiled magic file, and -z, which runs
	// programs that decompress.
	shFileOptions = shOptions{"bhiIkLNrs0", "", shLong(`brief mime mime-type mime-encoding dereference no-dereference
		extension keep-going raw no-pad print0`)}
	// Not here: -o, and -R, which writes a file in every directory.
	shTreeOptions = shOptions{"adfilxpsughDFNQqvtcUrnCASLPIJX" + shDigits, "", shLong(`noreport dirsfirst filesfirst
		prune gitignore du si inodes device charset filelimit timefmt sort matchdirs ignore-case metafirst info`)}
	// Not here: -s, which sets the clock, and -f, which does on macOS.
	shDateOptions = shOptions{"ujnR", "drvI", shLong("date utc universal iso-8601 rfc-3339 rfc-email reference")}
	// Not here: --pre and --hostname-bin, which run a program, and -z,
	// which runs those that decompress.
	shRgOptions = shOptions{"FHILNPSUVabchilnopqsuvwx.0" + shDigits, "ABCEMTdefgjmrt", shLong(`after-context before-context
		context color colors column count count-matches crlf debug encoding engine field-context-separator
		field-match-separator file files files-with-matches files-without-match fixed-strings follow glob
		glob-case-insensitive heading no-heading help hidden no-hidden iglob ignore no-ignore no-ignore-dot
		no-ignore-exclude no-ignore-files no-ignore-global no-ignore-messages no-ignore-parent no-ignore-vcs
		ignore-case ignore-file include-zero invert-match json line-buffered line-number no-line-number line-regexp
		max-columns max-columns-preview max-count max-depth max-filesize mmap no-mmap multiline multiline-dotall
		no-config no-messages no-unicode null null-data one-file-system only-matching passthru path-separator pcre2
		pretty quiet regexp replace smart-case case-sensitive sort sortr stats text threads trim type type-not
		type-list unrestricted version vimgrep with-filename no-filename word-regexp`)}
	// The options of git's read-only subcommands. Not here: --output,
	// --ext-diff and --open-files-in-pager with their short forms, and
	// --show-signature. git also takes long options abbreviated.
	shGitLong = shLong(`stat shortstat numstat compact-summary dirstat summary name-only name-status patch no-patch
		patch-with-stat raw unified oneline graph no-graph decorate no-decorate decorate-refs decorate-refs-exclude all
		branches tags remotes glob exclude pretty format abbrev no-abbrev abbrev-commit no-abbrev-commit date
		relative-date author committer grep all-match invert-grep regexp-ignore-case basic-regexp extended-regexp
		fixed-strings perl-regexp since until after before max-count skip merges no-merges first-parent min-parents
		max-parents not cherry cherry-pick cherry-mark left-right left-only right-only merge walk-reflogs boundary
		simplify-by-decoration full-history dense sparse simplify-merges ancestry-path topo-order date-order
		author-date-order reverse follow cached staged merge-base color no-color color-words color-moved
		no-color-moved word-diff word-diff-regex no-renames find-renames find-copies find-copies-harder
		diff-filter diff-algorithm minimal patience histogram anchored ignore-space-change
		ignore-all-space ignore-space-at-eol ignore-cr-at-eol ignore-blank-lines ignore-matching-lines
		ignore-submodules submodule text binary full-index exit-code quiet check no-ext-diff no-textconv relative
		no-relative src-prefix dst-prefix no-prefix default-prefix function-context inter-hunk-context pickaxe-all
		pickaxe-regex cc combined-all-paths diff-merges no-diff-merges remerge-diff notes no-notes show-pulls
		parents children count objects disk-usage no-walk
		porcelain short branch no-branch long verbose show-stash ahead-behind no-ahead-behind untracked-files ignored
		column no-column renames null
		show-toplevel show-prefix show-cdup git-dir git-common-dir absolute-git-dir git-path is-inside-work-tree
		is-inside-git-dir is-bare-repository is-shallow-repository verify symbolic symbolic-full-name abbrev-ref
		revs-only no-revs no-flags show-superproject-working-tree path-format default end-of-options
		show-object-format
		deleted modified others stage unmerged killed directory no-empty-directory exclude-standard exclude-from
		exclude-per-directory error-unmatch full-name eol deduplicate recurse-submodules
		show-name show-number show-email line-porcelain incremental root ignore-rev ignore-revs-file
		always dirty broken match exact-match candidates contains debug numbered email group full-tree object-only
		batch batch-check batch-command batch-all-objects unordered follow-symlinks buffer
		heads head hash dereference exists octopus is-ancestor independent fork-point
		ignore-case word-regexp invert-match line-number files-with-matches files-without-match max-depth recursive
		no-recursive threads break heading show-function after-context before-context context untracked no-index
		no-exclude-standard and or only-matching`)
	shGitOptions     = shOptions{"abcdefghijklmnpqrstuvwxyzABCDEFGHIJKLMNPQRSTUVWXYZ" + shDigits, "SGLUMCBXnu", shGitLong}
	shGitGrepOptions = shOptions{"acdhHiIlLnpPqrvwWzEFGTo" + shDigits, "ABCefm", shGitLong}
	shGitTagOptions  = shOptions{"ln" + shDigits, "", shLong("list sort format contains no-contains merged no-merged points-at column no-column ignore-case color")}
)

// shFindPrimaries are the options and primaries of find that neither write
// nor run anything.
var shFindPrimaries = shLong(`H L P E X d s x O0 O1 O2 O3 name iname path ipath wholename iwholename regex iregex
	regextype type xtype maxdepth mindepth size empty newer anewer cnewer newermt newerat newerct mtime atime ctime
	mmin amin cmin perm user group uid gid nouser nogroup links inum samefile lname ilname fstype print print0 printf
	ls prune not a and o or xdev mount depth follow true false readable writable executable daystart noleaf quit
	ignore_readdir_race noignore_readdir_race warn nowarn`)

// shFindValue is a number or mode after a dash, as in -mtime -7.
var shFindValue = regexp.MustCompile(`^-([0-9]+[A-Za-z]*|[ugoa]+[=+][rwxXst]+)$`)

// shGoFlags are the flags of go subcommands that neither write nor run
// anything. Not here for list: -export and -compiled, which build packages,
// and -toolexec and -exec, nor -u, -versions and -retracted, which ask the
// module proxy. Not for doc: -http, which downloads and runs a
// documentation server. Not for env: -w and -u.
var shGoFlags = map[string]map[string]bool{
	"version": shLong("m v json"),
	"list":    shLong("json deps m f test find e tags mod reuse"),
	"doc":     shLong("all c cmd short src u"),
	"env":     shLong("json changed"),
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
		if !slices.Contains(program.SystemDirs, dir) {
			return false
		}
		name = base
	}
	args := w[1:]
	if len(args) == 1 && slices.Contains(shVersionArgs[name], args[0]) {
		return true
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
	case "test":
		// -v and -R take a variable, and bash evaluates its subscript:
		// a[$(command)].
		return !slices.ContainsFunc(args, func(a string) bool {
			return a == "-v" || a == "-R" || strings.ContainsAny(a, "[$`")
		})
	case "wait":
		// -p assigns a variable.
		return !slices.ContainsFunc(args, func(a string) bool { return strings.Trim(a, shDigits+"%") != "" })
	case "lsof":
		// -D writes a cache file, and -i @host looks up the name. Without
		// -n, lsof asks a name server about the addresses that it lists.
		return len(args) > 0 && shLsofNumeric.MatchString(args[0]) && !slices.ContainsFunc(args, func(a string) bool {
			return strings.HasPrefix(a, "-") && strings.Contains(a, "D") || strings.Contains(a, "@")
		})
	case "printf":
		// -v and %n assign a variable, such as PATH for the next command.
		return len(args) == 0 || !strings.HasPrefix(args[0], "-v") && !slices.ContainsFunc(args, shPrintfAssigns.MatchString)
	case "file":
		return shFileOptions.cover(args)
	case "tree":
		return shTreeOptions.cover(args)
	case "sort":
		return shSortOptions.cover(args)
	case "uniq":
		// The second file is the output, also if it looks like an option.
		for i := 0; i < len(args); i++ {
			switch a := args[i]; {
			case a == "--":
				return len(args) <= i+2
			case a == "-f" || a == "-s" || a == "-w":
				i++
			case a == "-" || !strings.HasPrefix(a, "-"):
				return i == len(args)-1
			}
		}
		return true
	case "rg":
		return shRgOptions.cover(args)
	case "find":
		return !slices.ContainsFunc(args, func(a string) bool {
			return len(a) > 1 && a[0] == '-' && !shFindPrimaries[a[1:]] && !shFindValue.MatchString(a)
		})
	case "date":
		// An argument without "+" that is no option's value sets the clock.
		for i := 0; i < len(args); i++ {
			switch a := args[i]; {
			case a == "-d", a == "--date", a == "-r", a == "--reference":
				i++
			case !strings.HasPrefix(a, "+") && !strings.HasPrefix(a, "-"):
				return false
			}
		}
		return shDateOptions.cover(args)
	case "env":
		return len(args) == 0
	case "hostname":
		return len(args) == 0
	case "sed":
		n, script := false, false
		for i := 0; i < len(args); i++ {
			switch a := args[i]; {
			case a == "-n":
				n = true
			case a == "-e", a == "-ne":
				n = n || a == "-ne"
				if i++; i == len(args) || !shSedScript.MatchString(args[i]) {
					return false
				}
				script = true
			case strings.HasPrefix(a, "-"):
				return false
			case !script:
				if !shSedScript.MatchString(a) {
					return false
				}
				script = true
			}
		}
		return n && script
	case "git":
		return shGitReadOnly(args)
	case "go":
		return shGoReadOnly(args)
	}
	return false
}

// shGoValued are the flags of go list whose value may be the next argument.
var shGoValued = shLong("f tags reuse")

// shGoModule finds the function of go list's templates that downloads a
// module.
var shGoModule = regexp.MustCompile(`(?s)\{\{.*\bmodule\b`)

// shGoReadOnly reports whether a go command only reads, and does not send
// names from its arguments to a module proxy or the host in them.
func shGoReadOnly(args []string) bool {
	if len(args) == 0 {
		return false
	}
	sub, args := args[0], args[1:]
	known, ok := shGoFlags[sub]
	if !ok {
		return false
	}
	modules, names := false, []string(nil)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if shGoModule.MatchString(a) {
			return false
		}
		if !strings.HasPrefix(a, "-") {
			names = append(names, a)
			continue
		}
		// Flags take one or two dashes.
		name, value, set := strings.Cut(strings.TrimPrefix(a[1:], "-"), "=")
		// -mod=mod updates go.mod.
		if !known[name] || name == "mod" && value != "readonly" && value != "vendor" {
			return false
		}
		modules = modules || name == "m"
		// After the first package there are no flags with values any more.
		if sub == "list" && !set && len(names) == 0 && shGoValued[name] && i+1 < len(args) {
			i++
			if shGoModule.MatchString(args[i]) {
				return false
			}
		}
	}
	return !slices.ContainsFunc(names, func(a string) bool {
		switch sub {
		case "doc":
			return strings.Contains(a, "@") // package@version
		case "list":
			// The path of a package that is not in the standard library starts
			// with a host.
			host, _, _ := strings.Cut(a, "/")
			return modules && a != "all" || strings.Contains(a, "@") || strings.Trim(host, ".") != "" && strings.Contains(host, ".")
		}
		return false
	})
}

func shGitSortsSignature(args []string) bool {
	for i, a := range args {
		if (strings.HasPrefix(a, "--sort=") || i > 0 && args[i-1] == "--sort") && strings.Contains(a, "signature") {
			return true
		}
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
	if len(args) == 0 || slices.ContainsFunc(args, shGitSignature.MatchString) {
		return false
	}
	sub, rest := args[0], args[1:]
	// Sorting by signature runs gpg.
	if (sub == "branch" || sub == "tag") && shGitSortsSignature(rest) {
		return false
	}
	switch sub {
	case "grep":
		// -O runs the given program on the matching files.
		return shGitGrepOptions.cover(rest)
	case "reflog":
		return len(rest) == 0 || rest[0] == "show" && shGitOptions.cover(rest)
	case "stash", "worktree":
		return len(rest) == 1 && rest[0] == "list"
	case "status", "diff", "log", "show", "rev-parse", "ls-files", "blame", "describe",
		"shortlog", "ls-tree", "cat-file", "rev-list", "show-ref", "merge-base":
		return shGitOptions.cover(rest)
	case "branch":
		takesValue, list, names := false, false, false
		for _, a := range rest {
			switch {
			case takesValue:
				takesValue = false
			case a == "--contains", a == "--no-contains", a == "--merged", a == "--no-merged", a == "--points-at":
				takesValue = true
			case a == "--list":
				list = true
			case !strings.HasPrefix(a, "-"):
				names = true // patterns with --list, else a branch to make
			case shGitBranchFlags.MatchString(a), slices.Contains([]string{"-l", "--show-current", "--all", "--remotes", "--no-color", "--color"}, a),
				strings.HasPrefix(a, "--contains="), strings.HasPrefix(a, "--merged="), strings.HasPrefix(a, "--sort="), strings.HasPrefix(a, "--format="):
			default:
				return false
			}
		}
		return list || !names
	case "tag":
		return len(rest) == 0 || (rest[0] == "-l" || rest[0] == "--list") && shGitTagOptions.cover(rest)
	case "remote":
		return len(rest) == 0 || (len(rest) == 1 && rest[0] == "-v")
	}
	return false
}
