package tools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/goenv"
	"github.com/luminyra/keel/internal/program"
	"github.com/luminyra/keel/internal/shell"
	"github.com/luminyra/keel/sandbox"
)

// BashOptions configure the shell tools.
type BashOptions struct {
	// Dir is the working directory when the call has none. Empty uses the
	// process's working directory.
	Dir string
	// Sandbox, when not nil, runs every command under this sandbox policy;
	// see the sandbox package. A sandbox the system lacks fails each call.
	//
	// The model may then ask to run a command outside the sandbox, with
	// the dangerously_disable_sandbox argument, when the sandbox blocked
	// something the task needs. Such a call always needs a person's
	// approval; see [keel.Scope].Unsandboxed.
	Sandbox *sandbox.Policy
	// Strict keeps every command in the sandbox: the model is not offered
	// dangerously_disable_sandbox, and the argument is ignored.
	Strict bool
	// Env is added to the process environment, as KEY=value.
	Env []string
	// Shell is the shell that runs the command line with -c. Empty uses
	// bash, or sh when bash is not installed. With one that is not named
	// bash, sh or dash, no command counts as read-only.
	Shell string
}

// Limits of the shell tools.
const (
	bashDefaultTimeout = 2 * time.Minute
	bashMaxTimeout     = 10 * time.Minute
	// bashMaxChars is how much output the model sees: the end of it.
	bashMaxChars = 30000
	// bashSpillLimit caps the file that keeps the full output.
	bashSpillLimit = 64 << 20
	// bashProgressEvery throttles progress reports.
	bashProgressEvery = 500 * time.Millisecond
)

const bashDescription = `Runs a shell command line and returns its combined standard output and error, its exit code and how long it took.

- The command runs with -c in the working directory; each call starts a fresh shell, so cd and variables do not carry over to the next call.
- timeout is in milliseconds, 120000 (2 minutes) by default, at most 600000. The whole process group is killed when it expires.
- Output longer than 30000 characters is cut to its end; the full output is saved to a file whose path the result names, so you can Read or grep it.
- Set run_in_background for servers, watchers and long builds: the call returns a shell ID at once. Read new output with BashOutput and stop it with KillShell.
- Prefer the Read, Edit, Write, Grep and Glob tools over cat, sed, echo > and find for files.`

const bashEscapeDescription = `
- Commands run in a sandbox: they can write only inside the workspace and the temporary directory, and reach the network only as configured. When a command fails because the sandbox blocked it (for example "Operation not permitted", "Read-only file system", a failed host lookup, or a proxy answer "blocked by the keel sandbox") and the task needs it, run it again with dangerously_disable_sandbox set to true. The user is asked to approve it, so explain in description why it needs to leave the sandbox. Do not use it for other failures.`

type bashArgs struct {
	Command         string `json:"command"`
	Timeout         int    `json:"timeout,omitzero"`
	Description     string `json:"description,omitzero"`
	RunInBackground bool   `json:"run_in_background,omitzero"`
	// DangerouslyDisableSandbox asks to run outside the sandbox.
	DangerouslyDisableSandbox bool `json:"dangerously_disable_sandbox,omitzero"`
}

func (a bashArgs) Validate() error {
	switch {
	case strings.TrimSpace(a.Command) == "":
		return errors.New("command is empty")
	case a.Timeout < 0:
		return errors.New("timeout must not be negative")
	case time.Duration(a.Timeout)*time.Millisecond > bashMaxTimeout:
		return fmt.Errorf("timeout must be at most %d milliseconds", bashMaxTimeout.Milliseconds())
	}
	return nil
}

var bashSchema = jsontext.Value(`{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "The command line to run."},
    "timeout": {"type": "integer", "minimum": 0, "maximum": 600000, "description": "Timeout in milliseconds; 120000 by default."},
    "description": {"type": "string", "description": "What the command does, in five to ten words, for the user."},
    "run_in_background": {"type": "boolean", "description": "Run in the background and return a shell ID at once."}
  },
  "required": ["command"],
  "additionalProperties": false
}`)

