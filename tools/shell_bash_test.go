package tools

import (
	"context"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel/internal/shell"
)

// shPieces are what random command lines are made of. The program "mark"
// tells that it ran.
var shPieces = []string{
	"mark", "mark", "mark", "ls", "echo", "echo a", "cat", "true", "comm", "and", "test -v", "x=", "x", "a[", "]", "1",
	" ", " ", " ", " ", " ", "\n", "\n", "\\\n", "\t", "\r", "'", "'", "\"", "\"", "\\", "`", "$", "$x", "$$",
	"$(", "$(", "$((", ")", ")", "))", "(", "((", "${", "${x:-", "}", "{", "{ ", "$[", "$'", "$\"", "<(", "-eq", ",", "..",
	";", ";", "&&", "||", "|", "&", "#", " # ", "!", ">", ">>", ">&", "&>", "<", "<>", "<<<", "2", "1", "f", "/dev/null",
	"<<E\n", "<<'E'\n", "<<-E\n", "<<E", "<<\\E", "\nE\n", "\nE", "E", "=", "[ ", "[[ ", " ]]", "if ", "then ", "fi", "do ", "done",
	"while ", "case x in ", "esac", "for x in a; do ", "function ", "f()", "time ", "coproc ", "exit",
	"LANG=/m ", "LANG+=/m ", "x=/m ", "x[0]=/m ", "LANG='a[$(mark)]'", "LANG", "TZ=", "${LANG@P}", "${LANG}", "${ mark; }", "${x:", "&>/dev/null ", "10", "2-3", "uniq - ",
}

// shLine returns a random line.
func shLine(r *rand.Rand) string {
	var b strings.Builder
	for range 2 + r.IntN(14) {
		b.WriteString(shPieces[r.IntN(len(shPieces))])
	}
	return b.String()
}

// shPlainPieces make lines of which many are plain, with what shells may
// take for syntax in quotes and comments.
var shPlainPieces = []string{
	"echo ", "echo ", "ls ", "true", "true;", "cat f ", "comm ", "mark", "mark ", " mark ", "a ", "a", "\u932f", "$x ", "${x}", "$?", "f=1 ", "-n ",
	"\n", "\n", "; ", " ; ", ";", " && ", " || ", " | ", "&", " ", " ", "# ", "#", "\n# ", ";# ", "\n#",
	"$(", "$(", "$(true\n", ")", ")", " )", "(", "(", "\\(", "\\)", "\\'", "\\\"", "\\\\", "\\ ", "\\;",
	"'", "'", "\"", "\"", "'a'", "\"a\"", "'('", "')'", "'\"'", "\"'\"", "'#'", "`", "'`'", "case ", " in ", " esac", ">/dev/null ", " 2>&1 ", " <f ", "*", "?", "[a]", "{", "}", "a{",
}

func shPlainLine(r *rand.Rand) string {
	var b strings.Builder
	b.WriteString([]string{"echo ", "true", "ls ", "echo $(", "echo \"$(", "# "}[r.IntN(6)])
	for range 2 + r.IntN(12) {
		b.WriteString(shPlainPieces[r.IntN(len(shPlainPieces))])
	}
	return b.String()
}

// shAssigns are directories in which the probe has a program m that does the
// same as mark. The paths of these programs look like assignments.
var shAssigns = []string{"LANG=", "LANG+=", "TZ=", "x=", "x+=", "x[0]="}

// shProbe runs a line in a directory that has only shAssigns. It reports
// whether mark ran, and what the line left in the directory.
type shProbe struct {
	shell, dir, log string
	env             []string
}

