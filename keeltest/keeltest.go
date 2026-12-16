// Package keeltest provides a scripted [keel.Model] for tests of agents,
// tools and hooks: it answers each request with the next scripted reply and
// records the requests it received.
package keeltest

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/luminyra/keel"
	"github.com/luminyra/loom"
)

// Reply is one scripted model response.
type Reply struct {
	// Text is the answer, streamed word by word.
	Text string
	// Thinking is reasoning streamed before the text.
	Thinking string
	// Calls are tool calls after the text. A call without an ID gets one.
	Calls []loom.ToolCall
	// Stop overrides the stop reason; by default it is tool use when there
	// are calls and end otherwise.
	Stop loom.StopReason
	// Usage is reported with the response. Zero reports 100 input and 10
	// output tokens.
	Usage loom.Usage
	// Err fails the request after the text was streamed.
	Err error
	// Wait, when not nil, blocks the response after the text until it is
	// closed or the request is canceled.
	Wait <-chan struct{}
	// Func, when not nil, computes the reply from the request instead.
	Func func(req *loom.Request) Reply
}

// Call returns a tool call with JSON arguments.
func Call(name, args string) loom.ToolCall {
	return loom.ToolCall{Name: name, Args: jsontext.Value(args)}
}

// Model is a scripted model. Its methods are safe for concurrent use.
type Model struct {
	// ModelInfo is returned by Info. New sets the name "test-model" and
	// the dialect "test".
	ModelInfo keel.ModelInfo

	mu       sync.Mutex
	replies  []Reply
	requests []*loom.Request
	calls    int
}

// New returns a model that answers with replies in order.
func New(replies ...Reply) *Model {
	return &Model{ModelInfo: keel.ModelInfo{Name: "test-model", Dialect: "test", Images: true}, replies: replies}
}

// Push appends replies to the script.
func (m *Model) Push(replies ...Reply) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replies = append(m.replies, replies...)
}

// Requests returns the requests received so far.
func (m *Model) Requests() []*loom.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*loom.Request(nil), m.requests...)
}

// Remaining returns the number of replies not used yet.
func (m *Model) Remaining() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.replies)
}

// Info returns ModelInfo.
func (m *Model) Info() keel.ModelInfo { return m.ModelInfo }

// ErrNoReply is returned when the script has run out.
var ErrNoReply = errors.New("keeltest: no reply scripted")

// Stream answers req with the next reply.
func (m *Model) Stream(ctx context.Context, req *loom.Request, emit func(loom.Event) error) (*loom.Response, error) {
	m.mu.Lock()
	m.requests = append(m.requests, req)
	if len(m.replies) == 0 {
		m.mu.Unlock()
		return nil, ErrNoReply
	}
	r := m.replies[0]
	m.replies = m.replies[1:]
	m.calls++
	n := m.calls
	m.mu.Unlock()
	if r.Func != nil {
		r = r.Func(req)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resp := &loom.Response{ID: fmt.Sprintf("resp_%d", n), Model: m.ModelInfo.Name}
	if err := emit(loom.Event{Kind: loom.EventStart, ID: resp.ID, Model: resp.Model}); err != nil {
		return nil, err
	}
	idx := 0
	if r.Thinking != "" {
		_ = emit(loom.Event{Kind: loom.EventPartStart, Index: idx, Part: loom.PartThinking})
		_ = emit(loom.Event{Kind: loom.EventThinking, Index: idx, Text: r.Thinking})
		_ = emit(loom.Event{Kind: loom.EventPartStop, Index: idx})
		resp.Parts = append(resp.Parts, loom.Part{Kind: loom.PartThinking, Text: r.Thinking,
			Signature: loom.Signature{Origin: m.ModelInfo.Dialect, Value: "sig"}})
		idx++
	}
	if r.Text != "" {
		_ = emit(loom.Event{Kind: loom.EventPartStart, Index: idx, Part: loom.PartText})
		words := strings.SplitAfter(r.Text, " ")
		for _, w := range words {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			_ = emit(loom.Event{Kind: loom.EventText, Index: idx, Text: w})
		}
		_ = emit(loom.Event{Kind: loom.EventPartStop, Index: idx})
		resp.Parts = append(resp.Parts, loom.Text(r.Text))
		idx++
	}
	if r.Wait != nil {
		select {
		case <-r.Wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if r.Err != nil {
		return nil, r.Err
	}
	for i, c := range r.Calls {
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d_%d", n, i)
		}
		if len(c.Args) == 0 {
			c.Args = jsontext.Value("{}")
		}
		_ = emit(loom.Event{Kind: loom.EventPartStart, Index: idx, Part: loom.PartToolCall, ID: c.ID, Name: c.Name})
		_ = emit(loom.Event{Kind: loom.EventArgs, Index: idx, Text: string(c.Args)})
		_ = emit(loom.Event{Kind: loom.EventPartStop, Index: idx})
		resp.Parts = append(resp.Parts, loom.Part{Kind: loom.PartToolCall, ToolCall: &c})
		idx++
	}
	resp.Stop = r.Stop
	if resp.Stop == 0 {
		resp.Stop = loom.StopEnd
		if len(r.Calls) > 0 {
			resp.Stop = loom.StopToolUse
		}
	}
	resp.Usage = r.Usage
	if resp.Usage.IsZero() {
		resp.Usage = loom.Usage{Input: 100, Output: 10}
	}
	_ = emit(loom.Event{Kind: loom.EventUsage, Usage: resp.Usage})
	_ = emit(loom.Event{Kind: loom.EventStop, Stop: resp.Stop})
	return resp, nil
}