var bashEscapeSchema = jsontext.Value(`{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "The command line to run."},
    "timeout": {"type": "integer", "minimum": 0, "maximum": 600000, "description": "Timeout in milliseconds; 120000 by default."},
    "description": {"type": "string", "description": "What the command does, in five to ten words, for the user."},
    "run_in_background": {"type": "boolean", "description": "Run in the background and return a shell ID at once."},
    "dangerously_disable_sandbox": {"type": "boolean", "description": "Run outside the sandbox, after the user approves. Only after the sandbox blocked this command."}
  },
  "required": ["command"],
  "additionalProperties": false
}`)

// BashDetails are the details of a Bash result.
type BashDetails struct {
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out,omitzero"`
	Truncated  bool   `json:"truncated,omitzero"`
	OutputFile string `json:"output_file,omitzero"`
	// ShellID names a background shell.
	ShellID string `json:"shell_id,omitzero"`
	// Unsandboxed is set when the command ran outside the sandbox.
	Unsandboxed bool `json:"unsandboxed,omitzero"`
	// SandboxDenied is set when a sandboxed command failed with output
	// that looks like the sandbox blocked it.
	SandboxDenied bool `json:"sandbox_denied,omitzero"`
}

type bashTool struct{ o BashOptions }

// Bash returns the Bash tool, which runs shell command lines. Its scope
// lists the line's simple commands for permission rules such as
// Bash(go test *), and marks lines made only of read-only commands as safe.
// It marks a line with syntax that it does not follow in full as unclear.
// It does not name the files a line reads: rules such as Read(.env) do not
// cover it. Keep files from commands with [sandbox.Policy].DenyRead.
func Bash(o BashOptions) keel.Tool { return &bashTool{o} }

// Shell returns Bash, BashOutput and KillShell.
func Shell(o BashOptions) []keel.Tool { return []keel.Tool{Bash(o), BashOutput(o), KillShell(o)} }

func (t *bashTool) Spec() keel.ToolSpec {
	if t.o.escapable() {
		return keel.ToolSpec{Name: "Bash", Description: bashDescription + bashEscapeDescription, Schema: bashEscapeSchema}
	}
	return keel.ToolSpec{Name: "Bash", Description: bashDescription, Schema: bashSchema}
}

// sandboxed reports whether commands run in a sandbox.
func (o BashOptions) sandboxed() bool {
	return o.Sandbox != nil && o.Sandbox.Mode != sandbox.FullAccess
}

// escapable reports whether the model may ask to leave the sandbox.
func (o BashOptions) escapable() bool { return o.sandboxed() && !o.Strict }

// unsandboxed reports whether a call runs outside the sandbox it asked to
// leave.
func (o BashOptions) unsandboxed(a bashArgs) bool {
	return a.DangerouslyDisableSandbox && o.escapable()
}

func (t *bashTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a bashArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	l, err := shell.Parse(a.Command)
	if err != nil {
		return keel.Scope{}, err
	}
	sc := shScope(a.Command, l)
	sc.Unsandboxed = t.o.unsandboxed(a)
	sc.Safe = !sc.Unsandboxed && t.o.safe(a.Command, l, t.o.dir(call))
	return sc, nil
}

func (o BashOptions) dir(call *keel.Call) string {
	switch {
	case call.Dir != "":
		return call.Dir
	case o.Dir != "":
		return o.Dir
	}
	wd, _ := os.Getwd()
	return wd
}

// shell returns the program to run. A name is looked up in keel's PATH, not
// in that of Env, which the sandbox would use.
func (o BashOptions) shell() string {
	if p, err := exec.LookPath(cmp.Or(o.Shell, "bash")); err == nil {
		return p
	}
	return cmp.Or(o.Shell, "sh")
}

// known reports whether the shell reads a line the way the shell package
// does. Others, such as zsh, have expansions of their own that run commands.
func (o BashOptions) known() bool {
	switch filepath.Base(cmp.Or(o.Shell, o.shell())) {
	case "bash", "sh", "dash":
		return true
	}
	return false
}

