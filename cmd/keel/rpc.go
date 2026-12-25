package main

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/tools"
	"github.com/luminyra/loom"
	"github.com/luminyra/toll"
)

// The RPC protocol: one JSON object per line in each direction.
//
// Commands on stdin carry a type and an optional id:
//
//	{"id":"1","type":"prompt","text":"fix the test","request_id":"r1","follow_up":false,"images":[{"mime_type":"image/png","data":"…"}]}
//	{"id":"2","type":"abort"}
//	{"id":"3","type":"resolve","approval_id":"apv_…","allow":true,"always":false,"reason":""}
//	{"id":"4","type":"resume"}
//	{"id":"5","type":"compact","focus":"…"}
//	{"id":"6","type":"set_model","model":"claude-opus-5-5"}
//	{"id":"7","type":"set_mode","mode":"acceptEdits"}
//	{"id":"8","type":"state"}
//	{"id":"9","type":"entries"}
//	{"id":"10","type":"sessions"}
//	{"id":"11","type":"open","session":"…"}   // empty session: a new one
//	{"id":"12","type":"rewind","force":false} // undo the last prompt's file changes; continue in a fork
//	{"id":"13","type":"memories"}             // facts, pending ones and open handoffs
//	{"id":"14","type":"review_memory","scope":"project","source":"…","version":0,"allow":true} // as pending lists them
//	{"id":"15","type":"forget_memory","scope":"project","key":"…"}
//
// Every command gets one response line:
//
//	{"type":"response","id":"1","ok":true,"data":{…}}
//	{"type":"response","id":"1","ok":false,"error":"…"}
//
// and session events stream as {"type":"event","event":{…}}. What was
// learned from a session comes as {"type":"memory","session":"…","learned":{…}},
// and its problems as {"type":"memory","error":"…"}. Approvals do
// not block: a call that needs one produces an approval.requested event
// and the run ends with status waiting; send resolve for each.
type rpcCommand struct {
	ID         string     `json:"id,omitzero"`
	Type       string     `json:"type"`
	Text       string     `json:"text,omitzero"`
	RequestID  string     `json:"request_id,omitzero"`
	FollowUp   bool       `json:"follow_up,omitzero"`
	Images     []rpcImage `json:"images,omitzero"`
	ApprovalID string     `json:"approval_id,omitzero"`
	Allow      bool       `json:"allow,omitzero"`
	Always     bool       `json:"always,omitzero"`
	Reason     string     `json:"reason,omitzero"`
	Focus      string     `json:"focus,omitzero"`
	Model      string     `json:"model,omitzero"`
	Mode       string     `json:"mode,omitzero"`
	Session    string     `json:"session,omitzero"`
	Force      bool       `json:"force,omitzero"`
	Scope      string     `json:"scope,omitzero"`
	Key        string     `json:"key,omitzero"`
	Source     string     `json:"source,omitzero"`
	Version    int64      `json:"version,omitzero"`
}

// rpcRewind is the data of a rewind response.
type rpcRewind struct {
	Session string `json:"session"`
	// Prompt is the text of the undone prompt, to edit and send again.
	Prompt string `json:"prompt"`
	tools.RestoreReport
}

type rpcImage struct {
	MIMEType string `json:"mime_type"`
	Data     string `json:"data"`
}

type rpcResponse struct {
	Type  string `json:"type"`
	ID    string `json:"id,omitzero"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitzero"`
	Data  any    `json:"data,omitzero"`
}

type rpcEvent struct {
	Type  string     `json:"type"`
	Event keel.Event `json:"event"`
}

type rpcState struct {
	Session string          `json:"session"`
	Model   string          `json:"model"`
	Mode    keel.Mode       `json:"mode"`
	Busy    bool            `json:"busy"`
	Pending []keel.Approval `json:"pending"`
	Queued  []keel.Queued   `json:"queued"`
	Cost    toll.Amount     `json:"cost"`
	Todos   []tools.Todo    `json:"todos"`
	Dir     string          `json:"dir"`
}

