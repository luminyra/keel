package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/tools"
)

// printMode answers one prompt, or continues the session when the prompt
// is empty, and exits with the run's status.
func (a *app) printMode(prompt string) int {
	if a.opts.approve == "pending" {
		a.agent.Policy.Approver = keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
			return keel.Decision{}, keel.ErrPending
		})
	}
	sess, err := a.openSession()
	if err != nil {
		a.warn("%v", err)
		return exitFailed
	}
	var mu sync.Mutex
	var r *renderer
	if a.opts.output == "json" {
		sess.Subscribe(func(e keel.Event) {
			mu.Lock()
			defer mu.Unlock()
			writeLine(a.stdout, e)
		})
	} else {
		r = &renderer{out: a.stdout, info: a.stderr}
		sess.Subscribe(func(e keel.Event) {
			mu.Lock()
			defer mu.Unlock()
			r.event(e)
		})
	}
	var runHandle *keel.Run
	if prompt == "" {
		runHandle, err = sess.Resume(a.ctx)
		if err == nil && runHandle == nil {
			if p := sess.Pending(); len(p) > 0 {
				a.warn("session %s waits for %d approval(s); answer them with: keel --resume %s", sess.ID(), len(p), sess.ID())
				return exitWaiting
			}
			a.warn("no prompt given")
			return exitUsage
		}
	} else {
		runHandle, err = sess.Submit(a.ctx, keel.Input{Text: prompt})
	}
	if err != nil {
		a.warn("%v", err)
		return exitFailed
	}
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)
	go func() {
		select {
		case <-interrupt:
			sess.Abort()
		case <-a.ctx.Done():
			sess.Abort()
		case <-runHandle.Done():
		}
	}()
	out, _ := runHandle.Wait(context.Background())
	mu.Lock()
	if r != nil {
		r.finish()
		if out.Cost > 0 {
			fmt.Fprintf(a.stderr, "· $%s\n", out.Cost)
		}
	}
	mu.Unlock()
	a.leave(sess)
	return a.exitCode(sess, out)
}

func (a *app) exitCode(sess *keel.Session, out keel.Outcome) int {
	switch out.Status {
	case keel.StatusDone:
		return exitOK
	case keel.StatusWaiting:
		a.warn("waiting for approval; continue with: keel --resume %s", sess.ID())
		return exitWaiting
	case keel.StatusLimit:
		a.warn("%s; continue with: keel --resume %s -p 'go on'", orDefault(out.Error, "stopped at the turn limit"), sess.ID())
		return exitLimit
	case keel.StatusAborted:
		if out.Error != "" {
			a.warn("%s", out.Error)
		}
		return exitAborted
	}
	a.warn("%s", out.Error)
	return exitFailed
}

// writeLine writes v as one line of JSON.
func writeLine(w io.Writer, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(map[string]string{"type": "error", "error": err.Error()})
	}
	_, _ = w.Write(append(b, '\n'))
}

// renderer prints a session's events for people: the answer on out, tool
// activity on info.
type renderer struct {
	out, info io.Writer
	midLine   bool
}

func (r *renderer) newline() {
	if r.midLine {
		fmt.Fprintln(r.out)
		r.midLine = false
	}
}

func (r *renderer) event(e keel.Event) {
	switch e.Type {
	case keel.EventTextDelta:
		fmt.Fprint(r.out, e.Text)
		r.midLine = !strings.HasSuffix(e.Text, "\n")
	case keel.EventToolStarted:
		r.newline()
		fmt.Fprintf(r.info, "● %s\n", callSummary(e.Call))
	case keel.EventToolCompleted:
		res := e.Result
		if res.Name == "TodoWrite" && !res.IsError {
			var d tools.TodoDetails
			if json.Unmarshal(res.Details, &d) == nil {
				printTodos(r.info, d.Todos)
				return
			}
		}
		text := strings.TrimSpace(res.Text())
		lines := strings.Count(text, "\n") + 1
		first, _, _ := strings.Cut(text, "\n")
		if len([]rune(first)) > 100 {
			first = string([]rune(first)[:100]) + "…"
		}
		mark := "⎿"
		if res.IsError {
			mark = "✗"
		}
		if lines > 1 {
			fmt.Fprintf(r.info, "  %s %s (+%d lines)\n", mark, first, lines-1)
		} else {
			fmt.Fprintf(r.info, "  %s %s\n", mark, first)
		}
	case keel.EventApprovalRequested:
		r.newline()
		fmt.Fprintf(r.info, "? approval needed: %s (%s)\n", callSummary(e.Call), e.Approval.Reason)
	case keel.EventCompacted:
		r.newline()
		fmt.Fprintln(r.info, "· context compacted")
	case keel.EventError:
		r.newline()
		fmt.Fprintf(r.info, "! %s\n", e.Text)
	case keel.EventMessage:
		r.newline()
	}
}

func (r *renderer) finish() { r.newline() }

// printTodos prints a task list.
func printTodos(w io.Writer, todos []tools.Todo) {
	if len(todos) == 0 {
		fmt.Fprintln(w, "  ⎿ (no tasks)")
		return
	}
	for i, t := range todos {
		lead := "   "
		if i == 0 {
			lead = "  ⎿"
		}
		box := "☐"
		switch t.Status {
		case tools.TodoCompleted:
			box = "☒"
		case tools.TodoInProgress:
			box = "◐"
		}
		fmt.Fprintf(w, "%s %s %s\n", lead, box, t.Content)
	}
}

// callSummary shows a call as Name(main argument).
func callSummary(c *keel.CallInfo) string {
	if c == nil {
		return ""
	}
	var args map[string]any
	_ = json.Unmarshal(c.Args, &args)
	for _, k := range []string{"command", "file_path", "pattern", "url", "description", "skill", "path"} {
		if v, ok := args[k].(string); ok && v != "" {
			v = strings.Join(strings.Fields(v), " ")
			if r := []rune(v); len(r) > 80 {
				v = string(r[:80]) + "…"
			}
			return c.Name + "(" + v + ")"
		}
	}
	return c.Name
}
