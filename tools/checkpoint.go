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
	"strings"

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
	// Real is where the file was when the tool changed it, without symbolic
	// links. Link is where Path itself was, if that is a link to the file.
	Real string `json:"real,omitzero"`
	Link string `json:"link,omitzero"`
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

// record stores the contents of a change at the given place; a nil slice is a file that does
// not exist. A nil store records nothing.
func (c *Checkpoints) record(path string, at pin, before, after []byte) ([]FileChange, error) {
	if c == nil {
		return nil, nil
	}
	ch := FileChange{Path: path, Real: at.real}
	if at.link != at.real {
		ch.Link = at.link
	}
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

// changers are the tools that record changes. What other tools, such as those
// of MCP servers, have in their details is their word alone.
var changers = map[string]bool{"Write": true, "Edit": true, "apply_patch": true}

// Changes returns the file changes that Write, Edit and apply_patch recorded
// in entries, oldest first.
func Changes(entries []keel.Entry) []FileChange {
	var out []FileChange
	for _, e := range entries {
		if e.Kind != keel.KindToolResult || e.Result == nil || !changers[e.Result.Name] || len(e.Result.Details) == 0 {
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

// elsewhere is the error for a path that does not lead to where the tools
// changed the file.
func elsewhere(p string) error {
	return fmt.Errorf("%s leads to another place than when it was changed, through a symbolic link; restore it by hand", p)
}

// unlinked is [locate] for a path on which there are no symbolic links but
// those of the system in the root directory.
func unlinked(p string) (pin, error) {
	_, links := fspath.Resolve(p)
	if slices.ContainsFunc(links, func(l string) bool { return filepath.Dir(l) != filepath.Dir(filepath.Dir(l)) }) {
		return pin{}, elsewhere(p)
	}
	return locate(p), nil
}

// Restore undoes changes: every file gets the content it had before the
// first of its changes. A file whose current content is not what the last
// of its changes left was changed by something else: unless force is set,
// Restore then writes nothing, lists those files in Conflicts and returns
// [ErrConflict].
//
// The files are those at the Real places of the changes, wherever their paths
// lead now. When a symbolic link has come in the way, Restore fails, also with
// force, as it does for a change without Real whose path goes through links.
func (c *Checkpoints) Restore(changes []FileChange, force bool) (RestoreReport, error) {
	var rep RestoreReport
	type span struct {
		FileChange
		// place is what has the content now, or is to get it.
		place string
	}
	var spans []*span
	of := map[string]*span{} // by where the file's name is
	for _, ch := range changes {
		if ch.Real == "" {
			at, err := unlinked(ch.Path)
			if err != nil {
				return rep, err
			}
			ch.Real, ch.Link = at.real, at.link
		}
		if ch.Link == "" {
			ch.Link = ch.Real
		}
		s, ok := of[ch.Link]
		switch {
		case !ok:
			s = &span{FileChange: ch}
			of[ch.Link] = s
			spans = append(spans, s)
		case s.Real != ch.Real:
			return rep, elsewhere(ch.Path)
		}
		s.After, s.place = ch.After, ch.Real
		if ch.After == "" {
			s.place = ch.Link // of a link, the link was deleted
		}
	}
	slices.SortFunc(spans, func(a, b *span) int { return strings.Compare(a.Path, b.Path) })
	// The content is compared and replaced where the tools changed it. The
	// path may lead elsewhere by now.
	current := func(s *span) (string, error) {
		if _, links := fspath.Resolve(s.place); len(links) > 0 {
			return "", elsewhere(s.Path)
		}
		b, err := contentOf(s.place)
		switch {
		case err == nil:
			return contentID(b), nil
		case errors.Is(err, os.ErrNotExist):
			return "", nil
		}
		return "", err
	}
	for _, s := range spans {
		now, err := current(s)
		if err != nil {
			return rep, err
		}
		if now != s.Before && now != s.After {
			rep.Conflicts = append(rep.Conflicts, s.Path)
		}
	}
	if len(rep.Conflicts) > 0 && !force {
		return rep, ErrConflict
	}
	var errs []error
	for _, s := range spans {
		p := s.Path
		now, err := current(s)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if now == s.Before {
			continue // already as it was
		}
		if s.Before == "" {
			if err := remove(s.Link); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
				continue
			}
			rep.Removed = append(rep.Removed, p)
			continue
		}
		b, err := c.get(s.Before)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
			continue
		}
		mode := os.FileMode(0o644)
		if info, err := os.Stat(s.place); err == nil {
			mode = info.Mode().Perm()
		}
		if _, err := writeAtomic(s.place, b, mode); err != nil {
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