func newShProbe(t testing.TB, name string) *shProbe {
	bash, err := exec.LookPath(name)
	if err != nil {
		t.Skip(name + " is not installed")
	}
	root := t.TempDir()
	p := &shProbe{shell: bash, dir: filepath.Join(root, "work"), log: filepath.Join(root, "log")}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "mark"), []byte("#!"+bash+"\necho x >> '"+p.log+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ls", "cat", "comm", "uniq"} {
		if from, err := exec.LookPath(name); err == nil {
			if err := os.Symlink(from, filepath.Join(bin, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Some systems have no program time.
	if err := os.WriteFile(filepath.Join(bin, "time"), []byte("#!"+bash+"\n\"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p.env = []string{"PATH=" + bin, "HOME=" + p.dir, "LC_ALL=C"}
	// The probe itself must notice both.
	if marked, left := p.run(t, "mark; echo a > f"); !marked || !slices.Equal(left, []string{"f"}) {
		t.Fatalf("the probe saw mark: %v, left %q", marked, left)
	}
	return p
}

func (p *shProbe) run(t testing.TB, line string) (marked bool, left []string) {
	if err := os.RemoveAll(p.dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range shAssigns {
		if err := os.Mkdir(filepath.Join(p.dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(filepath.Dir(p.dir), "bin", "mark"), filepath.Join(p.dir, name, "m")); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Remove(p.log)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.shell, "-c", line)
	cmd.Dir, cmd.Env, cmd.WaitDelay = p.dir, p.env, time.Second
	bashGroup(cmd)
	cmd.Cancel = func() error { return bashKill(cmd) }
	_, _ = cmd.CombinedOutput() // which waits for what runs in the background
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !slices.Contains(shAssigns, e.Name()) {
			left = append(left, e.Name())
		}
	}
	_, err = os.Stat(p.log)
	return err == nil, left
}

// check compares what keel says about a line with what the shell does.
func (p *shProbe) check(t testing.TB, line string) (safe, clear bool) {
	l, err := shell.Parse(line)
	if err != nil {
		return false, false // the call fails and nothing runs
	}
	safe, clear = shSafe(line, l), !l.Unclear
	listed := slices.ContainsFunc(l.Commands, func(c shell.Command) bool {
		return len(c.Words) > 0 && (c.Words[0] == "mark" || strings.HasSuffix(c.Words[0], "=/m"))
	})
	if !safe && (!clear || listed) {
		return safe, clear // nothing is claimed
	}
	marked, left := p.run(t, line)
	if safe && (marked || len(left) > 0) {
		t.Errorf("%q counts as read-only, but ran mark: %v, left %q", line, marked, left)
	}
	// A first word that the shell expands is not a name, and test and time run
	// what their arguments say, as sh -c does.
	if clear && marked && !listed && !slices.ContainsFunc(l.Commands, func(c shell.Command) bool {
		return len(c.Words) > 0 && (c.Dynamic[0] || slices.Contains([]string{"test", "[", "time"}, c.Words[0]))
	}) {
		t.Errorf("%q runs mark, which is not among its commands: %+v", line, l.Commands)
	}
	return safe, clear
}

// The lines of the read-only shortcut and the commands listed for rules are
// compared with a real bash, and with dash as a plain sh.
func TestShellAgainstBash(t *testing.T) {
	for _, name := range []string{"bash", "dash"} {
		t.Run(name, func(t *testing.T) { shAgainst(t, newShProbe(t, name)) })
	}
}

func shAgainst(t *testing.T, p *shProbe) {
	for _, line := range []string{
		"comm\\\nand mark", "ls\\\n;mark", "ls &\\\n& mark", "$\\\n(mark)", "\"$\\\n(mark)\"", "cat <\\\n<E\n$(mark)\nE",
		"cat <<E\n$(mark)\nE", "cat <<E\n`mark`\nE", "cat <<'E'\n$(mark)\nE", "cat <<\\E\n$(mark)\nE", "cat <<'E'\nx\nE\nmark",
		"cat <<E\\\nF\nE\nmark\nEF", "cat <<E\nx\\\nE\nmark\nE", "cat <<E \"\n\"\nE\nmark", "cat <<-E\n\tx\n\tE\nmark", "cat <<E $(echo\n) \nmark\nE\n",
		`echo $'\'' ; mark ; echo \'`, `echo $'\\' ; mark`, `echo "$'" ; mark ; echo "'"`, `echo $$'\' ; mark`,
		`echo "$$(" ; mark ; echo ")"`, `echo "$$(mark)"`, "echo ${x='a[$(mark)]'} $((x))", "echo $[a['$(mark)']]",
		"echo $((mark) )", "echo $((mark))", "((a['$(mark)'])); ls", "test -v 'a[$(mark)]'", `\[ -v 'a[$(mark)]' ]`,
		"[[ a -eq 'b[$(mark)]' ]]", "[[ a =~ # ]] ; mark", "wait -n -p 'a[$(mark)]'", `echo "${x:-"'"$(mark)"'"}"`,
		"echo a\r#b; mark", "echo a\v#b; mark", "echo a # b\rmark", "echo {a,`mark`}", "{ls,mark}", "{mark,x}", "echo `ls # '`; mark; echo \\'",
		"> f", "ls; > f", "(echo a) > f", "{ echo a; } > f", "if true; then echo a; fi > f", "echo $(> f)", "echo a >&1f", "echo a >&f",
		"echo a &> f", "echo a {x}> f", "cat <> f", "echo $(ls # )\nmark\n)", "echo $(ls # '\nmark\n# '\n)", "echo \"$(case x in x) mark;; esac)\"",
		"case x in x) mark;; esac", "function f { mark; }; f", "f() { mark; }; f", "coproc mark; wait", "time -p mark", "! mark",
		"i\\\nf mark; then ls; fi", "if mark; then ls; fi", "for x in a; do mark; done", "x=(`mark`)", "x=1 mark", "LANG=C mark",
		`"ma"rk`, `m\ark`, "echo `echo \\`mark\\``", "echo \"`echo \"$(mark)\"`\"", "echo <(mark)", "true | mark", "true & mark",
		"echo $(cat <<'E'\n) ; mark ; echo '\nE\n)", "echo $(cat <<E\n$(mark)\nE\n)", "cat <<< $(mark)", "exit; mark",
		"ls &>/dev/null mark", "ls &>&2 mark", "ls &>>/dev/null x=1 mark", "{ ls; } &>/dev/null mark", "ls &>/dev/null 2 mark", "ls &>/dev/null; mark",
		"LANG='a[$(mark)]'; echo $((LANG))", "LANG='a[$(mark)]'; echo ${HOME:LANG}", "LANG='a[$(mark)]'; echo ${x[LANG]}", "LANG='$(mark)'; echo ${LANG@P}",
		"LANG='$(mark)'\necho \"${LANG@P}\"", "{ LANG='a[$(mark)]'; }; echo $((LANG))", "x='a[$(mark)]'; y=x; echo ${!y}", "echo ${ mark; }", "echo ${| mark; }",
		"time LANG=/m ls", "LANG=C time LANG=/m ls", "2>/dev/null time LANG=/m ls", "ls | time LANG=/m ls", "! time LANG=/m ls", "time time LANG=/m ls",
		"time 2>/dev/null LANG=/m ls", "x=1 time mark", "x=1 time LANG=/m ls", "LANG=C time ls", "LANG+=/m ls", "LANG+=/m", "x+=/m ls", "x[0]=/m ls",
		"x='a[$(mark)]'; y[x]=1", "x='a[$(mark)]'; y=([x]=1)", "ls() { mark; }; ls", "ls ( ) { mark; }; ls", "time() { mark; }; time", "time( \\\n) { mark; }; time",
		"echo $(true\n# (\ntrue;# ) ; mark\n)", "echo $(true && # \"\ntrue) ; mark ; echo \"\")", "# $( ' \"\nmark",
		"echo a >&'$(mark)'", "echo a >&\"\\`mark\\`\"", "echo a >&2026-12-31", "echo a >&1-2", "echo a >&2-", "echo a >&-", "echo a | uniq - 99999999999>/dev/null", "echo a | uniq - 10>/dev/null",
	} {
		p.check(t, line)
	}
	n := 3000
	if testing.Short() {
		n = 300
	}
	r := rand.New(rand.NewPCG(1, 2))
	safe, clear := 0, 0
	for range n {
		s, c := p.check(t, shLine(r))
		if s {
			safe++
		}
		if c {
			clear++
		}
	}
	// The lines would test nothing if hardly any were accepted.
	if clear < n/20 || safe == 0 {
		t.Errorf("of %d lines, %d are clear and %d read-only", n, clear, safe)
	}
	t.Logf("of %d lines, %d are clear and %d read-only", n, clear, safe)
	if s := os.Getenv("KEEL_SHELL_LINES"); s != "" {
		n, _ = strconv.Atoi(s)
		r = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 0))
	}
	// Only read-only lines are worth running here.
	safe = 0
	for i := 0; i < n; {
		line := shPlainLine(r)
		if i++; !shPlain(line) {
			continue
		}
		if l, err := shell.Parse(line); err == nil && shSafe(line, l) {
			safe++
			p.check(t, line)
		}
	}
	if safe < n/100 {
		t.Errorf("of %d plain lines, only %d are read-only", n, safe)
	}
	t.Logf("of %d plain lines, %d are read-only", n, safe)
}

func FuzzShellAgainstBash(f *testing.F) {
	probes := []*shProbe{newShProbe(f, "bash")}
	if _, err := exec.LookPath("dash"); err == nil {
		probes = append(probes, newShProbe(f, "dash"))
	}
	for seed := range uint64(8) {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		r := rand.New(rand.NewPCG(seed, 0))
		for range 50 {
			line := shLine(r)
			for _, p := range probes {
				p.check(t, line)
			}
		}
	})
}

// Lines after a change of the locale are read in its encoding, in which the
// end of a character may be a backslash.
func TestShellLocale(t *testing.T) {
	p := newShProbe(t, "bash")
	loc := t.TempDir()
	if def, err := exec.LookPath("localedef"); err == nil {
		// It fails with a warning, but writes the locale.
		_ = exec.Command(def, "-c", "-i", "ja_JP", "-f", "SHIFT_JIS", filepath.Join(loc, "ja_JP.SJIS")).Run()
	}
	if entries, _ := os.ReadDir(loc); len(entries) > 0 {
		p.env = append(p.env, "LOCPATH="+loc)
	}
	const text = "echo Á\\\\' ; mark ; echo \\'"
	if marked, _ := p.run(t, "LC_ALL=ja_JP.SJIS\n"+text); !marked {
		t.Skip("no locale to test with")
	}
	for _, line := range []string{
		"LC_ALL=ja_JP.SJIS\n" + text, "LC_ALL=; LC_CTYPE=ja_JP.SJIS\n" + text, "LC_ALL=ja_JP.SJIS; echo \"$(" + text + ")\"",
		"LC_ALL=ja_JP.SJIS export LC_ALL\n" + text, "unset LC_ALL; echo ${LANG:=ja_JP.SJIS}\n" + text, "LC_ALL=ja_JP.SJIS ls\n" + text,
	} {
		p.check(t, line)
	}
}
