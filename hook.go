package keel

import (
	"context"
	"encoding/json/jsontext"

	"github.com/luminyra/loom"
)

// Hooks are callbacks at fixed points of a run. Each field holds any number
// of functions, called in order. Hooks run in the agent's process and cost
// the model no context unless they add some.
type Hooks struct {
	// Prompt sees each user input before it is stored. It may change the
	// input or return an error to reject it.
	Prompt []func(ctx context.Context, s *Session, in *Input) error
	// BeforeTool sees each tool call before the permission policy. It can
	// deny the call, demand approval, allow it (deny rules still apply),
	// replace its arguments or end the run with [Call.EndRun].
	BeforeTool []func(ctx context.Context, call *Call) ToolVerdict
	// AfterTool sees each result before the model does and may change it, or
	// end the run with [Call.EndRun].
	AfterTool []func(ctx context.Context, call *Call, res *Result)
	// BeforeRequest sees each model request before it is sent, for example
	// to add cache breakpoints or provider options.
	BeforeRequest []func(ctx context.Context, s *Session, req *loom.Request)
	// Stop runs when the model has finished and nothing is queued. A
	// non-empty return value is sent to the model as a user message and
	// the run goes on, for example "the tests still fail".
	Stop []func(ctx context.Context, s *Session, last *Message) string
	// Compact runs before the session is compacted; it may archive the
	// entries or return extra instructions for the summary.
	Compact []func(ctx context.Context, s *Session) string
}

// ToolVerdict is a BeforeTool hook's answer. The zero value has no opinion.
type ToolVerdict struct {
	// Effect is Allow, Ask or Deny; empty passes the call on.
	Effect Effect
	// Reason is shown to the model with a denial and to the approver.
	Reason string
	// Args, when not nil, replaces the call's arguments.
	Args jsontext.Value
}
