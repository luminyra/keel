package mcp

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// stderrLimit bounds the standard error kept from a stdio server.
const stderrLimit = 64 << 10

// stdio runs a server process and exchanges newline-delimited JSON-RPC
// messages over its standard input and output.
type stdio struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	handle func(*message) []byte

	wmu sync.Mutex // serializes writes

	mu      sync.Mutex
	pending map[int64]chan *message
	err     error // set when the read loop ended
	done    chan struct{}

	emu    sync.Mutex
	stderr []byte
}

func startStdio(s Server, handle func(*message) []byte) (*stdio, error) {
	cmd := exec.Command(s.Command, s.Args...)
	cmd.Dir = s.Dir
	// A killed server's children may hold its output open; stop waiting
	// for them.
	cmd.WaitDelay = time.Second
	if len(s.Env) > 0 {
		cmd.Env = append(os.Environ(), s.Env...)
	}
	t := &stdio{cmd: cmd, handle: handle, pending: map[int64]chan *message{}, done: make(chan struct{})}
	cmd.Stderr = stderrWriter{t}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp: start %s: %w", s.Command, err)
	}
	t.stdin = in
	go t.read(out)
	return t, nil
}

type stderrWriter struct{ t *stdio }

func (w stderrWriter) Write(p []byte) (int, error) {
	w.t.emu.Lock()
	defer w.t.emu.Unlock()
	w.t.stderr = append(w.t.stderr, p...)
	if n := len(w.t.stderr); n > stderrLimit {
		w.t.stderr = append(w.t.stderr[:0], w.t.stderr[n-stderrLimit:]...)
	}
	return len(p), nil
}

func (t *stdio) stderrTail() string {
	t.emu.Lock()
	defer t.emu.Unlock()
	s := string(t.stderr)
	if len(s) > 2000 {
		s = "…" + s[len(s)-2000:]
	}
	return s
}

func (t *stdio) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var m message
		if err := json.Unmarshal(line, &m); err != nil {
			continue // not a message; servers sometimes log to stdout
		}
		if m.Method != "" {
			if answer := t.handle(&m); answer != nil {
				_ = t.write(answer)
			}
			continue
		}
		id, ok := idOf(m.ID)
		if !ok {
			continue
		}
		t.mu.Lock()
		ch := t.pending[id]
		delete(t.pending, id)
		t.mu.Unlock()
		if ch != nil {
			ch <- &m
		}
	}
	err := sc.Err()
	if err == nil {
		err = errors.New("mcp: server closed its output")
	}
	t.mu.Lock()
	t.err = err
	for id, ch := range t.pending {
		close(ch)
		delete(t.pending, id)
	}
	t.mu.Unlock()
	close(t.done)
}

func (t *stdio) write(b []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	if _, err := t.stdin.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("mcp: write to server: %w", err)
	}
	return nil
}

func (t *stdio) request(ctx context.Context, id int64, body []byte) (*message, error) {
	ch := make(chan *message, 1)
	t.mu.Lock()
	if t.err != nil {
		err := t.err
		t.mu.Unlock()
		return nil, err
	}
	t.pending[id] = ch
	t.mu.Unlock()
	if err := t.write(body); err != nil {
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
		return nil, err
	}
	select {
	case m, ok := <-ch:
		if !ok {
			t.mu.Lock()
			err := t.err
			t.mu.Unlock()
			return nil, err
		}
		return m, nil
	case <-ctx.Done():
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (t *stdio) notify(_ context.Context, body []byte) error { return t.write(body) }

// close closes the server's input, waits briefly for it to exit, and kills
// it otherwise.
func (t *stdio) close() error {
	_ = t.stdin.Close()
	exited := make(chan struct{})
	go func() { _ = t.cmd.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		_ = t.cmd.Process.Kill()
		<-exited
	}
	return nil
}
