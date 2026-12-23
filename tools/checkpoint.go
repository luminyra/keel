package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/fspath"
)

// Checkpoints keeps the contents of files before and after the file tools
// change them, so that the changes can be undone. Contents are stored once
// each, named by their SHA-256, in a directory that may be shared by any
// number of sessions and processes. Nothing is ever deleted from it; remove
// the directory to reclaim the space.
//
// Only changes made by Write, Edit and apply_patch are recorded; what shell
// commands do to files is not.
type Checkpoints struct {
	dir string
}

// NewCheckpoints returns a store in dir, created on first use.
func NewCheckpoints(dir string) *Checkpoints { return &Checkpoints{dir: dir} }

// FileChange is one change a tool made to a file, as stored in the
// result's details under "changes". Before and After name stored contents;
// empty means the file did not exist.
type FileChange struct {
	Path   string `json:"path"`
	Before string `json:"before,omitzero"`
	After  string `json:"after,omitzero"`
}

func contentID(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (c *Checkpoints) path(id string) string { return filepath.Join(c.dir, id[:2], id[2:]) }

// put stores b and returns its ID.
func (c *Checkpoints) put(b []byte) (string, error) {
	id := contentID(b)
	p := c.path(id)
	if _, err := os.Stat(p); err == nil {
		return id, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", fmt.Errorf("checkpoint: %w", err)
	}
	if _, err := writeAtomic(fspath.Canonical(p), b, 0o600); err != nil {
		return "", fmt.Errorf("checkpoint: %w", err)
	}
	return id, nil
}

func (c *Checkpoints) get(id string) ([]byte, error) {
	if len(id) != 64 {
		return nil, fmt.Errorf("checkpoint: bad content ID %q", id)
	}
	b, err := os.ReadFile(c.path(id))
	if err != nil {
		return nil, fmt.Errorf("checkpoint: %w", err)
	}
	if contentID(b) != id {
		return nil, fmt.Errorf("checkpoint: content %s is corrupt", id)
	}
	return b, nil
}

// record stores the contents of a change; a nil slice is a file that does
// not exist. A nil store records nothing.
func (c *Checkpoints) record(path string, before, after []byte) ([]FileChange, error) {
	if c == nil {
		return nil, nil
	}
	ch := FileChange{Path: path}
	var err error
	if before != nil {
		if ch.Before, err = c.put(before); err != nil {
			return nil, err
		}
	}
	if after != nil {
		if ch.After, err = c.put(after); err != nil {
			return nil, err
		}
	}
	return []FileChange{ch}, nil
}

// Changes returns the file changes recorded in entries, oldest first.
func Changes(entries []keel.Entry) []FileChange {
	var out []FileChange
	for _, e := range entries {
		if e.Kind != keel.KindToolResult || e.Result == nil || len(e.Result.Details) == 0 {
			continue
		}
		var d struct {
			Changes []FileChange `json:"changes"`
		}
		if json.Unmarshal(e.Result.Details, &d) == nil {
			out = append(out, d.Changes...)
		}
	}
	return out
}

// RestoreReport says what [Checkpoints.Restore] did.
type RestoreReport struct {
	// Restored are the files written back, Removed the files deleted
	// because they did not exist before.
	Restored []string `json:"restored,omitzero"`
	Removed  []string `json:"removed,omitzero"`
	// Conflicts are files that no longer have the content the last change
	// gave them: something else changed them.
	Conflicts []string `json:"conflicts,omitzero"`
}

// ErrConflict is returned by [Checkpoints.Restore] and
// [Checkpoints.Rewind] when files changed after the tools changed them.
var ErrConflict = errors.New("files changed since; restoring would overwrite those changes")

// Restore undoes changes: every file gets the content it had before the
// first of its changes. A file whose current content is not what the last
// of its changes left was changed by something else: unless force is set,
// Restore then writes nothing, lists those files in Conflicts and returns
// [ErrConflict].
func (c *Checkpoints) Restore(changes []FileChange, force bool) (RestoreReport, error) {
	var rep RestoreReport
	type span struct{ before, after string }
	spans := map[string]*span{}
	var order []string
	for _, ch := range changes {
		s, ok := spans[ch.Path]
		if !ok {
			s = &span{before: ch.Before}
			spans[ch.Path] = s
			order = append(order, ch.Path)
		}
		s.after = ch.After
	}
	slices.Sort(order)
	// The content is compared and replaced at the place the path led to
	// first.
	at := map[string]pin{}
	for _, p := range order {
		at[p] = locate(p)
	}
	current := func(p string) (string, error) {
		b, err := os.ReadFile(at[p].real)
		switch {
		case err == nil:
			return contentID(b), nil
		case errors.Is(err, os.ErrNotExist):
			return "", nil
		}
		return "", err
	}
	for _, p := range order {
		now, err := current(p)
		if err != nil {
			return rep, err
		}
		if s := spans[p]; now != s.before && now != s.after {
			rep.Conflicts = append(rep.Conflicts, p)
		}
	}
	if len(rep.Conflicts) > 0 && !force {
		return rep, ErrConflict
	}
	var errs []error
	for _, p := range order {
		s := spans[p]
		now, err := current(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if now == s.before {
			continue // already as it was
		}
		if s.before == "" {
			if err := remove(at[p].link); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
				continue
			}
			rep.Removed = append(rep.Removed, p)
			continue
		}
		b, err := c.get(s.before)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
			continue
		}
		mode := os.FileMode(0o644)
		if info, err := os.Stat(at[p].real); err == nil {
			mode = info.Mode().Perm()
		} else if err := os.MkdirAll(filepath.Dir(at[p].real), 0o755); err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err := writeAtomic(at[p].real, b, mode); err != nil {
			errs = append(errs, err)
			continue
		}
		rep.Restored = append(rep.Restored, p)
	}
	return rep, errors.Join(errs...)
}

// LastPrompt returns the ID and text of the last message a person sent in
// entries, or an empty ID when there is none.
func LastPrompt(entries []keel.Entry) (id, text string) {
	for _, e := range slices.Backward(entries) {
		if m := e.Message; e.Kind == keel.KindMessage && m != nil && m.Role == keel.User && m.Meta == "" {
			return e.ID, m.Text()
		}
	}
	return "", ""
}

// Rewind undoes the last prompt of session s: it restores the files the
// tools changed since that prompt, then forks the conversation before it
// into the new session newID, which it returns, so that the prompt can be
// sent again or differently. s itself is left as it was. If files changed
// since, nothing happens and the error is [ErrConflict], unless force is
// set. s must be idle and its agent must have a store.
func (c *Checkpoints) Rewind(ctx context.Context, s *keel.Session, newID string, force bool) (*keel.Session, RestoreReport, error) {
	if s.Busy() {
		return nil, RestoreReport{}, keel.ErrBusy
	}
	entries := s.Entries()
	id, _ := LastPrompt(entries)
	if id == "" {
		return nil, RestoreReport{}, errors.New("nothing to rewind: the session has no prompt")
	}
	i := slices.IndexFunc(entries, func(e keel.Entry) bool { return e.ID == id })
	if q := entries[i].Message.Queued; q != "" {
		// The prompt waited in the queue: cut before it was queued, so
		// that the fork does not take it in again.
		if slices.ContainsFunc(entries, func(e keel.Entry) bool { return e.ID == q }) {
			id = q
		}
	}
	rep, err := c.Restore(Changes(entries[i:]), force)
	if err != nil {
		return nil, rep, err
	}
	ns, err := s.Agent().Fork(ctx, s.ID(), newID, id)
	return ns, rep, err
}