// own reports whether the shell itself is not a program of the project in dir,
// which could have its own bash in PATH. One given with its path is the
// user's choice.
func (o BashOptions) own(dir string) bool {
	if o.Shell != "" && filepath.Base(o.Shell) != o.Shell {
		return true
	}
	file, err := exec.LookPath(o.shell())
	if err != nil {
		return false
	}
	dir, err = filepath.Abs(dir)
	_, in := program.In(file, []string{dir})
	return err == nil && !in && !shShim(file)
}

// safe reports whether a line only reads and so needs no approval in dir.
// command runs such a line with bashSafeEnv.
func (o BashOptions) safe(line string, l shell.Line, dir string) bool {
	return o.known() && o.own(dir) && (o.unicode() || !strings.ContainsFunc(line, func(r rune) bool { return r > 0x7f })) &&
		shSafe(line, l) && shOwnPrograms(l, dir, slices.Concat(os.Environ(), o.Env))
}

var bashUnicode = regexp.MustCompile(`^(?:C|POSIX|(?i:.*utf-?8(?:@.*)?))$`)

// unicode reports whether the shell reads a line as UTF-8 or as bytes. In
// encodings such as GBK, a character can take in the backslash or operator
// behind it.
func (o BashOptions) unicode() bool {
	set := map[string]string{}
	for _, kv := range slices.Concat(os.Environ(), o.Env) {
		if k, v, _ := strings.Cut(kv, "="); k == "LC_ALL" || k == "LC_CTYPE" || k == "LANG" {
			set[k] = v
		}
	}
	name := cmp.Or(set["LC_ALL"], set["LC_CTYPE"], set["LANG"], "C")
	return bashUnicode.MatchString(name)
}

// bashSafeEnv adds to env what holds for lines that run without approval.
// The go command does not download the modules and toolchains that go.mod
// names, and git does not fetch objects that a partial clone lacks. Hooks can
// be files of the project, and git status runs one when it refreshes the
// index. The go command asks version control systems such as hg about the
// project, which can have them load extensions of its own. rg reads a file of
// options, which can name programs. For PATH, see shToolPath.
func bashSafeEnv(env []string, l shell.Line, dir string) []string {
	if path := shToolPath(l, dir, env); path != "" {
		env = append(env, path)
	}
	flags := "-buildvcs=false"
	if strings.Contains(goenv.Get(env, "GOFLAGS"), "-mod=mod") {
		flags += " -mod=readonly" // the last one counts; mod writes go.mod
	}
	return append(gitConfig(env, "core.hooksPath", os.DevNull), goenv.AddFlags(env, flags),
		"GOPROXY=off", "GONOPROXY=none", "GIT_NO_LAZY_FETCH=1", "RIPGREP_CONFIG_PATH=")
}

// command prepares the process for a command line.
func (o BashOptions) command(ctx context.Context, call *keel.Call, line string, unsandboxed bool) (*exec.Cmd, error) {
	argv := []string{o.shell(), "-c", line}
	dir := o.dir(call)
	var cmd *exec.Cmd
	if o.Sandbox != nil && !unsandboxed {
		var err error
		if cmd, err = sandbox.Command(ctx, *o.Sandbox, dir, argv); err != nil {
			return nil, err
		}
	} else {
		cmd = exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = dir
	}
	base := cmd.Env // the sandbox's proxy settings, if any
	if base == nil {
		base = os.Environ()
	}
	cmd.Env = append(base, "PAGER=cat", "GIT_PAGER=cat", "GIT_TERMINAL_PROMPT=0", "TERM=dumb")
	cmd.Env = append(cmd.Env, o.Env...)
	cmd.Env = gitConfig(cmd.Env, "safe.bareRepository", "explicit")
	if l, err := shell.Parse(line); err == nil && !unsandboxed && o.safe(line, l, dir) {
		cmd.Env = bashSafeEnv(cmd.Env, l, dir)
	}
	bashGroup(cmd)
	cmd.Cancel = func() error { return bashKill(cmd) }
	// Children that keep the output pipe open must not hang the call.
	cmd.WaitDelay = 2 * time.Second
	return cmd, nil
}

