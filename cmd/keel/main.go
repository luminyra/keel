// Command keel is a coding agent for the terminal built on the keel
// runtime. It answers one prompt and exits (-p), streams JSON events for
// scripts (--output json), serves a JSON Lines protocol on stdio for user
// interfaces (keel rpc), or talks with you line by line.
//
//	keel                         interactive session in this directory
//	keel -p "fix the failing test"
//	keel -p --output json "list the TODOs" | jq .
//	keel --continue              continue the most recent session
//	keel --resume <id>           continue a session, answering approvals
//	keel rpc                     JSON Lines protocol on stdin and stdout
//	keel sessions                list this project's sessions
//
// Configuration is read from ~/.keel/config.toml and, for trusted
// projects, from .keel/config.toml.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
}

// Exit codes.
const (
	exitOK      = 0
	exitFailed  = 1
	exitUsage   = 2
	exitWaiting = 3
	exitLimit   = 4
	exitAborted = 130
)

func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(devel)"
}

const usageText = `keel — a coding agent

Usage:
  keel [flags] [prompt]       interactive, or one prompt with -p
  keel rpc [flags]            JSON Lines protocol on stdin/stdout
  keel sessions [flags]       list this project's sessions
  keel version

Flags:
`

// run is main without the process: it returns the exit code.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, env func(string) string) int {
	stdout, stderr = plainWriter{stdout}, plainWriter{stderr}
	cmd := ""
	if len(args) > 0 {
		switch args[0] {
		case "rpc", "sessions", "version", "help":
			cmd, args = args[0], args[1:]
		}
	}
	if cmd == "version" {
		fmt.Fprintln(stdout, "keel", version())
		return exitOK
	}
	a := &app{ctx: ctx, env: env, stdin: stdin, stdout: stdout, stderr: stderr, keelHome: home(env),
		client: &http.Client{Timeout: 0, Transport: http.DefaultTransport}}
	fs := flag.NewFlagSet("keel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o := &a.opts
	fs.BoolVar(&o.print, "p", false, "answer the prompt and exit")
	fs.BoolVar(&o.print, "print", false, "answer the prompt and exit")
	fs.StringVar(&o.output, "output", "text", "print mode output: text or json (one event per line)")
	fs.StringVar(&o.model, "m", "", "model: an alias from the config or a model name")
	fs.StringVar(&o.model, "model", "", "model: an alias from the config or a model name")
	fs.StringVar(&o.mode, "mode", "", "permission mode: default, acceptEdits, plan, dontAsk, bypassPermissions")
	fs.StringVar(&o.resume, "resume", "", "continue the session with this ID")
	fs.StringVar(&o.session, "session", "", "use the session with this ID, creating it")
	fs.BoolVar(&o.cont, "c", false, "continue the most recent session")
	fs.BoolVar(&o.cont, "continue", false, "continue the most recent session")
	fs.StringVar(&o.cwd, "cwd", "", "working directory")
	fs.IntVar(&o.maxTurns, "max-turns", 0, "limit the model requests of a run")
	fs.StringVar(&o.maxCost, "max-cost", "", "limit what a run may spend, in dollars (needs prices)")
	fs.Var(&o.allow, "allow", "allow rule, such as 'Bash(go test *)' (repeatable)")
	fs.Var(&o.deny, "deny", "deny rule (repeatable)")
	fs.Var(&o.allowInternal, "allow-internal", "internal host, IP address or network WebFetch may fetch from, such as localhost (repeatable)")
	fs.Var(&o.allowImports, "allow-import", "file or directory outside the project that its instruction files may import with @path and its skills may link to (repeatable)")
	fs.StringVar(&o.sandbox, "sandbox", "", "confine Bash: workspace-write (default), read-only, full-access, off")
	fs.BoolVar(&o.trust, "trust", false, "read this project's .keel/config.toml")
	fs.BoolVar(&o.noMCP, "no-mcp", false, "do not start MCP servers")
	fs.StringVar(&o.appendSystem, "append-system-prompt", "", "text to add to the system prompt")
	fs.StringVar(&o.approve, "approve", "deny", "print mode: what to do with calls that need approval: deny, or pending (stop and resume later)")
	fs.StringVar(&o.memory, "memory", "", "memory across sessions: off, manual (recall and tools) or auto (also learn from conversations)")
	fs.Usage = func() {
		fmt.Fprint(stderr, usageText)
		fs.PrintDefaults()
	}
	if cmd == "help" {
		fs.Usage()
		return exitOK
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if o.output != "text" && o.output != "json" {
		fmt.Fprintln(stderr, "keel: --output must be text or json")
		return exitUsage
	}
	if o.approve != "deny" && o.approve != "pending" {
		fmt.Fprintln(stderr, "keel: --approve must be deny or pending")
		return exitUsage
	}
	defer a.close()
	if err := a.setup(); err != nil {
		a.warn("%v", err)
		return exitFailed
	}
	switch cmd {
	case "sessions":
		return a.listSessions()
	case "rpc":
		return a.rpc()
	}
	prompt := strings.Join(fs.Args(), " ")
	if prompt == "-" || (o.print && prompt == "" && !isTerminal(stdin)) {
		data, err := io.ReadAll(stdin)
		if err != nil {
			a.warn("%v", err)
			return exitFailed
		}
		prompt = strings.TrimSpace(string(data))
	}
	if o.print || o.output == "json" {
		return a.printMode(prompt)
	}
	return a.repl(prompt)
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func (a *app) listSessions() int {
	infos, err := a.store.List(a.ctx)
	if err != nil {
		a.warn("%v", err)
		return exitFailed
	}
	for _, i := range infos {
		fmt.Fprintf(a.stdout, "%s  %s  %s\n", i.ID, i.Updated.Local().Format(time.DateTime), i.Title)
	}
	return exitOK
}
