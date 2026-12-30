package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/memory"
	"github.com/luminyra/keel/tools"
	"github.com/luminyra/loom"
)

// approvalAsk is an approval the run goroutine waits for the user to answer.
type approvalAsk struct {
	req    keel.ApprovalRequest
	answer chan keel.Decision
}

// repl talks with the user line by line. Lines typed while the agent works
// are sent as steering input; approvals are asked inline.
func (a *app) repl(first string) int {
	asks := make(chan approvalAsk)
	a.agent.Policy.Approver = keel.ApproverFunc(func(ctx context.Context, req keel.ApprovalRequest) (keel.Decision, error) {
		ask := approvalAsk{req: req, answer: make(chan keel.Decision, 1)}
		select {
		case asks <- ask:
		case <-ctx.Done():
			return keel.Decision{}, ctx.Err()
		}
		select {
		case d := <-ask.answer:
			return d, nil
		case <-ctx.Done():
			return keel.Decision{}, ctx.Err()
		}
	})
	sess, err := a.openSession()
	if err != nil {
		a.warn("%v", err)
		return exitFailed
	}
	defer func() { a.leave(sess) }()
	var mu sync.Mutex
	r := &renderer{out: a.stdout, info: a.stdout}
	sess.Subscribe(func(e keel.Event) {
		mu.Lock()
		defer mu.Unlock()
		r.event(e)
	})

	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(a.stdin)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		var buf []string
		for sc.Scan() {
			l := sc.Text()
			if before, ok := strings.CutSuffix(l, "\\"); ok {
				buf = append(buf, before)
				continue
			}
			buf = append(buf, l)
			lines <- strings.Join(buf, "\n")
			buf = nil
		}
		close(lines)
	}()
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)

	fmt.Fprintf(a.stdout, "keel %s · %s · session %s\n%s\nType /help for commands, Ctrl-C to interrupt, Ctrl-D to quit.\n",
		version(), sess.Model().Info().Name, sess.ID(), a.dir)
	if p := sess.Pending(); len(p) > 0 {
		fmt.Fprintf(a.stdout, "This session waits for %d approval(s).\n", len(p))
		for _, ap := range p {
			if !a.answerPending(sess, ap, lines) {
				return exitOK
			}
		}
	}

	// On a terminal, lines typed during a run steer it. Piped input is a
	// script: its lines wait for the run to end, except approval answers.
	steer := isTerminal(a.stdin)
	// runUntilDone waits for a run, relaying approvals and steering.
	runUntilDone := func(run *keel.Run) bool {
		for {
			typed := lines
			if !steer {
				typed = nil
			}
			select {
			case <-run.Done():
				mu.Lock()
				r.finish()
				mu.Unlock()
				out, _ := run.Wait(context.Background())
				switch out.Status {
				case keel.StatusFailed:
					fmt.Fprintf(a.stdout, "! %s\n", out.Error)
				case keel.StatusLimit:
					fmt.Fprintf(a.stdout, "· %s; say \"go on\" to continue\n", orDefault(out.Error, "stopped at the turn limit"))
				case keel.StatusAborted:
					fmt.Fprintf(a.stdout, "· %s\n", orDefault(out.Error, "interrupted"))
				}
				return true
			case ask := <-asks:
				mu.Lock()
				r.newline()
				mu.Unlock()
				fmt.Fprintf(a.stdout, "? Allow %s? %s\n  %s: ",
					callSummary(&keel.CallInfo{Name: ask.req.Call.Name, Args: ask.req.Call.Args}), ask.req.Reason, answerChoices(ask.req.Suggest))
				select {
				case l, ok := <-lines:
					if !ok {
						ask.answer <- keel.Decision{Allow: false, Reason: "the user left"}
						sess.Abort()
						continue
					}
					ask.answer <- parseAnswer(l)
				case <-interrupt:
					ask.answer <- keel.Decision{Allow: false, Reason: "interrupted"}
					sess.Abort()
				}
			case l, ok := <-typed:
				if !ok {
					sess.Abort()
					<-run.Done()
					return false
				}
				if strings.TrimSpace(l) != "" {
					_, _ = sess.Submit(a.ctx, keel.Input{Text: l})
					fmt.Fprintln(a.stdout, "· queued")
				}
			case <-interrupt:
				sess.Abort()
			case <-a.ctx.Done():
				sess.Abort()
			}
		}
	}

	if q := sess.Queue(); len(q) > 0 && len(sess.Pending()) == 0 {
		fmt.Fprintf(a.stdout, "Taking in %d message(s) queued before the session stopped.\n", len(q))
		if run, err := sess.Resume(a.ctx); err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
		} else if run != nil && !runUntilDone(run) {
			return exitOK
		}
	}
	if first != "" {
		run, err := sess.Submit(a.ctx, keel.Input{Text: first})
		if err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
		} else if !runUntilDone(run) {
			return exitOK
		}
	}
	for {
		for _, n := range a.takeNotes() {
			fmt.Fprintln(a.stdout, n)
		}
		fmt.Fprint(a.stdout, "\n› ")
		var l string
		var ok bool
		select {
		case l, ok = <-lines:
		case <-interrupt:
			fmt.Fprintln(a.stdout)
			return exitOK
		case <-a.ctx.Done():
			return exitOK
		}
		if !ok {
			fmt.Fprintln(a.stdout)
			return exitOK
		}
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if note, ok := strings.CutPrefix(l, "/handoff"); ok && a.memory != nil && (note == "" || note[0] == ' ') {
			l = handoffPrompt(strings.TrimSpace(note))
		}
		if strings.HasPrefix(l, "/") {
			next, quit := a.command(sess, l)
			if quit {
				return exitOK
			}
			if next != nil {
				a.switched(sess, next, strings.HasPrefix(l, "/undo"))
				sess = next
				sess.Subscribe(func(e keel.Event) {
					mu.Lock()
					defer mu.Unlock()
					r.event(e)
				})
			}
			continue
		}
		run, err := sess.Submit(a.ctx, keel.Input{Text: l})
		if err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
			continue
		}
		if !runUntilDone(run) {
			return exitOK
		}
	}
}