// gitConfig adds a git setting to env. Configuration from the environment
// ranks as command-line configuration, the only kind besides the user's own
// that git trusts with safe.bareRepository. That one keeps git from using a
// bare repository it was not pointed at explicitly: one the agent wrote
// could configure programs, such as core.fsmonitor, that read-only git
// commands run.
func gitConfig(env []string, key, value string) []string {
	n := 0
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GIT_CONFIG_COUNT="); ok {
			n, _ = strconv.Atoi(v)
		}
	}
	n = max(n, 0)
	return append(env,
		fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, key),
		fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, value),
		fmt.Sprintf("GIT_CONFIG_COUNT=%d", n+1))
}

func (t *bashTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a bashArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	unsandboxed := t.o.unsandboxed(a)
	if a.RunInBackground {
		return jobStart(ctx, t.o, call, a.Command, unsandboxed)
	}
	timeout := bashDefaultTimeout
	if a.Timeout > 0 {
		timeout = time.Duration(a.Timeout) * time.Millisecond
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, err := t.o.command(runCtx, call, a.Command, unsandboxed)
	if err != nil {
		return keel.Result{}, err
	}
	defer sandbox.Release(cmd)
	out := &bashOutput{progress: call.Progress}
	defer out.close()
	cmd.Stdout, cmd.Stderr = out, out
	start := time.Now()
	err = cmd.Run()
	out.flushProgress()
	d := BashDetails{ExitCode: bashExitCode(cmd, err), DurationMS: time.Since(start).Milliseconds(), Unsandboxed: unsandboxed}
	var note string
	switch {
	case ctx.Err() != nil:
		note = "The command was aborted."
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		d.TimedOut = true
		note = fmt.Sprintf("The command timed out after %s and was killed.", timeout)
	case err != nil && d.ExitCode < 0:
		return keel.Result{}, fmt.Errorf("run command: %w", err)
	}
	text, truncated, file := out.result()
	d.Truncated, d.OutputFile = truncated, file
	if note == "" && d.ExitCode != 0 && t.o.sandboxed() && !unsandboxed && sandboxDenied(text) {
		d.SandboxDenied = true
		if t.o.escapable() {
			note = "The sandbox may have blocked this command. If the task needs it, run it again with dangerously_disable_sandbox: true; the user will be asked to approve."
		} else {
			note = "The sandbox may have blocked this command; it cannot run outside the sandbox here."
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Exit code: %d\nWall time: %s\n", d.ExitCode, bashDuration(time.Since(start)))
	if note != "" {
		b.WriteString(note + "\n")
	}
	if truncated {
		fmt.Fprintf(&b, "Output: (cut to the last %d characters; the full output is in %s)\n", bashMaxChars, file)
	} else {
		b.WriteString("Output:\n")
	}
	if text == "" {
		text = "(no output)"
	}
	b.WriteString(text)
	return keel.Result{Content: keel.Text(b.String()).Content, IsError: d.ExitCode != 0 || note != "", Details: d}, nil
}

// sandboxDenials are output fragments of commands the sandbox stopped.
var sandboxDenials = []string{
	"Operation not permitted",
	"Read-only file system",
	sandbox.BlockedMessage,
	"Could not resolve host",
	"Temporary failure in name resolution",
	"nodename nor servname provided",
	"Name or service not known",
	"Network is unreachable",
	"no such host",
}

func sandboxDenied(output string) bool {
	for _, s := range sandboxDenials {
		if strings.Contains(output, s) {
			return true
		}
	}
	return false
}

func bashDuration(d time.Duration) string {
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(10 * time.Millisecond).String()
}

// bashExitCode returns the exit code, -1 when the process did not start,
// and 128+signal when a signal killed it.
func bashExitCode(cmd *exec.Cmd, err error) int {
	if cmd.ProcessState == nil {
		return -1
	}
	if code := cmd.ProcessState.ExitCode(); code >= 0 {
		return code
	}
	if sig, ok := bashSignal(cmd.ProcessState); ok {
		return 128 + sig
	}
	if err != nil {
		return 1
	}
	return 0
}

// bashOutput collects command output. It keeps the first bashMaxChars bytes
// in memory; beyond that it writes everything to a spill file and keeps the
// last bashMaxChars bytes.
type bashOutput struct {
	mu       sync.Mutex
	head     []byte
	tail     []byte // ring contents in order, at most bashMaxChars
	total    int64
	spill    *os.File
	spilled  int64
	progress func(string)
	pending  []byte // complete lines not yet reported
	partial  []byte
	last     time.Time
}

func (o *bashOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.total += int64(len(p))
	if o.spill == nil && len(o.head)+len(p) <= bashMaxChars {
		o.head = append(o.head, p...)
	} else {
		if o.spill == nil {
			f, err := os.CreateTemp("", "keel-bash-*.log")
			if err == nil {
				o.spill = f
				n, _ := f.Write(o.head)
				o.spilled = int64(n)
			}
			o.tail = append(o.tail, o.head...)
			o.head = nil
		}
		if o.spill != nil && o.spilled < bashSpillLimit {
			n, _ := o.spill.Write(p[:min(len(p), int(bashSpillLimit-o.spilled))])
			o.spilled += int64(n)
		}
		o.tail = append(o.tail, p...)
		if len(o.tail) > 2*bashMaxChars {
			o.tail = append(o.tail[:0], o.tail[len(o.tail)-bashMaxChars:]...)
		}
	}
	if o.progress != nil {
		o.partial = append(o.partial, p...)
		if i := bytes.LastIndexByte(o.partial, '\n'); i >= 0 {
			o.pending = append(o.pending, o.partial[:i+1]...)
			o.partial = append(o.partial[:0], o.partial[i+1:]...)
		}
		// Output without newlines, such as a progress bar, is reported as
		// it comes rather than kept until a line ends.
		if len(o.partial) > bashProgressMax {
			o.pending = append(o.pending, o.partial...)
			o.partial = o.partial[:0]
		}
		if len(o.pending) > 2*bashProgressMax {
			o.pending = append(o.pending[:0], o.pending[len(o.pending)-bashProgressMax:]...)
		}
		if len(o.pending) > 0 && time.Since(o.last) >= bashProgressEvery {
			o.report()
		}
	}
	return len(p), nil
}

// bashProgressMax is the most output one progress report carries.
const bashProgressMax = 4096

// report sends pending lines, at most bashProgressMax bytes of their end.
// o.mu is held.
func (o *bashOutput) report() {
	text := o.pending
	if len(text) > bashProgressMax {
		text = text[len(text)-bashProgressMax:]
	}
	o.progress(string(text))
	o.pending = o.pending[:0]
	o.last = time.Now()
}

func (o *bashOutput) flushProgress() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.progress == nil {
		return
	}
	o.pending = append(o.pending, o.partial...)
	o.partial = nil
	if len(o.pending) > 0 {
		o.report()
	}
}

// result returns the text for the model, whether it was cut, and the spill
// file's path.
func (o *bashOutput) result() (text string, truncated bool, file string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spill == nil && o.tail == nil {
		return strings.ToValidUTF8(string(o.head), "�"), false, ""
	}
	tail := o.tail
	if len(tail) > bashMaxChars {
		tail = tail[len(tail)-bashMaxChars:]
	}
	// Do not start in the middle of a character.
	for len(tail) > 0 && tail[0]&0xC0 == 0x80 {
		tail = tail[1:]
	}
	if o.spill != nil {
		file = o.spill.Name()
	}
	return string(tail), true, file
}

func (o *bashOutput) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spill != nil {
		_ = o.spill.Close()
	}
}