func (a *app) rpc() int {
	a.agent.Policy.Approver = keel.ApproverFunc(func(context.Context, keel.ApprovalRequest) (keel.Decision, error) {
		return keel.Decision{}, keel.ErrPending
	})
	var mu sync.Mutex
	write := func(v any) {
		mu.Lock()
		defer mu.Unlock()
		writeLine(a.stdout, v)
	}
	a.onMemory = func(l rpcLearned) { write(l) }
	sess, err := a.openSession()
	if err != nil {
		write(rpcResponse{Type: "response", Error: err.Error()})
		return exitFailed
	}
	unsub := sess.Subscribe(func(e keel.Event) { write(rpcEvent{Type: "event", Event: e}) })
	defer func() { unsub() }()
	write(rpcResponse{Type: "ready", OK: true, Data: a.state(sess)})

	sc := bufio.NewScanner(a.stdin)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(jsontext.Value(line)) == 0 {
			continue
		}
		var c rpcCommand
		if err := json.Unmarshal(line, &c); err != nil {
			write(rpcResponse{Type: "response", Error: "invalid command: " + err.Error()})
			continue
		}
		data, next, err := a.rpcCommand(sess, c)
		if next != nil {
			unsub()
			a.switched(sess, next, c.Type == "rewind")
			sess = next
			unsub = sess.Subscribe(func(e keel.Event) { write(rpcEvent{Type: "event", Event: e}) })
			if data == nil {
				data = a.state(sess)
			}
		}
		resp := rpcResponse{Type: "response", ID: c.ID, OK: err == nil, Data: data}
		if err != nil {
			resp.Error = err.Error()
		}
		write(resp)
	}
	sess.Abort()
	a.leave(sess)
	return exitOK
}

func (a *app) state(s *keel.Session) rpcState {
	mode := a.agent.Policy.Mode
	if mode == "" {
		mode = keel.ModeDefault
	}
	return rpcState{Session: s.ID(), Model: s.Model().Info().Name, Mode: mode, Busy: s.Busy(), Pending: s.Pending(), Queued: s.Queue(), Cost: s.Cost(), Todos: tools.Todos(s.Entries()), Dir: a.dir}
}

func runInfo(r *keel.Run) any {
	if r == nil {
		return nil
	}
	return map[string]string{"run": r.ID}
}

func (a *app) rpcCommand(sess *keel.Session, c rpcCommand) (any, *keel.Session, error) {
	switch c.Type {
	case "prompt":
		in := keel.Input{Text: c.Text, RequestID: c.RequestID, FollowUp: c.FollowUp}
		for _, img := range c.Images {
			in.Parts = append(in.Parts, loom.Part{Kind: loom.PartImage, Media: &loom.Media{MIMEType: img.MIMEType, Data: img.Data}})
		}
		r, err := sess.Submit(a.ctx, in)
		return runInfo(r), nil, err
	case "abort":
		sess.Abort()
		return nil, nil, nil
	case "resolve":
		r, err := sess.Resolve(a.ctx, keel.Decision{ID: c.ApprovalID, Allow: c.Allow, Always: c.Always, Reason: c.Reason, By: "rpc"})
		return runInfo(r), nil, err
	case "resume":
		r, err := sess.Resume(a.ctx)
		return runInfo(r), nil, err
	case "compact":
		return nil, nil, sess.Compact(a.ctx, c.Focus)
	case "set_model":
		m, err := a.newModel(c.Model)
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, sess.SetModel(a.ctx, m)
	case "set_mode":
		if sess.Busy() {
			return nil, nil, keel.ErrBusy
		}
		m, err := keel.ParseMode(c.Mode)
		if err != nil {
			return nil, nil, err
		}
		a.agent.Policy.Mode = m
		return nil, nil, nil
	case "state":
		return a.state(sess), nil, nil
	case "entries":
		return sess.Entries(), nil, nil
	case "sessions":
		infos, err := a.store.List(a.ctx)
		return infos, nil, err
	case "open":
		if sess.Busy() {
			return nil, nil, keel.ErrBusy
		}
		id := c.Session
		if id == "" {
			id = newSessionID()
		}
		next, err := a.agent.Open(a.ctx, id)
		return nil, next, err
	case "rewind":
		_, prompt := tools.LastPrompt(sess.Entries())
		next, rep, err := a.checkpoints.Rewind(a.ctx, sess, newSessionID(), c.Force)
		if err != nil {
			if errors.Is(err, tools.ErrConflict) {
				err = fmt.Errorf("%w: %s", err, strings.Join(rep.Conflicts, ", "))
			}
			return nil, nil, err
		}
		return rpcRewind{Session: next.ID(), Prompt: prompt, RestoreReport: rep}, next, nil
	case "memories", "review_memory", "forget_memory":
		data, err := a.rpcMemory(c)
		return data, nil, err
	case "":
		return nil, nil, errors.New("command without type")
	}
	return nil, nil, fmt.Errorf("unknown command type %q", c.Type)
}
