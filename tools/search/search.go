// Package search is the part of the tools Glob and Grep that does not depend on
// where the files are: their arguments, what matches, .gitignore files and the
// text of the result.
//
// [github.com/luminyra/keel/tools] walks the files of this machine with it. It is
// for tools of the same names whose files are elsewhere, such as in a remote
// sandbox: they list the files, leave out what [Ignore] and
// [keel.Call.ReadRules] say, and give the rest to a [Glob] or [Grep]. Take the
// keel.ToolSpec from tools.Glob and tools.Grep.
package search

import (
	"fmt"
	"strings"

	"github.com/luminyra/keel"
)

// Unasked returns the note for a result that leaves out files because of ask
// rules, those that [keel.ReadRules.Asks] returns. It is the same whichever
// files they are: a name may be what a rule is to keep.
func Unasked(rules []keel.Rule) string {
	names := make([]string, len(rules))
	for i, r := range rules {
		names[i] = r.String()
	}
	return fmt.Sprintf("\n[Not all files here were searched: reading those that the rules %s cover needs approval. To ask for it, search again with such a file, or a directory a rule covers, as the path.]\n",
		strings.Join(names, ", "))
}
