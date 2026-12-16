package keel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Store keeps session logs. Append must be atomic: either every entry of a
// call is stored or none is. One process drives a session at a time; the
// store need not arbitrate between writers.
type Store interface {
	// Load returns the entries of a session in order, or none for a
	// session that does not exist.
	Load(ctx context.Context, session string) ([]Entry, error)
	// Append stores entries at the end of a session, creating it.
	Append(ctx context.Context, session string, entries ...Entry) error
}

// Lister is implemented by stores that can list their sessions.
type Lister interface {
	// List returns the sessions, most recently changed first.
	List(ctx context.Context) ([]SessionInfo, error)
}

// SessionInfo describes a stored session.
type SessionInfo struct {
	ID      string    `json:"id"`
	Updated time.Time `json:"updated"`
	// Title is the beginning of the first user message.
	Title string `json:"title,omitzero"`
}

var sessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidSessionID reports whether id can name a session: 1 to 128 letters,
// digits, dots, underscores and hyphens, starting with a letter or digit.
func ValidSessionID(id string) bool { return sessionID.MatchString(id) }

// MemoryStore keeps sessions in memory, for tests and short-lived agents.
type MemoryStore struct {
	mu       sync.Mutex
	sessions map[string][]Entry
	updated  map[string]time.Time
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{sessions: map[string][]Entry{}, updated: map[string]time.Time{}}
}

// Load returns a copy of the session's entries.
func (m *MemoryStore) Load(_ context.Context, session string) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sessions[session]), nil
}

// Append adds entries to the session.
func (m *MemoryStore) Append(_ context.Context, session string, entries ...Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[session] = append(m.sessions[session], entries...)
	m.updated[session] = time.Now()
	return nil
}

// List returns the sessions, most recently changed first.
func (m *MemoryStore) List(context.Context) ([]SessionInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []SessionInfo
	for id, es := range m.sessions {
		out = append(out, SessionInfo{ID: id, Updated: m.updated[id], Title: title(es)})
	}
	sortInfos(out)
	return out, nil
}

// FileStore keeps each session as a JSON Lines file, <dir>/<session>.jsonl,
// one entry per line. Append writes all its entries with one write call
// and syncs the file. A last line cut short by a crash is ignored on Load
// and removed by the next Append.
type FileStore struct {
	dir string
	mu  sync.Mutex
}

// NewFileStore returns a store in dir, which it creates when needed.
func NewFileStore(dir string) *FileStore { return &FileStore{dir: dir} }

func (f *FileStore) path(session string) (string, error) {
	if !ValidSessionID(session) {
		return "", fmt.Errorf("keel: invalid session ID %q", session)
	}
	return filepath.Join(f.dir, session+".jsonl"), nil
}

// Load reads the session's entries.
func (f *FileStore) Load(_ context.Context, session string) ([]Entry, error) {
	p, err := f.path(session)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, _, err := parseLines(data)
	return entries, err
}

// parseLines decodes complete lines; good is the length of the valid
// prefix, which excludes a torn last line.
func parseLines(data []byte) (entries []Entry, good int, err error) {
	for len(data[good:]) > 0 {
		rest := data[good:]
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			return entries, good, nil // torn last line
		}
		line := bytes.TrimSpace(rest[:i])
		if len(line) > 0 {
			var e Entry
			if err := json.Unmarshal(line, &e); err != nil {
				return nil, good, fmt.Errorf("keel: session line %d: %w", len(entries)+1, err)
			}
			entries = append(entries, e)
		}
		good += i + 1
	}
	return entries, good, nil
}

// Append writes entries to the end of the session's file.
func (f *FileStore) Append(_ context.Context, session string, entries ...Entry) error {
	p, err := f.path(session)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, e := range entries {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	end, err := file.Seek(0, 2)
	if err != nil {
		return err
	}
	if end > 0 {
		// Drop a torn last line before appending.
		last := make([]byte, 1)
		if _, err := file.ReadAt(last, end-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			_, good, _ := parseLines(data)
			if err := file.Truncate(int64(good)); err != nil {
				return err
			}
			end = int64(good)
		}
	}
	if _, err := file.WriteAt(buf.Bytes(), end); err != nil {
		_ = file.Truncate(end)
		return err
	}
	return file.Sync()
}

// List returns the sessions in the directory, most recently changed first.
func (f *FileStore) List(context.Context) ([]SessionInfo, error) {
	des, err := os.ReadDir(f.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SessionInfo
	for _, de := range des {
		id, ok := strings.CutSuffix(de.Name(), ".jsonl")
		if !ok || de.IsDir() || !ValidSessionID(id) {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, SessionInfo{ID: id, Updated: info.ModTime(), Title: firstLineTitle(filepath.Join(f.dir, de.Name()))})
	}
	sortInfos(out)
	return out, nil
}

func firstLineTitle(p string) string {
	file, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer file.Close()
	sc := bufio.NewScanner(file)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for i := 0; i < 50 && sc.Scan(); i++ {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			if t := Title(e); t != "" {
				return t
			}
		}
	}
	return ""
}

func title(es []Entry) string {
	for _, e := range es {
		if t := Title(e); t != "" {
			return t
		}
	}
	return ""
}

// Title returns the title a session gets from entry e, for listings: the
// text of a user message a person wrote, on one line and cut to 80
// characters. Other entries give no title.
func Title(e Entry) string {
	if e.Kind != KindMessage || e.Message == nil || e.Message.Role != User || e.Message.Meta != "" {
		return ""
	}
	t := strings.Join(strings.Fields(e.Message.Text()), " ")
	if r := []rune(t); len(r) > 80 {
		t = string(r[:80]) + "…"
	}
	return t
}

func sortInfos(out []SessionInfo) {
	slices.SortFunc(out, func(a, b SessionInfo) int {
		if c := b.Updated.Compare(a.Updated); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}
