package sandbox_test

import (
	"context"
	"fmt"
	"os"

	"github.com/luminyra/keel/sandbox"
)

// Run a shell command that may write only inside its working directory.
func ExampleCommand() {
	dir, _ := os.MkdirTemp("", "workspace")
	defer os.RemoveAll(dir)

	p := sandbox.Policy{Mode: sandbox.WorkspaceWrite}
	if _, ok := sandbox.Available(); !ok {
		p.Mode = sandbox.FullAccess // no sandbox here; run it plainly
	}
	cmd, err := sandbox.Command(context.Background(), p, dir, []string{"/bin/sh", "-c", "echo hello > greeting && cat greeting"})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer sandbox.Release(cmd)
	out, err := cmd.Output()
	fmt.Printf("%s%v\n", out, err)
	// Output:
	// hello
	// <nil>
}
