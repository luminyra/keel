package tools

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
)

func TestBackgroundShell(t *testing.T) {
	dir := t.TempDir()
	state := &keel.State{}
	o := BashOptions{}
	res, text := shRun(t, Bash(o), dir, state, shArgs{"command": "echo hello; echo noise; sleep 0.3; echo world", "run_in_background": true})
	id := res.Details.(BashDetails).ShellID
	if id != "bash_1" || !strings.Contains(text, `"bash_1"`) {
		t.Fatalf("start: %q\n%s", id, text)
	}
	deadline := time.Now().Add(5 * time.Second)
	var all strings.Builder
	for {
		res, text = shRun(t, BashOutput(o), dir, state, shArgs{"bash_id": id, "filter": "hello|world"})
		out := strings.SplitN(text, "Output:\n", 2)[1]
		if out != "(no new output)" {
			all.WriteString(out)
		}
		if d := res.Details.(BashOutputDetails); !d.Running {
			if d.ExitCode == nil || *d.ExitCode != 0 || !strings.Contains(text, "exited with code 0") {
				t.Errorf("ended: %+v\n%s", d, text)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background shell did not end")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if all.String() != "hello\nworld\n" {
		t.Errorf("filtered output = %q", all.String())
	}
	_, text = shRun(t, KillShell(o), dir, state, shArgs{"shell_id": id})
	if !strings.Contains(text, "already ended") {
		t.Errorf("kill ended: %s", text)
	}
}

func TestKillShell(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	state := &keel.State{}
	o := BashOptions{}
	res, _ := shRun(t, Bash(o), dir, state, shArgs{"command": "sleep 30 & echo $! > " + pidFile + "; sleep 30", "run_in_background": true})
	id := res.Details.(BashDetails).ShellID
	child := childPID(t, pidFile)
	_, text := shRun(t, KillShell(o), dir, state, shArgs{"shell_id": id})
	if !strings.Contains(text, "Killed shell "+id) {
		t.Errorf("kill: %s", text)
	}
	res, text = shRun(t, BashOutput(o), dir, state, shArgs{"bash_id": id})
	if d := res.Details.(BashOutputDetails); d.Running || !strings.Contains(text, "killed") {
		t.Errorf("after kill: %+v %s", d, text)
	}
	waitGone(t, child)
}

func TestStopBackgroundShells(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	state := &keel.State{}
	o := BashOptions{}
	res, _ := shRun(t, Bash(o), dir, state, shArgs{"command": "sleep 30 & echo $! > " + pidFile + "; sleep 30", "run_in_background": true})
	id := res.Details.(BashDetails).ShellID
	child := childPID(t, pidFile)
	StopBackgroundShells()
	waitGone(t, child)
	res, text := shRun(t, BashOutput(o), dir, state, shArgs{"bash_id": id})
	if d := res.Details.(BashOutputDetails); d.Running || !strings.Contains(text, "killed") {
		t.Errorf("after stop: %+v %s", d, text)
	}
	StopBackgroundShells() // nothing left
}

func TestJobsPruned(t *testing.T) {
	reg := &jobRegistry{jobs: map[string]*job{}}
	ended := func(id string, at time.Time, reported bool) {
		j := &job{id: id, started: at, done: make(chan struct{}), reported: reported}
		close(j.done)
		reg.jobs[id] = j
	}
	now := time.Now()
	ended("read", now, true)
	for i := range jobMaxEnded + 2 {
		ended("bash_"+strconv.Itoa(i), now.Add(time.Duration(i)*time.Second), false)
	}
	reg.jobs["running"] = &job{id: "running", started: now, done: make(chan struct{})}
	reg.prune()
	if len(reg.jobs) != jobMaxEnded+1 || reg.jobs["read"] != nil || reg.jobs["bash_0"] != nil || reg.jobs["bash_1"] != nil || reg.jobs["running"] == nil {
		t.Errorf("kept %d jobs", len(reg.jobs))
	}
}

func TestBackgroundLimitsAndErrors(t *testing.T) {
	dir := t.TempDir()
	state := &keel.State{}
	o := BashOptions{}
	var ids []string
	for range jobMaxRunning {
		res, _ := shRun(t, Bash(o), dir, state, shArgs{"command": "sleep 30", "run_in_background": true})
		ids = append(ids, res.Details.(BashDetails).ShellID)
	}
	t.Cleanup(func() {
		for _, id := range ids {
			c, _ := shCall(t, dir, state, shArgs{"shell_id": id})
			KillShell(o).Run(context.Background(), c)
		}
	})
	c, _ := shCall(t, dir, state, shArgs{"command": "sleep 1", "run_in_background": true})
	if _, err := Bash(o).Run(t.Context(), c); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("17th shell: %v", err)
	}
	for _, tc := range []struct {
		tool  keel.Tool
		state *keel.State
		args  shArgs
		want  string
	}{
		{BashOutput(o), state, shArgs{"bash_id": "bash_99"}, "known shells"},
		{BashOutput(o), &keel.State{}, shArgs{"bash_id": "bash_1"}, "none was started"},
		{BashOutput(o), nil, shArgs{"bash_id": "bash_1"}, "need a session"},
		{BashOutput(o), state, shArgs{"bash_id": ""}, "bash_id is empty"},
		{BashOutput(o), state, shArgs{"bash_id": "x", "filter": "("}, "filter"},
		{KillShell(o), state, shArgs{"shell_id": ""}, "shell_id is empty"},
		{KillShell(o), state, shArgs{"shell_id": "nope"}, "no background shell"},
		{KillShell(o), nil, shArgs{"shell_id": "nope"}, "need a session"},
		{Bash(o), nil, shArgs{"command": "true", "run_in_background": true}, "need a session"},
		{Bash(BashOptions{Shell: "/nonexistent/sh"}), &keel.State{}, shArgs{"command": "true", "run_in_background": true}, "start command"},
	} {
		c, _ := shCall(t, dir, tc.state, tc.args)
		if _, err := tc.tool.Run(t.Context(), c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %v: %v, want %q", tc.tool.Spec().Name, tc.args, err, tc.want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c, _ = shCall(t, dir, state, shArgs{"shell_id": ids[0]})
	// A canceled kill still kills; it may or may not wait.
	KillShell(o).Run(ctx, c)
}

func TestJobBuffer(t *testing.T) {
	j := &job{id: "bash_1", started: time.Now(), done: make(chan struct{})}
	j.Write(make([]byte, jobBufferBytes))
	j.Write([]byte(strings.Repeat("z", bashMaxChars+10)))
	if j.dropped != bashMaxChars+10 || len(j.buf) != jobBufferBytes {
		t.Errorf("dropped %d, kept %d", j.dropped, len(j.buf))
	}
	reg := &jobRegistry{jobs: map[string]*job{"bash_1": j}}
	state := &keel.State{}
	state.Store(jobsKey{}, reg)
	res, text := shRun(t, BashOutput(BashOptions{}), "", state, shArgs{"bash_id": "bash_1"})
	if d := res.Details.(BashOutputDetails); !d.Running || d.Dropped == 0 || !strings.Contains(text, "were dropped") || !strings.Contains(text, "…zzz") {
		t.Errorf("%+v %.200s", d, text)
	}
	close(j.done)
	_, text = shRun(t, BashOutput(BashOptions{}), "", state, shArgs{"bash_id": "bash_1"})
	if !strings.Contains(text, "(no new output)") || !strings.Contains(text, "exited with code 0") {
		t.Errorf("second read: %s", text)
	}
}

func TestKillShellStuck(t *testing.T) {
	// A job whose process never reports its end: the kill gives up when
	// the call's context ends.
	j := &job{id: "bash_1", started: time.Now(), done: make(chan struct{}), cmd: exec.Command("true")}
	state := &keel.State{}
	state.Store(jobsKey{}, &jobRegistry{jobs: map[string]*job{"bash_1": j}})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	c, _ := shCall(t, "", state, shArgs{"shell_id": "bash_1"})
	if _, err := KillShell(BashOptions{}).Run(ctx, c); err == nil {
		t.Error("stuck kill succeeded")
	}
}