// answerPending asks about an approval left from an earlier run and, when
// it was the last one, waits for the run it continues.
func (a *app) answerPending(sess *keel.Session, ap keel.Approval, lines <-chan string) bool {
	fmt.Fprintf(a.stdout, "? Allow %s? %s\n  %s: ",
		callSummary(&keel.CallInfo{Name: ap.Tool, Args: ap.Args}), ap.Reason, answerChoices(ap.Suggest))
	l, ok := <-lines
	if !ok {
		return false
	}
	d := parseAnswer(l)
	d.ID = ap.ID
	run, err := sess.Resolve(a.ctx, d)
	if err != nil {
		fmt.Fprintf(a.stdout, "! %v\n", err)
		return true
	}
	if run != nil {
		<-run.Done()
	}
	return true
}

// answerChoices lists the answers to an approval; "always" needs a rule
// to add.
func answerChoices(suggest string) string {
	if suggest == "" {
		return "[y]es  [n]o, or say what to do instead"
	}
	return "[y]es  [a]lways (" + suggest + ")  [n]o, or say what to do instead"
}

func addTokens(a *loom.Usage, b loom.Usage) {
	a.Input += b.Input
	a.CacheRead += b.CacheRead
	a.CacheWrite5m += b.CacheWrite5m
	a.CacheWrite1h += b.CacheWrite1h
	a.Output += b.Output
	a.Reasoning += b.Reasoning
}

func parseAnswer(l string) keel.Decision {
	switch strings.ToLower(strings.TrimSpace(l)) {
	case "y", "yes":
		return keel.Decision{Allow: true, By: "user"}
	case "a", "always":
		return keel.Decision{Allow: true, Always: true, By: "user"}
	case "", "n", "no":
		return keel.Decision{Allow: false, By: "user"}
	}
	return keel.Decision{Allow: false, Reason: "the user said: " + strings.TrimSpace(l), By: "user"}
}

const replHelp = `Commands:
  /help                 this help
  /model [name]         show or switch the model
  /mode [mode]          show or set the permission mode
  /compact [focus]      summarize the conversation now
  /cost                 tokens and cost of this session
  /todos                the task list
  /undo [force]         undo the last prompt: restore the files it changed
                        and continue in a copy of the conversation before it
  /memories             what is remembered, and what waits for review
  /handoff [note]       write down where the work stands for a later session
  /new                  start a new session
  /sessions             list this project's sessions
  /resume <id>          switch to another session
  /session              show the session ID
  /exit                 quit
End a line with \ to continue it on the next line.`

