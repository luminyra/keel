package tools

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/sandbox"
)

// Limits of background shells.
const (
	// jobMaxRunning caps the background shells running in one session.
	jobMaxRunning = 16
	// jobBufferBytes is how much unread output a background shell keeps.
	jobBufferBytes = 1 << 20
	// jobMaxEnded caps the ended background shells a session keeps for
	// BashOutput to report on.
	jobMaxEnded = 16
)

// liveJobs are the background shells of this process that are running.
var liveJobs sync.Map // *job → struct{}

// StopBackgroundShells kills every background shell this process started
// with Bash run_in_background, with everything they started, and waits up
// to five seconds for them to end. Background shells run in process groups
// of their own and outlive the program unless it calls this before it
// exits.
func StopBackgroundShells() {
	var jobs []*job
	liveJobs.Range(func(k, _ any) bool {
		jobs = append(jobs, k.(*job))
		return true
	})
	deadline := time.After(5 * time.Second)
	for _, j := range jobs {
		j.mu.Lock()
		j.killed = true
		j.mu.Unlock()
		_ = bashKill(j.cmd)
	}
	for _, j := range jobs {
		select {
		case <-j.done:
		case <-deadline:
			return
		}
	}
}

// jobsKey is the key of a session's background shells in keel.State.
type jobsKey struct{}

// jobRegistry holds the background shells of one session.
type jobRegistry struct {
	mu   sync.Mutex
	seq  int
	jobs map[string]*job
}

// job is one background shell.
type job struct {
	id      string
	command string
	cmd     *exec.Cmd
	started time.Time
	done    chan struct{}

	mu      sync.Mutex
	buf     []byte // unread output
	dropped int64  // unread output dropped for space
	code    int
	killed  bool
	// reported is set once BashOutput has reported the shell ended.
	reported bool
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.buf = append(j.buf, p...)
	if over := len(j.buf) - jobBufferBytes; over > 0 {
		j.dropped += int64(over)
		j.buf = append(j.buf[:0], j.buf[over:]...)
	}
	return len(p), nil
}

func (j *job) running() bool {
	select {
	case <-j.done:
		return false
	default:
		return true
	}
}

func jobsOf(call *keel.Call) (*jobRegistry, error) {
	if call.State == nil {
		return nil, errors.New("background shells need a session")
	}
	v, _ := call.State.LoadOrStore(jobsKey{}, &jobRegistry{jobs: map[string]*job{}})
	return v.(*jobRegistry), nil
}

