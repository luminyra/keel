package tools_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/tools"
)

// The file tools run inside a session; here they are called directly, with
// a session state that remembers which files were read.
func Example() {
	dir, _ := os.MkdirTemp("", "keel-tools")
	defer os.RemoveAll(dir)
	_ = os.WriteFile(filepath.Join(dir, "greet.txt"), []byte("hello\nworld\n"), 0o644)

	state := &keel.State{}
	call := func(tool keel.Tool, args string) string {
		res, err := tool.Run(context.Background(), &keel.Call{Args: []byte(args), Dir: dir, State: state})
		if err != nil {
			return "error: " + err.Error()
		}
		return res.Content[0].Text
	}
	opts := tools.Options{}
	fmt.Print(call(tools.Read(opts), `{"file_path":"greet.txt"}`))
	call(tools.Edit(opts), `{"file_path":"greet.txt","old_string":"world","new_string":"keel"}`)
	fmt.Print(call(tools.Read(opts), `{"file_path":"greet.txt","offset":2}`))
	// Output:
	//      1	hello
	//      2	world
	//      2	keel
}

// A tool that runs command lines somewhere else reports them for the rules.
func ExampleCommandScope() {
	for _, line := range []string{"cd web && npm run build", "case $x in a) make;; esac"} {
		sc, err := tools.CommandScope(line)
		fmt.Printf("%q %v %v\n", sc.Commands, sc.Unclear, err)
	}
	// Output:
	// ["cd web" "npm run build"] false <nil>
	// ["case $x in a" "make"] true <nil>
}