// command runs a slash command. It returns a session to switch to, or
// quit.
func (a *app) command(sess *keel.Session, line string) (next *keel.Session, quit bool) {
	name, arg, _ := strings.Cut(strings.TrimPrefix(line, "/"), " ")
	arg = strings.TrimSpace(arg)
	switch name {
	case "exit", "quit":
		return nil, true
	case "help":
		fmt.Fprintln(a.stdout, replHelp)
	case "session":
		fmt.Fprintln(a.stdout, sess.ID())
	case "todos":
		printTodos(a.stdout, tools.Todos(sess.Entries()))
	case "memories":
		a.memories(arg)
	case "handoff":
		a.memories("") // It is off, and this says so.
	case "undo":
		_, prompt := tools.LastPrompt(sess.Entries())
		ns, rep, err := a.checkpoints.Rewind(a.ctx, sess, newSessionID(), arg == "force")
		if errors.Is(err, tools.ErrConflict) {
			for _, c := range rep.Conflicts {
				fmt.Fprintf(a.stdout, "! %s changed since the agent last edited it\n", c)
			}
			fmt.Fprintln(a.stdout, "! nothing was undone; /undo force overwrites those changes")
			return nil, false
		}
		if err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
			return nil, false
		}
		fmt.Fprintf(a.stdout, "· restored %d file(s), removed %d; session %s continues from before:\n  %s\n",
			len(rep.Restored), len(rep.Removed), ns.ID(), prompt)
		for _, p := range rep.Restored {
			fmt.Fprintf(a.stdout, "  restored %s\n", p)
		}
		for _, p := range rep.Removed {
			fmt.Fprintf(a.stdout, "  removed %s\n", p)
		}
		fmt.Fprintln(a.stdout, "· edits made by shell commands are not undone")
		return ns, false
	case "cost":
		var u loom.Usage
		for _, e := range sess.Entries() {
			if e.Kind == keel.KindMessage && e.Message != nil {
				addTokens(&u, e.Message.Usage)
			}
		}
		fmt.Fprintf(a.stdout, "· %d input, %d cached, %d output tokens", u.Input+u.CacheWrite5m+u.CacheWrite1h, u.CacheRead, u.Output)
		if a.agent.Prices != nil {
			fmt.Fprintf(a.stdout, " · $%s", sess.Cost())
			if c := memory.Cost(sess.Entries()); c > 0 {
				fmt.Fprintf(a.stdout, " and $%s for memory", c)
			}
		}
		fmt.Fprintln(a.stdout)
	case "model":
		if arg == "" {
			fmt.Fprintln(a.stdout, sess.Model().Info().Name)
			return nil, false
		}
		m, err := a.newModel(arg)
		if err == nil {
			err = sess.SetModel(a.ctx, m)
		}
		if err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
		} else {
			fmt.Fprintf(a.stdout, "· model %s\n", m.Info().Name)
		}
	case "mode":
		if arg == "" {
			fmt.Fprintln(a.stdout, orDefault(string(a.agent.Policy.Mode), string(keel.ModeDefault)))
			return nil, false
		}
		m, err := keel.ParseMode(arg)
		if err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
			return nil, false
		}
		// Commands run between runs, so no session reads the policy now.
		a.agent.Policy.Mode = m
		fmt.Fprintf(a.stdout, "· mode %s\n", m)
	case "compact":
		fmt.Fprintln(a.stdout, "· compacting…")
		if err := sess.Compact(a.ctx, arg); err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
		}
	case "new", "clear":
		s, err := a.agent.Open(a.ctx, newSessionID())
		if err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
			return nil, false
		}
		fmt.Fprintf(a.stdout, "· session %s\n", s.ID())
		return s, false
	case "sessions":
		a.listSessions()
	case "resume":
		if arg == "" {
			fmt.Fprintln(a.stdout, "! usage: /resume <id>")
			return nil, false
		}
		s, err := a.agent.Open(a.ctx, arg)
		if err != nil {
			fmt.Fprintf(a.stdout, "! %v\n", err)
			return nil, false
		}
		fmt.Fprintf(a.stdout, "· session %s (%d entries)\n", s.ID(), len(s.Entries()))
		return s, false
	default:
		fmt.Fprintf(a.stdout, "! unknown command /%s; try /help\n", name)
	}
	return nil, false
}
