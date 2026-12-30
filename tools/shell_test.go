package tools

import (
	"slices"
	"testing"

	"github.com/luminyra/keel/internal/shell"
)

func TestSplitCommands(t *testing.T) {
	tests := []struct {
		line string
		want []string
	}{
		{"ls -la", []string{"ls -la"}},
		{"go test ./... && go vet ./...", []string{"go test ./...", "go vet ./..."}},
		{"a || b; c | d & e", []string{"a", "b", "c", "d", "e"}},
		{"a |& b ;; c", []string{"a", "b", "c"}},
		{"a\nb\n\nc", []string{"a", "b", "c"}},
		{`echo "a && b" 'c; d'`, []string{`echo "a && b" 'c; d'`}},
		{`echo a\;b`, []string{`echo a\;b`}},
		{"echo $(rm -rf x) done", []string{"echo $(rm -rf x) done", "rm -rf x"}},
		{"echo `whoami`", []string{"echo `whoami`", "whoami"}},
		{`echo "$(id; uname)"`, []string{`echo "$(id; uname)"`, "id", "uname"}},
		{"echo $((1 + 2))", []string{"echo $((1 + 2))"}},
		{"echo ${HOME:-x}", []string{"echo ${HOME:-x}"}},
		{"diff <(sort a) <(sort b)", []string{"diff <(sort a) <(sort b)", "sort a", "sort b"}},
		{"(cd sub && make)", []string{"cd sub", "make"}},
		{"FOO=1 BAR=2 go test", []string{"FOO=1 BAR=2 go test"}},
		{"LANG=C LC_ALL=C TZ=UTC go test", []string{"go test"}},
		{"LANG=C FOO=1 go test", []string{"FOO=1 go test"}},
		{"FOO=1", []string{"FOO=1"}},
		{"LANG=C", nil},
		{"echo $(( $(id) + 1 ))", []string{"echo $(( $(id) + 1 ))", "id"}},
		{"echo $(( `id` + $((2 * $(uname))) ))", []string{"echo $(( `id` + $((2 * $(uname))) ))", "id", "uname"}},
		{"echo ${X:-$(id)}", []string{"echo ${X:-$(id)}", "id"}},
		{"echo ${X:-'$(id)'}", []string{"echo ${X:-'$(id)'}"}},
		{"if test -f x; then cat x; else echo no; fi", []string{"test -f x", "cat x", "echo no"}},
		{"for f in a b; do echo $f; done", []string{"for f in a b", "echo $f"}},
		{"while true; do sleep 1; done", []string{"true", "sleep 1"}},
		{"{ echo a; echo b; }", []string{"echo a", "echo b"}},
		{"echo a # comment && rm -rf /", []string{"echo a"}},
		{"echo a#b", []string{"echo a#b"}},
		{"make \\\n  all", []string{"make \\\n  all"}},
		{"cat <<EOF\nrm -rf /\nEOF\necho done", []string{"cat", "echo done"}},
		{"cat <<-'END' > out\n\trm x\n\tEND\nls", []string{"cat", "ls"}},
		{"cat <<<'rm -rf /'", []string{"cat"}},
		{"git log 2>&1 | head", []string{"git log", "head"}},
		{"cmd > out.txt 2> err.txt", []string{"cmd"}},
		{"echo hi &> all.log", []string{"echo hi"}},
		{"", nil},
		{"   ", nil},
		{"echo x\\", []string{"echo x\\"}},
	}
	for _, tc := range tests {
		got, err := SplitCommands(tc.line)
		if err != nil {
			t.Errorf("SplitCommands(%q): %v", tc.line, err)
			continue
		}
		if !slices.Equal(got, tc.want) && !(len(got) == 0 && len(tc.want) == 0) {
			t.Errorf("SplitCommands(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

func TestSplitCommandsErrors(t *testing.T) {
	for _, line := range []string{
		`echo "unterminated`, `echo 'unterminated`, "echo `x", "echo $(x", `echo "$(x"`,
		"echo $((1", "echo ${x", "diff <(x", `echo $(echo "x)`, `echo $(echo 'x)`, `echo "a\"`,
		"echo $(echo `x)", `echo $(a "\")`,
	} {
		if got, err := SplitCommands(line); err == nil {
			t.Errorf("SplitCommands(%q) = %q, want an error", line, got)
		}
	}
}

// shParse returns the commands of a line.
func shParse(t *testing.T, line string) []shell.Command {
	t.Helper()
	l, err := shell.Parse(line)
	if err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return l.Commands
}

func TestShellWords(t *testing.T) {
	cmds := shParse(t, `grep -n "a b" 'c d' e\ f "x\"y" "\q" > out 2>&1 < in`)
	want := []string{"grep", "-n", "a b", "c d", "e f", `x"y`, `\q`}
	if len(cmds) != 1 || !slices.Equal(cmds[0].Words, want) || !cmds[0].Writes {
		t.Errorf("words = %q writes=%v, want %q", cmds[0].Words, cmds[0].Writes, want)
	}
	for line, writes := range map[string]bool{
		"echo a > /dev/null":    false,
		"echo a 2>/dev/null":    false,
		"echo a >&2":            false,
		"echo a 1>&-":           false,
		"echo a > f":            true,
		"echo a >> f":           true,
		"echo a >| f":           true,
		"echo a &>> f":          true,
		"echo a >&f":            true,
		"cat < in":              false,
		"cat <&3":               false,
		"echo a >/dev/stderr":   false,
		"echo 2 > f":            true,
		"cat <> f":              true,  // opens f for writing, creating it
		`echo "$(echo a > f)"`:  false, // the inner command writes; see below
		"echo a 2> err.log; ls": true,
	} {
		cmds := shParse(t, line)
		if cmds[0].Writes != writes {
			t.Errorf("%q: writes = %v, want %v", line, cmds[0].Writes, writes)
		}
	}
	cmds = shParse(t, `echo "$(echo a > f)"`)
	if !cmds[1].Writes {
		t.Error("redirection inside a substitution was missed")
	}
	cmds = shParse(t, "echo 2 > f")
	if !slices.Equal(cmds[0].Words, []string{"echo", "2"}) {
		t.Errorf("a separated digit is an argument: %q", cmds[0].Words)
	}
}

func TestShellSafe(t *testing.T) {
	safe := []string{
		"ls -la", "pwd", "cat a b | head -5 | wc -l", "git status", "git diff HEAD~1",
		"git log --oneline -5", "git -C sub status", "git --no-pager log", "git branch",
		"git branch -a -v", "git branch --contains abc", "git tag", "git tag -l", "git remote -v",
		"go version", "go env GOPATH", "go list ./...", "go doc fmt", "node --version", "python3 -V",
		"find . -name '*.go'", "grep -rn foo .", "rg foo", "sort a | uniq", "uniq -c in",
		"sed -n '1,20p' file", "sed -n 5p f", "echo hi > /dev/null", "date", "env", "hostname",
		"/bin/ls", "/usr/bin/sort a", "cd sub && ls", "LANG=C ls", "LC_ALL=C TZ=UTC sort a", "git reflog", "git reflog show", "jq . f.json",
		"echo $(pwd)", "stat f", "tail -n 20 log", "cat *.go", "ls $HOME", "grep foo $(git ls-files)",
		"tree -L 2 -a", "sort -u -k2 a", "sort --unique a", "date +%s", "date -u",
		"git grep -n foo", "git grep -e Ofoo", "go list -json ./...", "go list -deps ./...", "go doc -all fmt",
		"git log --oneline -- '*.go'", "find . -name '*.go'", "printf '%s\n' a", "file a.png",
		"cat file | head", `printf '%s\n' a%b "100%\n"`, "echo ${HOME}", "ls \\\n  -la", "ls *.{go,md}", "git diff HEAD@{1}", "git log -5 --stat",
		"git status -sb", "git grep -n -i --word-regexp foo", "git tag -l --sort=-v:refname", "git show -s --format=%H",
		"rg -n -g '*.go' --hidden foo src", "rg -A3 -tgo foo", "find . -type f -mtime -7 -size +10k", "find . -perm -u+x",
		"test -f go.mod && cat go.mod", "date -d yesterday +%F", "go list -m -json all", "go list -mod=vendor ./...",
		"wait", "uniq -c - ", "lsof -i :80", "make --version", "ls 2>&1 | head", "cat < in", "(ls; pwd) 2>/dev/null",
	}
	unsafe := []string{
		"rm -rf x", "echo hi > f", "ls && rm x", "echo $(rm x)", "git commit -m x", "git push",
		"git branch new", "git branch -D x", "git tag v1", "git remote add o u", "git -c core.pager=x log",
		"git diff --output=f", "git log -o f", "git", "git -C", "go build", "go env -w X=1", "go",
		"find . -delete", "find . -exec rm {} ;", "sort -o out in", "uniq in out", "rg --pre x foo",
		"sed -i s/a/b/ f", "sed s/a/b/ f", "sed -n 's/a/b/w out' f", "sed -n", "date -s 1", "env rm x",
		"hostname evil", "npm install", "node -e x", "awk '{print}' f", "xargs rm", "curl x",
		"tee f", "", "git reflog expire", "make",
		// Leading assignments can change what a command runs.
		"GIT_EXTERNAL_DIFF=/tmp/evil git diff", "FOO=1 ls", "PATH=. ls", "LD_PRELOAD=/tmp/x.so ls",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.fsmonitor GIT_CONFIG_VALUE_0='touch x' git status",
		"PATH=./bin; ls", "LANG=C GIT_DIR=x git log", "LC_ALL[0]=x ls",
		// Substitutions inside arithmetic and parameter expansions run.
		"echo $(( $(touch x) + 1 ))", "echo $((`touch x`))", "echo $(( 1 + $(( $(touch x) )) ))",
		"echo ${X:-$(touch x)}", `echo "${X:-$(touch x)}"`, `echo "$(( $(touch x) ))"`,
		// git options that run programs or use another repository.
		"git grep -Osh foo", "git grep -nO foo", "git grep --open-files-in-pager=sh foo", "git grep --open-files foo",
		"git diff --out=f", "git diff --ext", "git --git-dir=evil log", "git --work-tree=x status",
		// Commands named by a path outside the system's directories.
		"./ls", "bin/cat f", "../x/ls", "/tmp/ls", "/usr/local/bin/../../../tmp/ls",
		// Options that write files or run programs.
		"tree -o out.txt", "tree -ao out.txt", "tree -R -H .", "tree --output=f", "sort --compress-program=sh a",
		"sort --compress=sh a", "sort --out=f a", "sort -uo f a", "go list -toolexec=/tmp/evil -export ./...",
		"go list --toolexec /tmp/evil ./...", "go list -export ./...", "go list -compiled ./...", "go list -exec=x ./...",
		"go doc -http", "go env --w X=1", "cat <>newfile", "date --se 1", "date -us 1", "printf -v PATH %s .",
		"file -C -m x",
		// Expanded words may turn into options.
		"sort *", "sort $(cat list)", `sort "$(cat list)"`, "git diff $(cat f)", "git diff *", "find *",
		"tree $X", "sed -n 1p *", "go list $(cat f)", "$(echo ls)", "$CMD", "`echo ls`",
	}
	unsafe = append(unsafe,
		// The shell joins the lines.
		"comm\\\nand rm x", "ls\\\n;rm x", "ls &\\\n& rm x",
		// Expansions in a here-document run, and so does what follows it.
		"cat <<E\n$(rm x)\nE", "cat <<E\n`rm x`\nE", "cat <<'E'\na\nE\nrm x", "cat <<E\\\nF\nE\nrm x\nEF",
		// Quotes with escapes.
		`echo $'\'' ; rm x ; echo \'`, `echo $"a"`,
		// Arithmetic runs commands in the value of a variable or in quotes.
		"echo $((1 + 2))", "echo $((x))", "echo ${x='a[$(rm y)]'} $((x))", "echo ${x[y]}", "echo ${x:y}", "echo ${x@P}",
		"echo $[1 + 2]", `echo $[a['$(rm x)']]`, "((x = 1)); ls", "echo $((rm x) )", "echo $((rm x);(ls))",
		`test -v 'a[$(rm x)]'`, `\[ -v 'a[$(rm x)]' ]`, `'[' -v 'a[$(rm x)]' ]`, `test -R x`, "wait -p x", "wait -n -p 'a[$(rm x)]'",
		"[[ a -eq 'b[$(rm x)]' ]]", "printf '%n' PATH; ls", "printf 'a%5hhn' PATH; ls", "printf -- '%n' PATH",
		// Redirections of a group, or without a command.
		"> f", "ls; > f", "(echo a) > f", "{ echo a; } > f", "while false; do ls; done > f", "echo $(> f)", "echo a >&1f",
		"cat < /dev/tcp/example.com/80", "cat < $x", "echo a {x}> f",
		// Only spaces, tabs and newlines separate words.
		"echo a\r#b; rm x", "ls\x00", "ls\v-l",
		// Words that are keywords or assignments only without quotes.
		`"LANG"=x/evil ls`, `\if ls`, `"{" ls`,
		// The parser does not follow these.
		"case x in ls) ls;; esac", "function ls { ls; }", "coproc ls", `echo "$$(" ; rm x ; echo ")"`,
		"echo $(ls # )\nrm x\n)", `echo "${x:-"'"$(rm x)"'"}"`,
		// Braces expand to options.
		"sort {-o,x}", "git diff {--output=f,x}", "find . {-delete,x}",
		// Options that keel does not know.
		"rg --hostname-bin=./x --hyperlink-format=default foo", "rg -z foo", "rg --search-zip foo", "rg --new-option foo",
		"git log --new-option", "git tag -l -d v1", "find . -new-option", "sort --new-option a", "sort -T x a",
		"go list -mod=mod ./...", "go list -modfile=x ./...", "go version -new", "file -z a", "date 010100002030",
		"uniq - out", "uniq -- in -out", "lsof -Dbx",
		// Scripts, targets and tools of the project.
		"make version", "python version", "node version", "bun version", "ruby version", "java version", "deno version",
		"yarn --version", "pnpm --version", "cargo --version", "rustc --version", "dotnet --version",
	)
	for _, line := range safe {
		l, err := shell.Parse(line)
		if err != nil || !shSafe(l) {
			t.Errorf("%q should be safe (err %v)", line, err)
		}
	}
	for _, line := range unsafe {
		l, err := shell.Parse(line)
		if err == nil && shSafe(l) {
			t.Errorf("%q should not be safe", line)
		}
	}
	if shReadOnly(nil, nil) {
		t.Error("no words is safe")
	}
}
