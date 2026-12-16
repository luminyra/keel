package tools

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

func TestTodoWrite(t *testing.T) {
	tool := TodoWrite()
	res, text, err := run(t, tool, t.TempDir(), nil, map[string]any{"todos": []Todo{
		{Content: "Write the parser", Status: TodoCompleted},
		{Content: "Run the tests", Status: TodoInProgress, ActiveForm: "Running the tests"},
		{Content: "Update the docs", Status: TodoPending},
	}})
	if err != nil || text != "Task list updated: 1 of 3 done. Working on: Run the tests" || len(res.Details.(TodoDetails).Todos) != 3 {
		t.Fatalf("%q %v", text, err)
	}
	if res, _, err := run(t, tool, t.TempDir(), nil, map[string]any{"todos": []Todo{}}); err != nil || res.Details.(TodoDetails).Todos == nil {
		t.Fatalf("empty list: %v", err)
	}
	for _, bad := range [][]Todo{
		{{Content: " ", Status: TodoPending}},
		{{Content: "a", Status: "doing"}},
		{{Content: "a", Status: TodoInProgress}, {Content: "b", Status: TodoInProgress}},
	} {
		if _, _, err := run(t, tool, t.TempDir(), nil, map[string]any{"todos": bad}); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if sc, _ := tool.(keel.Scoper).Scope(nil); !sc.Safe || !tool.Spec().ReadOnly {
		t.Error("TodoWrite is not safe")
	}
	var schema map[string]any
	if err := json.Unmarshal(tool.Spec().Schema, &schema); err != nil {
		t.Fatal(err)
	}
}

func TestTodosFromLog(t *testing.T) {
	m := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("TodoWrite", `{"todos":[{"content":"a","status":"in_progress"}]}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("TodoWrite", `{"todos":[{"content":"a","status":"completed"},{"content":"b","status":"pending"}]}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("TodoWrite", `{"todos":[{"content":"bad","status":"x"}]}`)}},
		keeltest.Reply{Text: "done"},
	)
	s, err := (&keel.Agent{Model: m, Tools: []keel.Tool{TodoWrite()}}).Open(context.Background(), "todo")
	if err != nil {
		t.Fatal(err)
	}
	if Todos(s.Entries()) != nil {
		t.Fatal("todos before any call")
	}
	r, err := s.Submit(context.Background(), keel.Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := r.Wait(context.Background()); out.Status != keel.StatusDone {
		t.Fatal(out)
	}
	got := Todos(s.Entries())
	if len(got) != 2 || got[0].Status != TodoCompleted || got[1].Content != "b" {
		t.Fatalf("todos %+v", got)
	}
	if !strings.Contains(TodoWrite().Spec().Description, "in_progress") {
		t.Error("description")
	}
}
