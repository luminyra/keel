package keel

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"github.com/luminyra/loom"
	"github.com/luminyra/toll"
)

// Role is the author of a [Message].
type Role string

// The roles of a conversation. Tool results are entries of their own, see
// [ToolResult]; the runtime groups them into user messages for the model.
const (
	User      Role = "user"
	Assistant Role = "assistant"
)

// Message is a user input or a model response as the session stores it.
// Its parts are loom parts, so a session can switch between providers.
type Message struct {
	Role  Role        `json:"role"`
	Parts []loom.Part `json:"-"`
	// Model and Dialect name the model and API that produced an assistant
	// message. When the session later talks to another one, its thinking
	// is left out of the context.
	Model   string `json:"model,omitzero"`
	Dialect string `json:"dialect,omitzero"`
	// Usage is the token count of the request that produced an assistant
	// message.
	Usage loom.Usage `json:"usage,omitzero"`
	// Cost is the price of that request, when the agent has prices.
	Cost toll.Amount `json:"cost,omitzero"`
	// Stop says why the model stopped, such as "end" or "tool use";
	// "aborted" when the run was aborted while the model was answering.
	Stop string `json:"stop,omitzero"`
	// RequestID is the caller's idempotency key of a user input.
	RequestID string `json:"request_id,omitzero"`
	// Meta marks a user message the runtime wrote, such as a compaction
	// summary or a stop-hook continuation, rather than a person.
	Meta string `json:"meta,omitzero"`
	// Context is text the model reads after a user message that the person
	// did not write, such as recalled memories. [Message.Text] and
	// compaction summaries leave it out.
	Context string `json:"context,omitzero"`
	// Queued is the ID of the [KindQueued] entry a user message was taken
	// from, when it arrived during a run.
	Queued string `json:"queued,omitzero"`
}

// Text returns the concatenated text parts of m.
func (m *Message) Text() string {
	if m == nil {
		return ""
	}
	var s strings.Builder
	for _, p := range m.Parts {
		if p.Kind == loom.PartText {
			s.WriteString(p.Text)
		}
	}
	return s.String()
}

// ToolCalls returns the tool calls of an assistant message, in order.
func (m *Message) ToolCalls() []loom.ToolCall {
	if m == nil {
		return nil
	}
	var calls []loom.ToolCall
	for _, p := range m.Parts {
		if p.Kind == loom.PartToolCall && p.ToolCall != nil {
			calls = append(calls, *p.ToolCall)
		}
	}
	return calls
}

// MarshalJSON writes the message with its parts in keel's session format.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	parts := make([]wirePart, len(m.Parts))
	for i, p := range m.Parts {
		parts[i] = toWire(p)
	}
	return json.Marshal(struct {
		plain
		Parts []wirePart `json:"parts"`
	}{plain(m), parts})
}

