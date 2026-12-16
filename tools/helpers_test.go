package tools

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/keel"
)

// newCall returns a call in dir with session state and args marshaled
// from v.
func newCall(t *testing.T, dir string, state *keel.State, v any) *keel.Call {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if state == nil {
		state = &keel.State{}
	}
	return &keel.Call{ID: "c1", Args: b, Dir: dir, State: state, Progress: func(string) {}}
}

// run runs tool with args and returns the result text and error.
func run(t *testing.T, tool keel.Tool, dir string, state *keel.State, args any) (keel.Result, string, error) {
	t.Helper()
	res, err := tool.Run(context.Background(), newCall(t, dir, state, args))
	var text strings.Builder
	for _, p := range res.Content {
		text.WriteString(p.Text)
	}
	return res, text.String(), err
}

// write creates files under dir from a map of relative path to content.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type m = map[string]any
