package keel

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strings"

	"github.com/luminyra/loom"
	"github.com/luminyra/toll"
)

// Subagent is an agent the model can hand a task to with the Task tool. It
// works in a session of its own, so its searching and reading do not fill
// the parent's context; only its final answer comes back.
type Subagent struct {
	// Name is the value of the subagent_type argument, such as "explore".
	Name string
	// Description tells the model when to use it.
	Description string
	// System is the subagent's system prompt. Empty uses the parent's.
	System string
	// Tools names the tools it may use. Empty gives it all of the parent's
	// tools except Task, so subagents do not nest.
	Tools []string
	// Model is its model. Nil uses the parent session's current model.
	Model Model
	// MaxTurns limits its run. Zero uses the parent agent's limit.
	MaxTurns int
}

// GeneralPurpose is the subagent [TaskTool] offers when given none.
var GeneralPurpose = Subagent{
	Name: "general-purpose",
	Description: "Researches a question, searches code or carries out a multi-step task on its own " +
		"and reports back. Use it when a search would take many reads or the work is independent.",
}

// TaskTool returns the Task tool, which runs a subagent to completion and
// returns its final answer. Each call gets a session of its own in the
// parent's store, named after the parent session and the call. Calls of
// one response run in parallel; each tool call a subagent makes goes
// through the parent's permission policy and hooks.
func TaskTool(subagents ...Subagent) Tool {
	if len(subagents) == 0 {
		subagents = []Subagent{GeneralPurpose}
	}
	var desc strings.Builder
	desc.WriteString("Launch a subagent that works on a task autonomously in its own context and returns a final report. " +
		"Give it a complete, self-contained prompt: it does not see this conversation. " +
		"Launch several in one response to run them in parallel. Available subagents:\n")
	names := make([]string, len(subagents))
	for i, s := range subagents {
		names[i] = s.Name
		fmt.Fprintf(&desc, "- %s: %s\n", s.Name, s.Description)
	}
	enum, _ := jsonString(names)
	schema := `{"type":"object","properties":{` +
		`"description":{"type":"string","description":"A short (3-5 word) description of the task"},` +
		`"prompt":{"type":"string","description":"The task for the subagent to perform"},` +
		`"subagent_type":{"type":"string","enum":` + enum + `,"description":"The subagent to use"}},` +
		`"required":["description","prompt"],"additionalProperties":false}`
	return &taskTool{subagents: subagents, spec: ToolSpec{
		Name: "Task", Description: desc.String(), Schema: jsontext.Value(schema),
		// The subagent's own calls are checked one by one, so launching
		// it needs no approval, and parallel launches are fine.
		ReadOnly: true,
	}}
}

func jsonString(v []string) (string, error) {
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%q", s)
	}
	b.WriteByte(']')
	return b.String(), nil
}

type taskTool struct {
	subagents []Subagent
	spec      ToolSpec
}

func (t *taskTool) Spec() ToolSpec { return t.spec }

type taskArgs struct {
	Description  string `json:"description"`
	Prompt       string `json:"prompt"`
	SubagentType string `json:"subagent_type"`
}

// TaskDetails is the Details of a Task result.
type TaskDetails struct {
	Session string      `json:"session"`
	Status  Status      `json:"status"`
	Turns   int         `json:"turns"`
	Usage   loom.Usage  `json:"usage"`
	Cost    toll.Amount `json:"cost,omitzero"`
}

func (t *taskTool) Run(ctx context.Context, call *Call) (Result, error) {
	var in taskArgs
	if err := call.Decode(&in); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return Result{}, fmt.Errorf("prompt is empty")
	}
	def := t.subagents[0]
	if in.SubagentType != "" {
		i := slices.IndexFunc(t.subagents, func(s Subagent) bool { return s.Name == in.SubagentType })
		if i < 0 {
			return Result{}, fmt.Errorf("unknown subagent_type %q", in.SubagentType)
		}
		def = t.subagents[i]
	}
	parent := call.session
	if parent == nil {
		return Result{}, fmt.Errorf("the Task tool runs only inside a keel session")
	}
	child := *parent.agent
	if child.Store == nil {
		child.Store = parent.store
	}
	child.Hooks = Hooks{BeforeTool: parent.agent.Hooks.BeforeTool, AfterTool: parent.agent.Hooks.AfterTool,
		BeforeRequest: parent.agent.Hooks.BeforeRequest}
	if def.System != "" {
		child.System = def.System
	}
	child.Model = def.Model
	if child.Model == nil {
		child.Model = parent.Model()
	}
	child.Resolve = nil
	child.MaxCost = parent.remainingCost()
	if def.MaxTurns > 0 {
		child.MaxTurns = def.MaxTurns
	}
	child.Tools = nil
	for _, tool := range parent.agent.Tools {
		name := tool.Spec().Name
		if tool == Tool(t) || name == t.spec.Name {
			continue
		}
		if len(def.Tools) == 0 || slices.Contains(def.Tools, name) {
			child.Tools = append(child.Tools, tool)
		}
	}
	id := childID(parent.id, call.ID)
	sess, err := child.Open(ctx, id)
	if err != nil {
		return Result{}, err
	}
	stop := sess.Subscribe(func(e Event) {
		if e.Type == EventToolStarted && e.Call != nil {
			call.Progress(e.Call.Name)
		}
	})
	defer stop()
	run, err := sess.Resume(ctx)
	if err != nil {
		return Result{}, err
	}
	if run == nil {
		run, err = sess.Submit(ctx, Input{Text: in.Prompt, RequestID: call.ID})
		if err != nil {
			return Result{}, err
		}
	}
	go func() {
		select {
		case <-ctx.Done():
			sess.Abort()
		case <-run.Done():
		}
	}()
	out, err := run.Wait(context.WithoutCancel(ctx))
	if err != nil {
		return Result{}, err
	}
	parent.addRunCost(out.Cost)
	details := TaskDetails{Session: id, Status: out.Status, Turns: out.Turns, Usage: out.Usage, Cost: out.Cost}
	text := out.Text
	switch out.Status {
	case StatusDone:
		if text == "" {
			text = "(the subagent finished without a final message)"
		}
		return Result{Content: []loom.Part{loom.Text(text)}, Details: details}, nil
	case StatusWaiting:
		text = "The subagent stopped because a tool call needs approval that cannot be given here. Its partial answer: " + text
	case StatusLimit:
		text = "The subagent reached its turn limit. Its last message: " + text
	case StatusAborted:
		text = "The subagent was aborted."
		if reason := run.ended.Load(); reason != nil {
			call.EndRun(*reason)
		}
	default:
		text = "The subagent failed: " + out.Error
	}
	return Result{Content: []loom.Part{loom.Text(text)}, IsError: true, Details: details}, nil
}

// childID derives a valid session ID for a subagent call.
func childID(parent, callID string) string {
	clean := toolIDPattern.ReplaceAllString(callID, "_")
	id := parent + ".task-" + clean
	if len(id) > 128 {
		id = id[:100] + "-" + newID()[:16]
	}
	return id
}
