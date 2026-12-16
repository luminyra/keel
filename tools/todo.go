package tools

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/luminyra/keel"
)

const todoDescription = `Keeps the task list of this session up to date: what is planned, what is being worked on, and what is done. The user sees the list.

- Use it for work of three or more steps, or when the user gives several tasks. Skip it for a single, simple task.
- Each call replaces the whole list. Send every item, with its current status.
- Have exactly one item in_progress while you work, and mark it completed as soon as it is done, before starting the next. Do not mark an item completed while its tests fail or it is partly done; add a new item for what blocks it instead.
- content says what to do ("Run the tests"); active_form says what is happening ("Running the tests").`

// Todo statuses.
const (
	TodoPending    = "pending"
	TodoInProgress = "in_progress"
	TodoCompleted  = "completed"
)

// Todo is one item of a session's task list.
type Todo struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"active_form,omitzero"`
}

type todoArgs struct {
	Todos []Todo `json:"todos"`
}

func (a todoArgs) Validate() error {
	working := 0
	for i, t := range a.Todos {
		if strings.TrimSpace(t.Content) == "" {
			return fmt.Errorf("todos[%d]: content is empty", i)
		}
		switch t.Status {
		case TodoPending, TodoCompleted:
		case TodoInProgress:
			working++
		default:
			return fmt.Errorf("todos[%d]: status must be pending, in_progress or completed, not %q", i, t.Status)
		}
	}
	if working > 1 {
		return errors.New("only one item may be in_progress at a time")
	}
	return nil
}

// TodoDetails is the Details of a TodoWrite result: the whole list.
type TodoDetails struct {
	Todos []Todo `json:"todos"`
}

type todoTool struct{}

// TodoWrite returns the TodoWrite tool, with which the model keeps a task
// list. The list lives in the session log, as the result's details; [Todos]
// reads the current one back.
func TodoWrite() keel.Tool { return todoTool{} }

func (todoTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name:        "TodoWrite",
		Description: todoDescription,
		Schema: []byte(`{"type":"object","properties":{"todos":{"type":"array","items":{"type":"object","properties":{` +
			`"content":{"type":"string","minLength":1},` +
			`"status":{"type":"string","enum":["pending","in_progress","completed"]},` +
			`"active_form":{"type":"string"}},` +
			`"required":["content","status"],"additionalProperties":false}}},` +
			`"required":["todos"],"additionalProperties":false}`),
		ReadOnly:   true,
		Idempotent: true,
	}
}

// Scope marks every call safe: it changes nothing outside the session.
func (todoTool) Scope(*keel.Call) (keel.Scope, error) { return keel.Scope{Safe: true}, nil }

func (todoTool) Run(_ context.Context, call *keel.Call) (keel.Result, error) {
	var a todoArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	done := 0
	var current string
	for _, t := range a.Todos {
		switch t.Status {
		case TodoCompleted:
			done++
		case TodoInProgress:
			current = t.Content
		}
	}
	text := fmt.Sprintf("Task list updated: %d of %d done.", done, len(a.Todos))
	if current != "" {
		text += " Working on: " + current
	}
	if a.Todos == nil {
		a.Todos = []Todo{}
	}
	return keel.Result{Content: keel.Text(text).Content, Details: TodoDetails{Todos: a.Todos}}, nil
}

// Todos returns the task list of a session log: the one of its last
// successful TodoWrite call, or nil.
func Todos(entries []keel.Entry) []Todo {
	for _, e := range slices.Backward(entries) {
		r := e.Result
		if e.Kind != keel.KindToolResult || r == nil || r.Name != "TodoWrite" || r.IsError || len(r.Details) == 0 {
			continue
		}
		var d TodoDetails
		if json.Unmarshal(r.Details, &d) == nil {
			return d.Todos
		}
	}
	return nil
}