// jobStart starts a command in the background. The process outlives the
// call; KillShell or [StopBackgroundShells] stops it.
func jobStart(_ context.Context, o BashOptions, call *keel.Call, line string, unsandboxed bool) (keel.Result, error) {
	reg, err := jobsOf(call)
	if err != nil {
		return keel.Result{}, err
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.prune()
	running := 0
	for _, j := range reg.jobs {
		if j.running() {
			running++
		}
	}
	if running >= jobMaxRunning {
		return keel.Result{}, fmt.Errorf("%d background shells are already running; stop one with KillShell first", running)
	}
	cmd, err := o.command(context.Background(), call, line, unsandboxed)
	if err != nil {
		return keel.Result{}, err
	}
	reg.seq++
	j := &job{id: fmt.Sprintf("bash_%d", reg.seq), command: line, cmd: cmd, started: time.Now(), done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = j, j
	if err := cmd.Start(); err != nil {
		sandbox.Release(cmd)
		return keel.Result{}, fmt.Errorf("start command: %w", err)
	}
	reg.jobs[j.id] = j
	liveJobs.Store(j, struct{}{})
	go func() {
		err := cmd.Wait()
		sandbox.Release(cmd)
		j.mu.Lock()
		j.code = bashExitCode(cmd, err)
		j.mu.Unlock()
		liveJobs.Delete(j)
		close(j.done)
	}()
	text := fmt.Sprintf("Started background shell %s (process %d). Read its output with BashOutput {\"bash_id\": %q}; stop it with KillShell {\"shell_id\": %q}.",
		j.id, cmd.Process.Pid, j.id, j.id)
	return keel.Result{Content: keel.Text(text).Content, Details: BashDetails{ShellID: j.id}}, nil
}

// prune forgets ended shells whose end BashOutput reported, and the oldest
// ended ones beyond jobMaxEnded. reg.mu is held.
func (reg *jobRegistry) prune() {
	var ended []*job
	for id, j := range reg.jobs {
		if j.running() {
			continue
		}
		j.mu.Lock()
		reported := j.reported
		j.mu.Unlock()
		if reported {
			delete(reg.jobs, id)
		} else {
			ended = append(ended, j)
		}
	}
	if len(ended) > jobMaxEnded {
		slices.SortFunc(ended, func(a, b *job) int { return a.started.Compare(b.started) })
		for _, j := range ended[:len(ended)-jobMaxEnded] {
			delete(reg.jobs, j.id)
		}
	}
}

func (reg *jobRegistry) get(id string) (*job, error) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	j, ok := reg.jobs[id]
	if !ok {
		var ids []string
		for k := range reg.jobs {
			ids = append(ids, k)
		}
		if len(ids) == 0 {
			return nil, fmt.Errorf("there is no background shell %q; none was started", id)
		}
		return nil, fmt.Errorf("there is no background shell %q; known shells: %s", id, strings.Join(ids, ", "))
	}
	return j, nil
}

const bashOutputDescription = `Returns the output a background shell started with Bash run_in_background produced since the last call, and whether it is still running.

- filter is a regular expression (RE2); only matching lines are shown, though all new output counts as read.`

type bashOutputArgs struct {
	BashID string `json:"bash_id"`
	Filter string `json:"filter,omitzero"`
}

func (a bashOutputArgs) Validate() error {
	if a.BashID == "" {
		return errors.New("bash_id is empty")
	}
	if _, err := regexp.Compile(a.Filter); err != nil {
		return fmt.Errorf("filter: %w", err)
	}
	return nil
}

var bashOutputSchema = jsontext.Value(`{
  "type": "object",
  "properties": {
    "bash_id": {"type": "string", "description": "The ID of the background shell."},
    "filter": {"type": "string", "description": "Only show lines matching this regular expression."}
  },
  "required": ["bash_id"],
  "additionalProperties": false
}`)

// BashOutputDetails are the details of a BashOutput result.
type BashOutputDetails struct {
	ShellID string `json:"shell_id"`
	Running bool   `json:"running"`
	// ExitCode is set once the shell has ended.
	ExitCode *int  `json:"exit_code,omitzero"`
	Dropped  int64 `json:"dropped,omitzero"`
}

type bashOutputTool struct{ o BashOptions }

// BashOutput returns the BashOutput tool, which reads the new output of a
// background shell.
func BashOutput(o BashOptions) keel.Tool { return &bashOutputTool{o} }

func (t *bashOutputTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{Name: "BashOutput", Description: bashOutputDescription, Schema: bashOutputSchema, ReadOnly: true}
}

func (t *bashOutputTool) Run(_ context.Context, call *keel.Call) (keel.Result, error) {
	var a bashOutputArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	reg, err := jobsOf(call)
	if err != nil {
		return keel.Result{}, err
	}
	j, err := reg.get(a.BashID)
	if err != nil {
		return keel.Result{}, err
	}
	running := j.running()
	j.mu.Lock()
	out, dropped, code, killed := string(j.buf), j.dropped, j.code, j.killed
	j.buf, j.dropped = nil, 0
	j.reported = j.reported || !running
	j.mu.Unlock()
	if a.Filter != "" {
		re := regexp.MustCompile(a.Filter)
		var keep []string
		for line := range strings.Lines(out) {
			if re.MatchString(line) {
				keep = append(keep, line)
			}
		}
		out = strings.Join(keep, "")
	}
	d := BashOutputDetails{ShellID: j.id, Running: running, Dropped: dropped}
	var b strings.Builder
	switch {
	case running:
		fmt.Fprintf(&b, "Status: running for %s\n", bashDuration(time.Since(j.started)))
	case killed:
		d.ExitCode = &code
		b.WriteString("Status: killed\n")
	default:
		d.ExitCode = &code
		fmt.Fprintf(&b, "Status: exited with code %d\n", code)
	}
	if dropped > 0 {
		fmt.Fprintf(&b, "(%d bytes of earlier output were dropped because nobody read them)\n", dropped)
	}
	out = strings.ToValidUTF8(out, "�")
	if len(out) > bashMaxChars {
		out = "…" + out[len(out)-bashMaxChars:]
	}
	if out == "" {
		out = "(no new output)"
	}
	b.WriteString("Output:\n" + out)
	return keel.Result{Content: keel.Text(b.String()).Content, Details: d}, nil
}

const killShellDescription = `Stops a background shell started with Bash run_in_background, with everything it started.`

type killShellArgs struct {
	ShellID string `json:"shell_id"`
}

func (a killShellArgs) Validate() error {
	if a.ShellID == "" {
		return errors.New("shell_id is empty")
	}
	return nil
}

var killShellSchema = jsontext.Value(`{
  "type": "object",
  "properties": {
    "shell_id": {"type": "string", "description": "The ID of the background shell to stop."}
  },
  "required": ["shell_id"],
  "additionalProperties": false
}`)

type killShellTool struct{ o BashOptions }

// KillShell returns the KillShell tool, which stops a background shell.
func KillShell(o BashOptions) keel.Tool { return &killShellTool{o} }

func (t *killShellTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{Name: "KillShell", Description: killShellDescription, Schema: killShellSchema, Idempotent: true}
}

func (t *killShellTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a killShellArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	reg, err := jobsOf(call)
	if err != nil {
		return keel.Result{}, err
	}
	j, err := reg.get(a.ShellID)
	if err != nil {
		return keel.Result{}, err
	}
	if !j.running() {
		return keel.Text(fmt.Sprintf("Shell %s had already ended.", j.id)), nil
	}
	j.mu.Lock()
	j.killed = true
	j.mu.Unlock()
	_ = bashKill(j.cmd)
	select {
	case <-j.done:
	case <-time.After(5 * time.Second):
		return keel.Result{}, fmt.Errorf("shell %s did not stop within 5 seconds", j.id)
	case <-ctx.Done():
		return keel.Result{}, ctx.Err()
	}
	return keel.Text(fmt.Sprintf("Killed shell %s.", j.id)), nil
}
