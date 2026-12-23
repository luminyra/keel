package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/luminyra/keel"
)

const writeDescription = `Writes a file to the local file system, replacing it if it exists.

- file_path may be absolute or relative to the working directory. Missing parent directories are created.
- To overwrite an existing file you must Read it first in this session. Prefer Edit for changing part of a file; it sends only the change.
- Do not create documentation or README files unless asked.`

type writeArgs struct {
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}

func (a writeArgs) Validate() error {
	if a.FilePath == "" {
		return errors.New("file_path is required")
	}
	return nil
}

// WriteDetails is the Details of a Write result.
type WriteDetails struct {
	Path    string `json:"path"`
	Bytes   int    `json:"bytes"`
	Created bool   `json:"created,omitzero"`
	// Changes is the change, when the tool keeps checkpoints.
	Changes []FileChange `json:"changes,omitzero"`
}

type writeTool struct{ o Options }

// Write returns the Write tool, which creates or replaces a file. Replacing
// a file requires that the session read it and that it has not changed
// since.
func Write(o Options) keel.Tool { return &writeTool{o} }

func (t *writeTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name:        "Write",
		Description: writeDescription,
		Schema: []byte(`{"type":"object","properties":{` +
			`"file_path":{"type":"string","description":"The path of the file to write"},` +
			`"content":{"type":"string","description":"The content to write"}},` +
			`"required":["file_path","content"],"additionalProperties":false}`),
		Idempotent: true,
		Edits:      true,
	}
}

func (t *writeTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a writeArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	return scopeOfEdit(t.o, call, a.FilePath, true)
}

func (t *writeTool) Run(_ context.Context, call *keel.Call) (keel.Result, error) {
	var a writeArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	p, err := t.o.resolve(call, a.FilePath)
	if err != nil {
		return keel.Result{}, err
	}
	if err := refuseEdit(t.o, call, p, true); err != nil {
		return keel.Result{}, err
	}
	at, _ := pinned(call, p)
	mode := os.FileMode(0o644)
	f, info, err := open(call, p)
	created := errors.Is(err, os.ErrNotExist)
	if err == nil {
		defer f.Close()
	}
	switch {
	case created:
		if err := os.MkdirAll(filepath.Dir(at.real), 0o755); err != nil {
			return keel.Result{}, err
		}
	case err != nil:
		return keel.Result{}, err
	case info.IsDir():
		return keel.Result{}, fmt.Errorf("%s is a directory", p)
	case !info.Mode().IsRegular():
		return keel.Result{}, fmt.Errorf("%s is not a regular file (%s)", p, info.Mode().Type())
	default:
		rec, tracked, ok := recall(call, p)
		if !ok {
			return keel.Result{}, fmt.Errorf("%s exists and has not been read in this session. Read it first, then write it", p)
		}
		if tracked && rec.changed(info) {
			return keel.Result{}, fmt.Errorf("%s changed on disk since it was read. Read it again before overwriting it", p)
		}
		mode = info.Mode().Perm()
	}
	var before []byte
	if !created && t.o.Checkpoints != nil {
		if before, err = readAll(f, info); err != nil {
			return keel.Result{}, err
		}
	}
	changes, err := t.o.Checkpoints.record(p, before, []byte(a.Content))
	if err != nil {
		return keel.Result{}, err
	}
	if info, err = writeAtomic(at.real, []byte(a.Content), mode); err != nil {
		return keel.Result{}, err
	}
	remember(call, p, info, true)
	verb := "Updated"
	if created {
		verb = "Created"
	}
	return keel.Result{
		Content: keel.Text(fmt.Sprintf("%s %s (%d bytes).", verb, p, len(a.Content))).Content,
		Details: WriteDetails{Path: p, Bytes: len(a.Content), Created: created, Changes: changes},
	}, nil
}