// UnmarshalJSON reads a message written by [Message.MarshalJSON].
func (m *Message) UnmarshalJSON(b []byte) error {
	type plain Message
	var v struct {
		plain
		Parts []wirePart `json:"parts"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*m = Message(v.plain)
	m.Parts = make([]loom.Part, len(v.Parts))
	for i, w := range v.Parts {
		p, err := fromWire(w)
		if err != nil {
			return err
		}
		m.Parts[i] = p
	}
	return nil
}

// wirePart is the JSON form of a loom part: a readable type name and only
// the members that kind uses.
type wirePart struct {
	Type      string         `json:"type"`
	Text      string         `json:"text,omitzero"`
	Signature string         `json:"signature,omitzero"`
	Media     *loom.Media    `json:"media,omitzero"`
	ID        string         `json:"id,omitzero"`
	Name      string         `json:"name,omitzero"`
	Args      jsontext.Value `json:"args,omitzero"`
	CallID    string         `json:"call_id,omitzero"`
	Content   []wirePart     `json:"content,omitzero"`
	IsError   bool           `json:"is_error,omitzero"`
}

var kindByName = map[string]loom.PartKind{
	"text": loom.PartText, "image": loom.PartImage, "file": loom.PartFile,
	"tool_call": loom.PartToolCall, "tool_result": loom.PartToolResult,
	"thinking": loom.PartThinking, "redacted_thinking": loom.PartRedactedThinking,
}

var nameByKind = map[loom.PartKind]string{
	loom.PartText: "text", loom.PartImage: "image", loom.PartFile: "file",
	loom.PartToolCall: "tool_call", loom.PartToolResult: "tool_result",
	loom.PartThinking: "thinking", loom.PartRedactedThinking: "redacted_thinking",
}

func toWire(p loom.Part) wirePart {
	w := wirePart{Type: nameByKind[p.Kind], Text: p.Text, Media: p.Media}
	if !p.Signature.IsZero() {
		w.Signature = p.Signature.Wrap("")
	}
	if c := p.ToolCall; c != nil {
		w.ID, w.Name, w.Args = c.ID, c.Name, c.Args
	}
	if r := p.ToolResult; r != nil {
		w.CallID, w.Name, w.IsError = r.CallID, r.Name, r.IsError
		for _, c := range r.Content {
			w.Content = append(w.Content, toWire(c))
		}
	}
	return w
}

func fromWire(w wirePart) (loom.Part, error) {
	kind, ok := kindByName[w.Type]
	if !ok {
		return loom.Part{}, fmt.Errorf("keel: unknown part type %q", w.Type)
	}
	p := loom.Part{Kind: kind, Text: w.Text, Media: w.Media}
	if w.Signature != "" {
		p.Signature = loom.ParseSignature("", w.Signature)
	}
	switch kind {
	case loom.PartToolCall:
		p.ToolCall = &loom.ToolCall{ID: w.ID, Name: w.Name, Args: w.Args}
	case loom.PartToolResult:
		r := &loom.ToolResult{CallID: w.CallID, Name: w.Name, IsError: w.IsError}
		for _, c := range w.Content {
			cp, err := fromWire(c)
			if err != nil {
				return loom.Part{}, err
			}
			r.Content = append(r.Content, cp)
		}
		p.ToolResult = r
	}
	return p, nil
}

// EntryKind is the kind of an [Entry].
type EntryKind string

// The entry kinds of a session log.
const (
	// KindMessage is a user input or an assistant response, in Message.
	KindMessage EntryKind = "message"
	// KindToolStart records that a tool call is about to run, in Tool. A
	// start without a result after a crash means the outcome is unknown.
	KindToolStart EntryKind = "tool_start"
	// KindToolResult is the result of one tool call, in Result.
	KindToolResult EntryKind = "tool_result"
	// KindApproval is a tool call waiting for a person, in Approval.
	KindApproval EntryKind = "approval"
	// KindDecision answers an approval, in Decision.
	KindDecision EntryKind = "decision"
	// KindRun marks the start or the end of a run, in Run.
	KindRun EntryKind = "run"
	// KindCompaction replaces the context before it with a summary, in
	// Compaction.
	KindCompaction EntryKind = "compaction"
	// KindModel records a model switch, in Model.
	KindModel EntryKind = "model"
	// KindRule records a permission rule granted for the rest of the
	// session ("always allow"), in Rule.
	KindRule EntryKind = "rule"
	// KindCustom is the embedding application's own record, in Custom. The
	// model never sees it.
	KindCustom EntryKind = "custom"
	// KindQueued is an input that arrived during a run and waits to be
	// taken in, in Queued. The user message that takes it in names it in
	// [Message.Queued].
	KindQueued EntryKind = "queued"
	// KindDropped discards queued inputs that were never taken in; Dropped
	// lists the IDs of their entries.
	KindDropped EntryKind = "dropped"
)

// Entry is one immutable record of a session log. A session is the
// sequence of its entries; every change is appended, nothing is rewritten.
type Entry struct {
	ID         string        `json:"id"`
	Time       time.Time     `json:"time"`
	Kind       EntryKind     `json:"kind"`
	Run        *RunMark      `json:"run,omitzero"`
	Message    *Message      `json:"message,omitzero"`
	Tool       *ToolMark     `json:"tool,omitzero"`
	Result     *ToolResult   `json:"result,omitzero"`
	Approval   *Approval     `json:"approval,omitzero"`
	Decision   *Decision     `json:"decision,omitzero"`
	Compaction *Compaction   `json:"compaction,omitzero"`
	Model      string        `json:"model,omitzero"`
	Rule       string        `json:"rule,omitzero"`
	Custom     *CustomRecord `json:"custom,omitzero"`
	Queued     *Queued       `json:"queued,omitzero"`
	Dropped    []string      `json:"dropped,omitzero"`
}

// Queued is an input waiting in a session's queue.
type Queued struct {
	Message  *Message `json:"message"`
	FollowUp bool     `json:"follow_up,omitzero"`
}

// RunMark is the start or the end of a run.
type RunMark struct {
	ID string `json:"id"`
	// End is false at the start and true at the end of the run.
	End     bool     `json:"end,omitzero"`
	Outcome *Outcome `json:"outcome,omitzero"`
}

// ToolMark names a tool call that started.
type ToolMark struct {
	CallID string `json:"call_id"`
	Name   string `json:"name"`
}

// ToolResult is the result of one tool call as the session stores it.
type ToolResult struct {
	CallID  string      `json:"call_id"`
	Name    string      `json:"name"`
	Content []loom.Part `json:"-"`
	IsError bool        `json:"is_error,omitzero"`
	// Details is the tool's structured result for user interfaces. The
	// model never sees it.
	Details jsontext.Value `json:"details,omitzero"`
	// Unknown marks a call that started but whose outcome was lost, such
	// as in a crash.
	Unknown bool `json:"unknown,omitzero"`
}

// MarshalJSON writes the result with its content in keel's part format.
func (r ToolResult) MarshalJSON() ([]byte, error) {
	type plain ToolResult
	content := make([]wirePart, len(r.Content))
	for i, p := range r.Content {
		content[i] = toWire(p)
	}
	return json.Marshal(struct {
		plain
		Content []wirePart `json:"content"`
	}{plain(r), content})
}

// UnmarshalJSON reads a result written by [ToolResult.MarshalJSON].
func (r *ToolResult) UnmarshalJSON(b []byte) error {
	type plain ToolResult
	var v struct {
		plain
		Content []wirePart `json:"content"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*r = ToolResult(v.plain)
	r.Content = nil
	for _, w := range v.Content {
		p, err := fromWire(w)
		if err != nil {
			return err
		}
		r.Content = append(r.Content, p)
	}
	return nil
}

// Text returns the concatenated text content of r.
func (r *ToolResult) Text() string {
	var s strings.Builder
	for _, p := range r.Content {
		if p.Kind == loom.PartText {
			s.WriteString(p.Text)
		}
	}
	return s.String()
}

// Compaction is a summary that stands for the entries before Keep.
type Compaction struct {
	Summary string `json:"summary"`
	// Keep is the ID of the first entry still sent to the model as is.
	// Empty keeps nothing but the summary.
	Keep string `json:"keep,omitzero"`
	// Tokens is the estimated context size before compaction.
	Tokens int64 `json:"tokens,omitzero"`
	// Usage and Cost are those of the request that wrote the summary.
	Usage loom.Usage  `json:"usage,omitzero"`
	Cost  toll.Amount `json:"cost,omitzero"`
}

// CustomRecord is an application record stored with the session.
type CustomRecord struct {
	Type string         `json:"type"`
	Data jsontext.Value `json:"data,omitzero"`
}
