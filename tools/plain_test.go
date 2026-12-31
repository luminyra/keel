package tools

import (
	"strings"
	"testing"
)

// What shells read in different ways, or keel once did, is not plain,
// whatever the shell package makes of it.
func TestShellPlain(t *testing.T) {
	for _, line := range []string{
		"", " ", "ls &", "ls & rm x", "ls |& cat", "ls ;; pwd", "ls &&", "ls |", "&& ls", "ls\n&& pwd", "ls )", "ls (", "( ls )",
		"comm\\\nand rm x", "cat <<E\nE", "cat <<<x", "cat <(ls)", "ls > f", "ls >> f", "ls >| f", "ls <> f", "ls 3>/dev/null", "ls >/dev/nullx",
		"ls >/dev/null/../f", "ls >&3", "ls >&-", "ls >&2x", "ls &>/dev/null", ">/dev/null ls", "ls x>/dev/null",
		`echo $'\'' ; rm x ; echo \'`, `echo $"a"`, "echo $((1))", "echo $[1]", "echo ${x:-y}", "echo ${x@P}", "echo ${!x}", "echo ${#x}", "echo ${ ls; }", "echo ${x", "echo $1", "echo ${?}", "echo $(ls\n# a\n)", "echo $(# a\nls)", "echo $(ls;# a\n)", "echo $",
		"echo `ls`", "echo \"`ls`\"", "echo $(", "echo $()", "echo $(ls", "echo 'a", `echo "a`, `echo \`, "echo a\\\nb", "echo \"a\\\nb\"",
		"A=1", "A=1 ls", "LANG+=/x ls", "a[0]=1", "x=(ls)", "ls() { ls; }", "ls () { ls; }", "function ls { ls; }", "time ls", "if ls; then ls; fi", "case a in a) ls;; esac",
		"{ ls; }", "{ls,x}", "! ls", "[ a ]", "[[ a ]]", "'ls'", `\ls`, `l"s"`, "l$x", "$x", "$(ls)", "*", "ls # rm", "ls #", "~/x",
		"ls\r", "ls\v-l", "ls\x00", "ls 'a\x1b'", "ls \"\x7f\"", "ls \xff", "echo a\r#b; rm x",
		"echo " + strings.Repeat("$(echo ", 9) + strings.Repeat(")", 9),
	} {
		if shPlain(line) {
			t.Errorf("%q counts as plain", line)
		}
	}
	for _, line := range []string{
		"ls", "ls;", " ls ", "ls\n", "ls -la a/b_c.go ~/x *.go a?[b-c]", "a.b/c-d x=y --k=v,w a:b%c@d+e^f", "ls | cat && pwd || id; cat a\nls",
		"ls 2>/dev/null", "ls > /dev/null 2>&1", "echo a >&2", "wc -l < in.txt", "wc -l <in", `echo "a $B ${C} $(ls | head -n 1) d$"`, "echo 'a\nb' \"c\nd\"", `grep -E "a\|b" x\ y`,
		"echo $(basename $(pwd))", "git show HEAD@{1} HEAD~2 HEAD^ a#b", "ls 目录", "# a\nls", "# $(\nls", "ls |\n  cat", "echo $? \"$?\"",
	} {
		if !shPlain(line) {
			t.Errorf("%q does not count as plain", line)
		}
	}
}
