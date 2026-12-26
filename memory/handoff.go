package memory

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/amber"
	"github.com/luminyra/keel"
)

// Handoff says where a piece of work stands, for a session that goes on with
// it. A session has at most one, and writing it again replaces it.
type Handoff struct {
	// ID is what TakeHandoff takes.
	ID string `json:"id,omitzero"`
	// Session wrote it, at Written.
	Session string    `json:"session"`
	Written time.Time `json:"written,omitzero"`
	Goal    string    `json:"goal"`
	Done    []string  `json:"done,omitzero"`
	// Verified are checks that were run, with their results.
	Verified []string `json:"verified,omitzero"`
	Blocked  []string `json:"blocked,omitzero"`
	Next     []string `json:"next"`
	Files    []string `json:"files,omitzero"`
	Notes    string   `json:"notes,omitzero"`
	// TakenBy is the session that goes on with it, or empty.
	TakenBy string `json:"taken_by,omitzero"`
}

// handoffTTL is how long a handoff is offered.
const handoffTTL = 30 * 24 * time.Hour

const (
	handoffText = `Records where the work stands so that a later session or another agent can go on with it. Use it when the user asks for a handoff, or wants to stop before the work is done. Say what is true, not what you hope: list under verified only checks that you ran, with their results. The reader sees nothing of this conversation. Writing again replaces this session's handoff.`
	stringList  = `{"type":"array","items":{"type":"string"}}`

	handoffSchema = `{"type":"object","properties":{` +
		`"goal":{"type":"string","description":"What the user wants, with the constraints that apply"},` +
		`"done":` + stringList + `,"verified":` + stringList + `,"blocked":` + stringList + `,` +
		`"next":{"type":"array","items":{"type":"string"},"minItems":1,"description":"What to do next, in order"},` +
		`"files":{"type":"array","items":{"type":"string"},"description":"Files that matter, each with why"},` +
		`"notes":{"type":"string","description":"Decisions, dead ends, exact names and values"}},` +
		`"required":["goal","next"],"additionalProperties":false}`
	takeText   = `Takes over the work of an open handoff and returns it in full. Then check that the files are as it says before going on. Only one session can take a handoff.`
	takeSchema = `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`
)

type handoffArgs struct {
	Goal     string   `json:"goal"`
	Done     []string `json:"done"`
	Verified []string `json:"verified"`
	Blocked  []string `json:"blocked"`
	Next     []string `json:"next"`
	Files    []string `json:"files"`
	Notes    string   `json:"notes"`
}

type takeArgs struct {
	ID string `json:"id"`
}

func handoffOf(e amber.Entry) (Handoff, bool) {
	h := Handoff{}
	if e.Kind != handoff || json.Unmarshal([]byte(e.Text), &h) != nil {
		return h, false
	}
	h.ID, h.Written = e.Key, e.Updated
	return h, true
}

// Handoffs returns the project's open handoffs, newest first.
func (m *Memory) Handoffs(ctx context.Context) ([]Handoff, error) {
	l, err := m.o.Store.List(ctx, m.project, m.o.Principal, handoff)
	if err != nil {
		return nil, err
	}
	return openHandoffs(l), nil
}

func openHandoffs(l []amber.Entry) []Handoff {
	var out []Handoff
	for _, e := range l {
		if h, ok := handoffOf(e); ok && h.TakenBy == "" {
			out = append(out, h)
		}
	}
	return out
}

// putHandoff stores h as the version after the given one.
func (m *Memory) putHandoff(ctx context.Context, h Handoff, source string, version int64) error {
	text, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if secretText.Match(text) {
		return errSecret
	}
	f := amber.Fact{Key: h.ID, Source: source, Text: string(text), Kind: handoff, Visible: m.o.Readers}
	// To the day, so that the same call run twice says the same.
	f.Expires = m.o.Now().UTC().Truncate(24 * time.Hour).Add(handoffTTL)
	if version == 0 {
		_, err = m.o.Store.Remember(ctx, m.project, f)
	} else {
		_, err = m.o.Store.Correct(ctx, m.project, f, version)
	}
	return err
}

func (m *Memory) writeHandoff(ctx context.Context, call *keel.Call, in handoffArgs) (string, error) {
	if strings.TrimSpace(in.Goal) == "" || len(in.Next) == 0 {
		return "", errors.New("goal and next are required")
	}
	h := Handoff{ID: "handoff-" + call.Session, Session: call.Session, Goal: in.Goal, Done: in.Done, Verified: in.Verified,
		Blocked: in.Blocked, Next: in.Next, Files: in.Files, Notes: in.Notes}
	now, err := m.o.Store.Get(ctx, m.project, h.ID)
	if err != nil && !errors.Is(err, amber.ErrNotFound) {
		return "", err
	}
	if err := m.putHandoff(ctx, h, source(call), now.Version); err != nil {
		return "", err
	}
	return "Wrote " + h.ID + ". The next session in this project is told of it.", nil
}

func (m *Memory) takeHandoff(ctx context.Context, call *keel.Call, in takeArgs) (string, error) {
	e, err := m.o.Store.Get(ctx, m.project, in.ID)
	if err != nil && !errors.Is(err, amber.ErrNotFound) {
		return "", err
	}
	h, ok := handoffOf(e)
	if err != nil || !ok || !slices.Contains(e.Visible, m.o.Principal) || !m.o.Now().Before(e.Expires) {
		return "", fmt.Errorf("there is no handoff %s", in.ID)
	}
	if h.TakenBy != "" && h.TakenBy != call.Session {
		return "", fmt.Errorf("session %s took this handoff already", h.TakenBy)
	}
	if h.TakenBy == "" {
		h.TakenBy = call.Session
		err := m.putHandoff(ctx, h, source(call), e.Version)
		if errors.Is(err, amber.ErrConflict) {
			return "", errors.New("another session took or changed this handoff at the same time")
		}
		if err != nil {
			return "", err
		}
	}
	return h.String(), nil
}

// String returns the handoff as Markdown.
func (h Handoff) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Handoff from session %s\n\n## Goal\n%s\n", h.Session, h.Goal)
	for _, x := range []struct {
		title string
		items []string
	}{{"Done", h.Done}, {"Verified", h.Verified}, {"Blocked", h.Blocked}, {"Next", h.Next}, {"Files", h.Files}} {
		if len(x.items) > 0 {
			b.WriteString("\n## " + x.title + "\n- " + strings.Join(x.items, "\n- ") + "\n")
		}
	}
	if h.Notes != "" {
		b.WriteString("\n## Notes\n" + h.Notes + "\n")
	}
	return b.String()
}
