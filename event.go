package keel

import (
	"encoding/json/jsontext"

	"github.com/luminyra/loom"
	"github.com/luminyra/toll"
)

// EventType names an [Event].
type EventType string

// The events of a session, in the order a run produces them. Every run
// starts with run.started and ends with run.completed.
const (
	EventRunStarted EventType = "run.started"
	// EventUserMessage is a user input the run took in, including inputs
	// queued while it was running.
	EventUserMessage EventType = "user.message"
	// EventInputQueued is an input that arrived during a run and was
	// stored in the queue, in Message. It appears between the events of
	// the run; user.message follows when a run takes it in.
	EventInputQueued EventType = "input.queued"
	EventTurnStarted EventType = "turn.started"
	// EventTextDelta and EventThinkingDelta stream the model's output.
	EventTextDelta     EventType = "text.delta"
	EventThinkingDelta EventType = "thinking.delta"
	// EventMessage is a complete assistant message, stored.
	EventMessage EventType = "message.completed"
	// EventToolStarted is a tool call about to run, after permission.
	EventToolStarted  EventType = "tool.started"
	EventToolProgress EventType = "tool.progress"
	// EventToolCompleted is a tool result, stored. Denied calls produce
	// one too, with IsError set.
	EventToolCompleted EventType = "tool.completed"
	// EventApprovalRequested is a call waiting for [Session.Resolve].
	EventApprovalRequested EventType = "approval.requested"
	EventApprovalResolved  EventType = "approval.resolved"
	EventCompacted         EventType = "compaction.completed"
	EventTurnCompleted     EventType = "turn.completed"
	EventRunCompleted      EventType = "run.completed"
	// EventError reports a problem that does not end the run, such as a
	// failed hook or a store write that will be retried.
	EventError EventType = "error"
)

// Event is something that happened in a session. Events are for user
// interfaces and logs; the session log of [Entry] values is the record.
type Event struct {
	Type    EventType `json:"type"`
	Session string    `json:"session"`
	Run     string    `json:"run,omitzero"`
	Turn    int       `json:"turn,omitzero"`
	// Text is the delta of text.delta, thinking.delta and tool.progress,
	// and the message of error.
	Text    string   `json:"text,omitzero"`
	Message *Message `json:"message,omitzero"`
	// Call is the call of tool.started and approval.requested.
	Call *CallInfo `json:"call,omitzero"`
	// Result is the result of tool.completed.
	Result   *ToolResult `json:"result,omitzero"`
	Approval *Approval   `json:"approval,omitzero"`
	Decision *Decision   `json:"decision,omitzero"`
	// Compaction is the summary of compaction.completed.
	Compaction *Compaction `json:"compaction,omitzero"`
	// Usage is the total usage of the run, on run.completed and
	// turn.completed.
	Usage *loom.Usage `json:"usage,omitzero"`
	// Cost is the cost of the run so far, on turn.completed and
	// run.completed, when the agent has prices.
	Cost    toll.Amount `json:"cost,omitzero"`
	Outcome *Outcome    `json:"outcome,omitzero"`
}

// CallInfo is a tool call in an event.
type CallInfo struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args jsontext.Value `json:"args,omitzero"`
}

// Status is how a run ended.
type Status string

// The run statuses.
const (
	// StatusDone is a model that finished answering.
	StatusDone Status = "done"
	// StatusWaiting is a run stopped at tool calls that wait for
	// [Session.Resolve].
	StatusWaiting Status = "waiting"
	// StatusAborted is a run stopped by [Session.Abort], [Call.EndRun] or a
	// canceled context.
	StatusAborted Status = "aborted"
	// StatusLimit is a run stopped at Agent.MaxTurns.
	StatusLimit Status = "limit"
	// StatusFailed is a run stopped by a model or store error.
	StatusFailed Status = "failed"
)

// Outcome is the result of a run.
type Outcome struct {
	Status Status `json:"status"`
	// Text is the text of the last assistant message.
	Text string `json:"text,omitzero"`
	// Error describes the failure of a failed run, or says why a run was
	// stopped by [Call.EndRun] or a limit.
	Error string `json:"error,omitzero"`
	// Turns counts the model requests of the run.
	Turns int `json:"turns,omitzero"`
	// Usage sums the token usage of the run's requests.
	Usage loom.Usage `json:"usage,omitzero"`
	// Cost is what the run's requests cost, its subagents' included, when
	// the agent has prices.
	Cost toll.Amount `json:"cost,omitzero"`
	// Pending lists the approvals a waiting run waits for.
	Pending []string `json:"pending,omitzero"`
}
