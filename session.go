package keel

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/luminyra/loom"
	"github.com/luminyra/toll"
)

// Session is one conversation of an agent, backed by its log in the store.
// A session runs one run at a time; input that arrives during a run is
// queued and taken in between turns. Methods are safe for concurrent use.
type Session struct {
	agent *Agent
	id    string
	store Store
	state *State
	tools map[string]Tool

	// commitMu orders writes to the store and the in-memory log, so that
	// both see entries in the same order. It is taken before mu.
	commitMu sync.Mutex

	mu      sync.Mutex
	entries []Entry
	model   Model
	rules   []Rule
	run     *Run
	queue   []queued
	subs    map[int]func(Event)
	nextSub int
}

// Input is a user message for a session.
type Input struct {
	// Text is the message.
	Text string
	// Parts are further content, such as images, after the text.
	Parts []loom.Part
	// RequestID makes submission idempotent: a second input with the same
	// ID returns the run of the first instead of being sent again.
	RequestID string
	// FollowUp, for an input that arrives during a run, waits until the
	// model has finished instead of being taken in at the next turn.
	FollowUp bool
	// Context is text for the model to read after the message that the
	// person did not write; see [Message.Context]. Prompt hooks add to it.
	Context string
	// Meta marks an input written by software rather than a person; see
	// [Message.Meta].
	Meta string
}

// queued is an input in a session's queue: its message and the ID of the
// KindQueued entry that stores it.
type queued struct {
	id       string
	msg      *Message
	followUp bool
}

// queueOf replays the queue from a session log: queued inputs that no user
// message took in and no KindDropped entry discarded.
func queueOf(entries []Entry) []queued {
	var q []queued
	gone := map[string]bool{}
	for _, e := range entries {
		switch {
		case e.Kind == KindQueued && e.Queued != nil && e.Queued.Message != nil:
			q = append(q, queued{id: e.ID, msg: e.Queued.Message, followUp: e.Queued.FollowUp})
		case e.Kind == KindMessage && e.Message != nil && e.Message.Queued != "":
			gone[e.Message.Queued] = true
		case e.Kind == KindDropped:
			for _, id := range e.Dropped {
				gone[id] = true
			}
		}
	}
	return slices.DeleteFunc(q, func(x queued) bool { return gone[x.id] })
}

func (in Input) message() *Message {
	m := &Message{Role: User, RequestID: in.RequestID, Meta: in.Meta, Context: in.Context}
	if in.Text != "" {
		m.Parts = append(m.Parts, loom.Text(in.Text))
	}
	m.Parts = append(m.Parts, in.Parts...)
	return m
}

// Run is one run of a session: from an input until the model has answered,
// or the run waits, is aborted, or fails.
type Run struct {
	ID      string
	cost    atomic.Int64           // toll.Amount spent so far
	ended   atomic.Pointer[string] // the reason given to Call.EndRun
	done    chan struct{}
	outcome Outcome
	ctx     context.Context
	cancel  context.CancelFunc
}

// Done is closed when the run has ended.
func (r *Run) Done() <-chan struct{} { return r.done }

// Wait waits for the run to end and returns its outcome. Canceling ctx
// stops the wait, not the run.
func (r *Run) Wait(ctx context.Context) (Outcome, error) {
	select {
	case <-r.done:
		return r.outcome, nil
	case <-ctx.Done():
		return Outcome{}, ctx.Err()
	}
}

func endedRun(id string, o Outcome) *Run {
	r := &Run{ID: id, done: make(chan struct{}), outcome: o}
	close(r.done)
	return r
}

// ID returns the session's ID.
func (s *Session) ID() string { return s.id }

// Agent returns the agent the session runs with.
func (s *Session) Agent() *Agent { return s.agent }

// Model returns the model the session uses now.
func (s *Session) Model() Model {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model
}

// Entries returns a copy of the session log.
func (s *Session) Entries() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.entries)
}

// Busy reports whether a run is in progress.
func (s *Session) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run != nil
}

// Subscribe calls fn with every event of the session until the returned
// function is called. fn runs on the goroutine that produced the event and
// must not block for long or call back into the session's blocking
// methods.
func (s *Session) Subscribe(fn func(Event)) (cancel func()) {
	s.mu.Lock()
	id := s.nextSub
	s.nextSub++
	s.subs[id] = fn
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.subs, id)
		s.mu.Unlock()
	}
}

func (s *Session) emit(e Event) { s.deliver(e, func(send func()) { send() }) }

// deliver passes the call of each subscriber to do.
func (s *Session) deliver(e Event, do func(send func())) {
	e.Session = s.id
	s.mu.Lock()
	subs := make([]func(Event), 0, len(s.subs))
	for _, f := range s.subs {
		subs = append(subs, f)
	}
	s.mu.Unlock()
	for _, f := range subs {
		do(func() { f(e) })
	}
}

// commit appends entries to the store and the in-memory log, one commit at
// a time, since the loop, Submit, Abort and parallel tools all commit.
// Writes are not canceled with the run, so that an abort is recorded.
func (s *Session) commit(ctx context.Context, entries ...Entry) error {
	now := time.Now().UTC()
	for i := range entries {
		if entries[i].ID == "" {
			entries[i].ID = newID()
		}
		if entries[i].Time.IsZero() {
			entries[i].Time = now
		}
	}
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	if err := s.store.Append(context.WithoutCancel(ctx), s.id, entries...); err != nil {
		return fmt.Errorf("keel: store session %s: %w", s.id, err)
	}
	s.mu.Lock()
	s.entries = append(s.entries, entries...)
	s.mu.Unlock()
	return nil
}

// Submit sends a user input. When the session is idle it stores the input,
// starts a run and returns it. During a run the input is stored in the
// queue, to be taken in between turns, and the current run is returned.
// Either way the input is in the store when Submit returns. If the session
// waits for approvals, they are denied first, since the user moved on.
func (s *Session) Submit(ctx context.Context, in Input) (*Run, error) {
	for _, h := range s.agent.Hooks.Prompt {
		if err := h(ctx, s, &in); err != nil {
			return nil, err
		}
	}
	if in.Text == "" && len(in.Parts) == 0 {
		return nil, errors.New("keel: empty input")
	}
	msg := in.message()
	s.mu.Lock()
	if in.RequestID != "" {
		if r := s.findRequestLocked(in.RequestID); r != nil {
			s.mu.Unlock()
			return r, nil
		}
		if slices.ContainsFunc(s.queue, func(q queued) bool { return q.msg.RequestID == in.RequestID }) {
			r := s.run
			s.mu.Unlock()
			if r != nil {
				return r, nil
			}
			return s.takeQueue(ctx)
		}
	}
	if s.run != nil {
		s.mu.Unlock()
		return s.enqueue(ctx, msg, in.FollowUp)
	}
	pending := s.pendingLocked()
	open := openRun(s.entries)
	calls, _ := s.unfinishedLocked()
	r := s.startLocked(ctx, open)
	var entries []Entry
	if open == "" {
		entries = append(entries, Entry{Kind: KindRun, Run: &RunMark{ID: r.ID}})
	}
	for _, a := range pending {
		entries = append(entries, Entry{Kind: KindDecision, Decision: &Decision{ID: a.ID, Allow: false,
			Reason: "The user sent a new message instead of approving this call."}})
	}
	if len(calls) > 0 {
		// The calls get their results first; the input waits in the
		// queue until then.
		e := Entry{ID: newID(), Kind: KindQueued, Queued: &Queued{Message: msg}}
		entries = append(entries, e)
		s.queue = append(s.queue, queued{id: e.ID, msg: msg})
		msg = nil
	} else {
		entries = append(entries, Entry{Kind: KindMessage, Message: msg})
	}
	s.mu.Unlock()
	if err := s.commit(ctx, entries...); err != nil {
		s.mu.Lock()
		s.queue = queueOf(s.entries)
		s.run = nil
		s.mu.Unlock()
		r.cancel()
		r.outcome = failed(err)
		close(r.done)
		return nil, err
	}
	go s.loop(r, msg)
	return r, nil
}

// enqueue stores an input that arrived during a run in the queue. If the
// run ended meanwhile, the input starts the next one.
func (s *Session) enqueue(ctx context.Context, msg *Message, followUp bool) (*Run, error) {
	e := Entry{ID: newID(), Kind: KindQueued, Queued: &Queued{Message: msg, FollowUp: followUp}}
	if err := s.commit(ctx, e); err != nil {
		return nil, err
	}
	s.mu.Lock()
	// A run that failed meanwhile may have rebuilt the queue from the log.
	same := func(q queued) bool { return q.id == e.ID }
	if !slices.ContainsFunc(s.queue, same) && slices.ContainsFunc(queueOf(s.entries), same) {
		s.queue = append(s.queue, queued{id: e.ID, msg: msg, followUp: followUp})
	}
	r := s.run
	s.mu.Unlock()
	s.emit(Event{Type: EventInputQueued, Message: msg})
	if r != nil {
		return r, nil
	}
	return s.takeQueue(ctx)
}

// takeQueue starts a run for queued input while the session is idle. A
// session that waits for approvals keeps the input queued until they are
// decided, or until the next Submit denies them.
func (s *Session) takeQueue(ctx context.Context) (*Run, error) {
	r, err := s.Resume(ctx)
	switch {
	case errors.Is(err, ErrBusy):
		s.mu.Lock()
		r = s.run
		s.mu.Unlock()
		if r != nil {
			return r, nil
		}
		return s.takeQueue(ctx)
	case err != nil:
		return nil, err
	case r == nil:
		return endedRun("", Outcome{Status: StatusWaiting, Pending: approvalIDs(s.Pending())}), nil
	}
	return r, nil
}

// Cost returns what the session's requests have cost so far, summed from
// its log; subagents' sessions count on their own.
func (s *Session) Cost() toll.Amount {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total toll.Amount
	for _, e := range s.entries {
		switch {
		case e.Kind == KindMessage && e.Message != nil:
			total += e.Message.Cost
		case e.Kind == KindCompaction && e.Compaction != nil:
			total += e.Compaction.Cost
		}
	}
	return total
}

// addRunCost charges cost to the current run, as subagents do.
func (s *Session) addRunCost(cost toll.Amount) {
	s.mu.Lock()
	r := s.run
	s.mu.Unlock()
	if r != nil {
		r.cost.Add(int64(cost))
	}
}

// remainingCost returns what the current run may still spend, or zero
// when it has no limit.
func (s *Session) remainingCost() toll.Amount {
	limit := s.agent.MaxCost
	if limit <= 0 {
		return 0
	}
	s.mu.Lock()
	r := s.run
	s.mu.Unlock()
	if r == nil {
		return limit
	}
	return max(toll.Nano, limit-toll.Amount(r.cost.Load()))
}

// Queue returns the inputs waiting to be taken in, oldest first.
func (s *Session) Queue() []Queued {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Queued, len(s.queue))
	for i, q := range s.queue {
		out[i] = Queued{Message: q.msg, FollowUp: q.followUp}
	}
	return out
}

// findRequestLocked returns the run that took the input with the given
// request ID, or nil.
func (s *Session) findRequestLocked(id string) *Run {
	for i, e := range s.entries {
		if e.Kind != KindMessage || e.Message == nil || e.Message.RequestID != id {
			continue
		}
		for _, f := range s.entries[i+1:] {
			if f.Kind == KindRun && f.Run != nil && f.Run.End && f.Run.Outcome != nil {
				return endedRun(f.Run.ID, *f.Run.Outcome)
			}
		}
		if s.run != nil {
			return s.run
		}
		return endedRun("", Outcome{Status: StatusAborted, Error: "interrupted"})
	}
	return nil
}

func (s *Session) startLocked(ctx context.Context, resumeID string) *Run {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	id := resumeID
	if id == "" {
		id = "run_" + newID()
	}
	r := &Run{ID: id, done: make(chan struct{}), ctx: runCtx, cancel: cancel}
	s.run = r
	return r
}

// Resume continues a run that a crash or a restart cut short, or a waiting
// run whose approvals are all decided, and takes in input left in the
// queue. It returns nil when there is nothing to continue.
func (s *Session) Resume(ctx context.Context) (*Run, error) {
	s.mu.Lock()
	if s.run != nil {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	open := openRun(s.entries)
	calls, _ := s.unfinishedLocked()
	waiting := len(s.pendingLocked()) > 0
	unanswered := s.lastMessageLocked() != nil && s.lastMessageLocked().Role == User
	if waiting || (open == "" && len(calls) == 0 && !unanswered && len(s.queue) == 0) {
		s.mu.Unlock()
		return nil, nil
	}
	r := s.startLocked(ctx, open)
	s.mu.Unlock()
	go s.loop(r, nil)
	return r, nil
}

// Abort stops the current run. The model's partial answer is kept; tool
// calls that did not finish are reported to the model as aborted. Queued
// input is dropped, and a KindDropped entry records that.
func (s *Session) Abort() {
	s.mu.Lock()
	r := s.run
	dropped := make([]string, len(s.queue))
	for i, q := range s.queue {
		dropped[i] = q.id
	}
	s.queue = nil
	s.mu.Unlock()
	if r != nil {
		r.cancel()
	}
	if len(dropped) > 0 {
		if err := s.commit(context.Background(), Entry{Kind: KindDropped, Dropped: dropped}); err != nil {
			s.agent.logger().Error("keel: record dropped input", "session", s.id, "err", err)
		}
	}
}

// Pending returns the approvals the session waits for.
func (s *Session) Pending() []Approval {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingLocked()
}

func (s *Session) pendingLocked() []Approval {
	decided := map[string]bool{}
	var out []Approval
	for _, e := range s.entries {
		switch {
		case e.Kind == KindApproval && e.Approval != nil:
			out = append(out, *e.Approval)
		case e.Kind == KindDecision && e.Decision != nil:
			decided[e.Decision.ID] = true
		}
	}
	return slices.DeleteFunc(out, func(a Approval) bool { return decided[a.ID] })
}

// Resolve answers a pending approval. When it was the last one the run
// waited for, the run continues and is returned; otherwise the returned run
// is nil.
func (s *Session) Resolve(ctx context.Context, d Decision) (*Run, error) {
	s.mu.Lock()
	if s.run != nil {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	pending := s.pendingLocked()
	i := slices.IndexFunc(pending, func(a Approval) bool { return a.ID == d.ID })
	if i < 0 {
		s.mu.Unlock()
		return nil, ErrNotPending
	}
	a := pending[i]
	s.mu.Unlock()
	entries := []Entry{{Kind: KindDecision, Decision: &d}}
	if d.Allow && d.Always && a.Suggest != "" {
		entries = append(entries, Entry{Kind: KindRule, Rule: a.Suggest})
	}
	if err := s.commit(ctx, entries...); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if d.Allow && d.Always && a.Suggest != "" {
		if r, err := ParseRule(Allow, a.Suggest); err == nil {
			s.rules = append(s.rules, r)
		}
	}
	s.mu.Unlock()
	s.emit(Event{Type: EventApprovalResolved, Approval: &a, Decision: &d})
	if len(pending) > 1 {
		return nil, nil
	}
	return s.Resume(ctx)
}

// SetModel switches the session to another model from the next request on.
func (s *Session) SetModel(ctx context.Context, m Model) error {
	if s.Busy() {
		return ErrBusy
	}
	if err := s.commit(ctx, Entry{Kind: KindModel, Model: m.Info().Name}); err != nil {
		return err
	}
	s.mu.Lock()
	s.model = m
	s.mu.Unlock()
	return nil
}

// Append stores an application record in the session. The model never
// sees it.
func (s *Session) Append(ctx context.Context, typ string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return s.commit(ctx, Entry{Kind: KindCustom, Custom: &CustomRecord{Type: typ, Data: b}})
}

func (s *Session) lastMessageLocked() *Message {
	for _, e := range slices.Backward(s.entries) {
		if e.Kind == KindMessage {
			return e.Message
		}
	}
	return nil
}

// unfinishedLocked returns the calls of the last assistant message that
// have no result, and that message.
func (s *Session) unfinishedLocked() ([]loom.ToolCall, *Message) {
	var last *Message
	idx := -1
	for i, e := range slices.Backward(s.entries) {
		if e.Kind == KindMessage {
			last, idx = e.Message, i
			break
		}
	}
	if last == nil || last.Role != Assistant {
		return nil, nil
	}
	done := map[string]bool{}
	for _, e := range s.entries[idx+1:] {
		if e.Kind == KindToolResult && e.Result != nil {
			done[e.Result.CallID] = true
		}
	}
	var calls []loom.ToolCall
	for _, c := range last.ToolCalls() {
		if !done[c.ID] {
			calls = append(calls, c)
		}
	}
	return calls, last
}

// runState accumulates a run's outcome.
type runState struct {
	run   *Run
	ctx   context.Context
	turn  int
	usage loom.Usage
	text  string
}

func addUsage(a *loom.Usage, b loom.Usage) {
	a.Input += b.Input
	a.CacheRead += b.CacheRead
	a.CacheWrite5m += b.CacheWrite5m
	a.CacheWrite1h += b.CacheWrite1h
	a.Output += b.Output
	a.Reasoning += b.Reasoning
}

// loop drives run r to its end. input is the message Submit stored to start
// it, if any.
func (s *Session) loop(r *Run, input *Message) {
	ctx := r.ctx
	defer r.cancel()
	rs := &runState{run: r, ctx: ctx}
	var out Outcome
	if err := s.protect(r.ID, func() { out = s.drive(rs, input) }); err != nil {
		out = failed(err)
		_ = s.protect(r.ID, func() { s.abandon(rs) })
	}
	out.Turns, out.Usage, out.Cost = rs.turn, rs.usage, toll.Amount(r.cost.Load())
	if out.Text == "" {
		out.Text = rs.text
	}
	_ = s.protect(r.ID, func() {
		if err := s.commit(ctx, Entry{Kind: KindRun, Run: &RunMark{ID: r.ID, End: true, Outcome: &out}}); err != nil {
			s.agent.logger().Error("keel: record run end", "session", s.id, "run", r.ID, "err", err)
		}
	})
	s.mu.Lock()
	r.outcome = out
	s.run = nil
	var next []queued
	if out.Status == StatusDone || out.Status == StatusLimit {
		next, s.queue = s.queue, nil
	}
	s.mu.Unlock()
	s.deliver(Event{Type: EventRunCompleted, Run: r.ID, Outcome: &out, Usage: &out.Usage, Cost: out.Cost}, func(send func()) {
		_ = s.protect(r.ID, send) // one subscriber must not cost the others the end
	})
	close(r.done)
	// Input queued after the last chance to take it in starts a new run.
	if len(next) > 0 {
		s.mu.Lock()
		if s.run == nil {
			nr := s.startLocked(ctx, "")
			s.queue = next
			s.mu.Unlock()
			go s.loop(nr, nil)
		} else {
			s.queue = append(s.queue, next...)
			s.mu.Unlock()
		}
	}
}

// protect calls fn and turns a panic, such as one of a model, hook, store or
// subscriber, into an error. A run has a goroutine of its own, where a panic
// would end the program and with it all other sessions.
func (s *Session) protect(run string, fn func()) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("keel: the run panicked: %v", v)
			s.agent.logger().Error("keel: run panicked", "session", s.id, "run", run, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
		}
	}()
	fn()
	return nil
}

// abandon settles what a panic left open, so that the next run neither
// repeats a call nor meets the same panic at once.
func (s *Session) abandon(rs *runState) {
	s.mu.Lock()
	s.queue = queueOf(s.entries) // some may have been taken but not stored
	calls, _ := s.unfinishedLocked()
	pending := s.pendingLocked()
	started := map[string]bool{}
	for _, e := range s.entries {
		if e.Kind == KindToolStart && e.Tool != nil {
			started[e.Tool.CallID] = true
		}
	}
	s.mu.Unlock()
	const reason = "The run failed before this call finished."
	var entries []Entry
	for _, a := range pending {
		entries = append(entries, Entry{Kind: KindDecision, Decision: &Decision{ID: a.ID, Reason: reason}})
	}
	for _, tc := range calls {
		res := errResult(tc, reason)
		if started[tc.ID] {
			res = unknownResult(tc)
		}
		entries = append(entries, Entry{Kind: KindToolResult, Result: res})
	}
	if len(entries) == 0 {
		return
	}
	if err := s.commit(rs.ctx, entries...); err != nil {
		s.agent.logger().Error("keel: settle a failed run", "session", s.id, "run", rs.run.ID, "err", err)
	}
}

func failed(err error) Outcome { return Outcome{Status: StatusFailed, Error: err.Error()} }

// drive runs turns until the run ends.
func (s *Session) drive(rs *runState, input *Message) Outcome {
	ctx := rs.ctx
	s.mu.Lock()
	resumed := openRun(s.entries) == rs.run.ID
	s.mu.Unlock()
	if !resumed {
		if err := s.commit(ctx, Entry{Kind: KindRun, Run: &RunMark{ID: rs.run.ID}}); err != nil {
			return failed(err)
		}
	}
	s.emit(Event{Type: EventRunStarted, Run: rs.run.ID})
	if input != nil {
		s.emit(Event{Type: EventUserMessage, Run: rs.run.ID, Message: input})
	}
	overflowRetried := false
	for {
		// Finish the tool calls of the last response.
		s.mu.Lock()
		calls, last := s.unfinishedLocked()
		s.mu.Unlock()
		if len(calls) > 0 {
			status, err := s.execute(rs, last, calls)
			if err != nil {
				return failed(err)
			}
			if status != "" {
				out := Outcome{Status: status, Pending: approvalIDs(s.Pending())}
				if reason := rs.run.ended.Load(); reason != nil {
					out.Error = *reason
				}
				return out
			}
		}
		if ctx.Err() != nil {
			return Outcome{Status: StatusAborted}
		}
		// Take in queued input: steering always, follow-ups once the
		// model has finished.
		s.mu.Lock()
		finished := s.lastMessageLocked() != nil && s.lastMessageLocked().Role == Assistant && len(calls) == 0
		if s.agent.MaxTurns > 0 && rs.turn >= s.agent.MaxTurns && (len(s.queue) > 0 || !finished) {
			// Out of turns; queued input waits for the next run.
			s.mu.Unlock()
			return Outcome{Status: StatusLimit}
		}
		var take []*Message
		keep := s.queue[:0]
		for _, q := range s.queue {
			if !q.followUp || finished {
				m := *q.msg
				m.Queued = q.id
				take = append(take, &m)
			} else {
				keep = append(keep, q)
			}
		}
		s.queue = keep
		s.mu.Unlock()
		if len(take) == 0 && finished {
			// Nothing queued: the run is over unless a stop hook objects.
			s.mu.Lock()
			last := s.lastMessageLocked()
			s.mu.Unlock()
			var more []string
			for _, h := range s.agent.Hooks.Stop {
				if t := h(ctx, s, last); t != "" {
					more = append(more, t)
				}
			}
			if len(more) == 0 {
				return Outcome{Status: StatusDone, Text: last.Text()}
			}
			take = append(take, Input{Text: strings.Join(more, "\n\n"), Meta: "stop_hook"}.message())
		}
		for _, m := range take {
			if err := s.commit(ctx, Entry{Kind: KindMessage, Message: m}); err != nil {
				return failed(err)
			}
			s.emit(Event{Type: EventUserMessage, Run: rs.run.ID, Message: m})
		}
		if s.agent.MaxTurns > 0 && rs.turn >= s.agent.MaxTurns {
			return Outcome{Status: StatusLimit}
		}
		if limit := s.agent.MaxCost; limit > 0 && toll.Amount(rs.run.cost.Load()) >= limit {
			return Outcome{Status: StatusLimit, Error: "the run reached its cost limit of $" + limit.String()}
		}
		if err := s.autoCompact(ctx, rs); err != nil {
			s.emit(Event{Type: EventError, Run: rs.run.ID, Text: "compaction failed: " + err.Error()})
		}
		rs.turn++
		msg, err := s.request(rs)
		if err != nil {
			if ctx.Err() != nil {
				return Outcome{Status: StatusAborted}
			}
			if IsContextOverflow(err) && !overflowRetried {
				overflowRetried = true
				rs.turn--
				if cerr := s.compact(ctx, rs.run.ID, ""); cerr == nil {
					continue
				}
			}
			return failed(err)
		}
		overflowRetried = false
		rs.text = msg.Text()
		if msg.Stop == "aborted" {
			return Outcome{Status: StatusAborted}
		}
	}
}

func approvalIDs(as []Approval) []string {
	ids := make([]string, len(as))
	for i, a := range as {
		ids[i] = a.ID
	}
	return ids
}

// request sends one model request and stores the response.
func (s *Session) request(rs *runState) (*Message, error) {
	ctx := rs.ctx
	s.mu.Lock()
	model := s.model
	s.mu.Unlock()
	info := model.Info()
	req := s.buildRequest(info)
	for _, h := range s.agent.Hooks.BeforeRequest {
		h(ctx, s, req)
	}
	s.emit(Event{Type: EventTurnStarted, Run: rs.run.ID, Turn: rs.turn})
	var partial strings.Builder
	resp, err := model.Stream(ctx, req, func(e loom.Event) error {
		switch e.Kind {
		case loom.EventText:
			partial.WriteString(e.Text)
			s.emit(Event{Type: EventTextDelta, Run: rs.run.ID, Turn: rs.turn, Text: e.Text})
		case loom.EventThinking:
			s.emit(Event{Type: EventThinkingDelta, Run: rs.run.ID, Turn: rs.turn, Text: e.Text})
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil && partial.Len() > 0 {
			// Keep what the model said before the abort.
			m := &Message{Role: Assistant, Parts: []loom.Part{loom.Text(partial.String())},
				Model: info.Name, Dialect: info.Dialect, Stop: "aborted"}
			if cerr := s.commit(ctx, Entry{Kind: KindMessage, Message: m}); cerr == nil {
				s.emit(Event{Type: EventMessage, Run: rs.run.ID, Turn: rs.turn, Message: m})
			}
		}
		return nil, err
	}
	m := &Message{Role: Assistant, Parts: resp.Parts, Model: info.Name, Dialect: info.Dialect,
		Usage: resp.Usage, Cost: s.agent.Price(info.Name, resp.Usage), Stop: resp.Stop.String()}
	rs.run.cost.Add(int64(m.Cost))
	if resp.Stop == 0 {
		m.Stop = ""
	}
	addUsage(&rs.usage, resp.Usage)
	if err := s.commit(ctx, Entry{Kind: KindMessage, Message: m}); err != nil {
		return nil, err
	}
	s.emit(Event{Type: EventMessage, Run: rs.run.ID, Turn: rs.turn, Message: m})
	u := rs.usage
	s.emit(Event{Type: EventTurnCompleted, Run: rs.run.ID, Turn: rs.turn, Usage: &u, Cost: toll.Amount(rs.run.cost.Load())})
	return m, nil
}

// prepared is a call after hooks and permission, ready to run or settled.
type prepared struct {
	call   *Call
	tool   Tool
	spec   ToolSpec
	result *ToolResult // settled without running
	rerun  bool        // started before a crash, runs again without a new start entry
	stale  bool        // approved, but for other files than it would touch now
}

// execute settles the given calls of the last assistant message. It returns
// a non-empty status when the run must stop.
func (s *Session) execute(rs *runState, last *Message, calls []loom.ToolCall) (Status, error) {
	ctx := rs.ctx
	s.mu.Lock()
	started := map[string]bool{}
	decisions := map[string]Decision{} // by call ID
	approvals := map[string]Approval{} // by call ID, undecided or decided
	byApproval := map[string]string{}  // approval ID -> call ID
	for _, e := range s.entries {
		switch {
		case e.Kind == KindToolStart && e.Tool != nil:
			started[e.Tool.CallID] = true
		case e.Kind == KindApproval && e.Approval != nil:
			approvals[e.Approval.CallID] = *e.Approval
			delete(decisions, e.Approval.CallID) // it was about other files
			byApproval[e.Approval.ID] = e.Approval.CallID
		case e.Kind == KindDecision && e.Decision != nil:
			if c, ok := byApproval[e.Decision.ID]; ok {
				decisions[c] = *e.Decision
			}
		}
	}
	rules := slices.Clone(s.rules)
	s.mu.Unlock()

	truncated := last.Stop == loom.StopMaxTokens.String()
	waiting := false
	var batch []*prepared
	for _, tc := range calls {
		if ctx.Err() != nil || rs.run.ended.Load() != nil {
			break
		}
		call := &Call{ID: tc.ID, Name: tc.Name, Args: tc.Args, Session: s.id, Dir: s.agent.Dir, State: s.state, session: s, run: rs.run}
		run := rs.run.ID
		call.Progress = func(text string) {
			s.emit(Event{Type: EventToolProgress, Run: run, Call: &CallInfo{ID: tc.ID, Name: tc.Name}, Text: text})
		}
		p := &prepared{call: call}
		batch = append(batch, p)
		tool, ok := s.tools[tc.Name]
		switch {
		case truncated:
			p.result = errResult(tc, "The response was cut off at the output limit, so the arguments of this call may be incomplete. It was not run.")
			continue
		case !ok:
			p.result = errResult(tc, fmt.Sprintf("There is no tool named %q.", tc.Name))
			continue
		}
		p.tool, p.spec = tool, tool.Spec()
		call.rules, call.readOnly = s.agent.Policy.Rules, p.spec.ReadOnly
		if started[tc.ID] {
			if !p.spec.ReadOnly && !p.spec.Idempotent {
				p.result = unknownResult(tc)
				continue
			}
			p.rerun = true
			if _, ok := tool.(Scoper); !ok {
				continue
			}
			// Its paths may lead elsewhere now, so it runs again if it still may.
		}
		if d, ok := decisions[tc.ID]; ok {
			a := approvals[tc.ID]
			if len(a.Args) > 0 {
				call.Args = a.Args
			}
			if !d.Allow {
				p.result = errResult(tc, denial(d.Reason))
				continue
			}
			if samePaths(tool, call, a.Paths) {
				continue
			}
			// What was approved is not what the call would touch now.
			call.Args = tc.Args
			p.stale = true
		} else if _, ok := approvals[tc.ID]; ok {
			waiting = true
			p.result = nil
			p.tool = nil
			continue
		}
		status, err := s.permit(ctx, p, rules)
		if err != nil {
			return "", err
		}
		if status == StatusWaiting {
			waiting = true
		}
	}
	if err := s.runBatch(rs, batch); err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return StatusAborted, nil
	}
	if rs.run.ended.Load() != nil {
		return StatusAborted, s.settle(rs)
	}
	if waiting {
		return StatusWaiting, nil
	}
	return "", nil
}

// samePaths reports whether the paths of a call lead where they did when it
// was approved. Asking the tool also lets it note where that is, so that it
// uses no other file. Approvals of older versions have no paths.
func samePaths(tool Tool, call *Call, approved []string) bool {
	scoper, ok := tool.(Scoper)
	if !ok || approved == nil {
		return true
	}
	sc, err := scoper.Scope(call)
	return err == nil && slices.Equal(sc.all(), approved)
}

// settle gives the calls left when a hook or tool ended the run a result,
// so that the next run does not start them.
func (s *Session) settle(rs *runState) error {
	const reason = "The run was ended before this call finished."
	s.mu.Lock()
	calls, _ := s.unfinishedLocked()
	pending := s.pendingLocked()
	s.mu.Unlock()
	for _, a := range pending {
		d := Decision{ID: a.ID, Reason: reason}
		if err := s.commit(rs.ctx, Entry{Kind: KindDecision, Decision: &d}); err != nil {
			return err
		}
		s.emit(Event{Type: EventApprovalResolved, Approval: &a, Decision: &d})
	}
	for _, tc := range calls {
		if err := s.finish(rs, &prepared{call: &Call{ID: tc.ID, Name: tc.Name}}, *errResult(tc, reason)); err != nil {
			return err
		}
	}
	return nil
}

func errResult(tc loom.ToolCall, text string) *ToolResult {
	return &ToolResult{CallID: tc.ID, Name: tc.Name, Content: []loom.Part{loom.Text(text)}, IsError: true}
}

// unknownResult is for a call with side effects that started and has no
// result.
func unknownResult(tc loom.ToolCall) *ToolResult {
	r := errResult(tc, "This call was interrupted and its outcome is unknown. Check its effects before retrying it.")
	r.Unknown = true
	return r
}

func denial(reason string) string {
	if reason == "" {
		return "The user denied this call."
	}
	return "The call was denied: " + reason
}

// permit runs the BeforeTool hooks and the policy for one call. A call that
// may not run gets a result; one that waits for approval gets neither a
// result nor a tool.
func (s *Session) permit(ctx context.Context, p *prepared, rules []Rule) (Status, error) {
	call, tc := p.call, loom.ToolCall{ID: p.call.ID, Name: p.call.Name}
	var hook ToolVerdict
	for _, h := range s.agent.Hooks.BeforeTool {
		v := h(ctx, call)
		if v.Args != nil {
			call.Args = v.Args
		}
		if v.Effect == Deny || (v.Effect != "" && hook.Effect != Deny && (hook.Effect == "" || v.Effect == Ask)) {
			hook.Effect, hook.Reason = v.Effect, v.Reason
		}
	}
	if hook.Effect == Deny {
		p.result = errResult(tc, denial(hook.Reason))
		return "", nil
	}
	if call.run.ended.Load() != nil {
		return "", nil
	}
	var sc Scope
	if scoper, ok := p.tool.(Scoper); ok {
		var err error
		if sc, err = scoper.Scope(call); err != nil {
			p.result = errResult(tc, err.Error())
			return "", nil
		}
	}
	v := s.agent.Policy.check(p.spec, call, sc, rules)
	switch {
	case v.effect == Deny:
	case hook.Effect == Allow:
		v = verdict{Allow, ""}
	case hook.Effect == Ask:
		v = verdict{Ask, hook.Reason}
	}
	switch v.effect {
	case Allow:
		return "", nil
	case Deny:
		p.result = errResult(tc, denial(v.reason))
		return "", nil
	}
	if p.stale {
		v.reason += "; links on its path have changed since it was approved"
	}
	approver := s.agent.Policy.Approver
	if approver == nil {
		p.result = errResult(tc, denial("approval is required and no one can approve it here"))
		return "", nil
	}
	req := ApprovalRequest{Session: s.id, Call: call, Spec: p.spec, Scope: sc, Reason: v.reason, Suggest: suggest(p.spec.Name, sc)}
	a := Approval{ID: "apv_" + newID(), CallID: call.ID, Tool: call.Name, Args: call.Args, Paths: sc.all(), Reason: req.Reason, Suggest: req.Suggest}
	d, err := approver.Approve(ctx, req)
	if errors.Is(err, ErrPending) {
		if err := s.commit(ctx, Entry{Kind: KindApproval, Approval: &a}); err != nil {
			return "", err
		}
		s.emit(Event{Type: EventApprovalRequested, Call: &CallInfo{ID: call.ID, Name: call.Name, Args: call.Args}, Approval: &a})
		p.tool = nil
		return StatusWaiting, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			p.result = errResult(tc, "The run was aborted before this call was approved.")
			return "", nil
		}
		p.result = errResult(tc, denial("the approval failed: "+err.Error()))
		return "", nil
	}
	d.ID = a.ID
	entries := []Entry{{Kind: KindApproval, Approval: &a}, {Kind: KindDecision, Decision: &d}}
	if d.Allow && d.Always && a.Suggest != "" {
		entries = append(entries, Entry{Kind: KindRule, Rule: a.Suggest})
		if r, err := ParseRule(Allow, a.Suggest); err == nil {
			s.mu.Lock()
			s.rules = append(s.rules, r)
			s.mu.Unlock()
		}
	}
	if err := s.commit(ctx, entries...); err != nil {
		return "", err
	}
	s.emit(Event{Type: EventApprovalResolved, Approval: &a, Decision: &d})
	if !d.Allow {
		p.result = errResult(tc, denial(d.Reason))
	}
	return "", nil
}

// runBatch stores the settled results and runs the rest in order;
// consecutive read-only calls run in parallel.
func (s *Session) runBatch(rs *runState, batch []*prepared) error {
	for i := 0; i < len(batch); {
		p := batch[i]
		if p.result != nil {
			if err := s.finish(rs, p, *p.result); err != nil {
				return err
			}
			i++
			continue
		}
		if p.tool == nil || rs.run.ended.Load() != nil { // waiting for approval, or not to run
			i++
			continue
		}
		j := i + 1
		if p.spec.ReadOnly {
			for j < len(batch) && batch[j].result == nil && batch[j].tool != nil && batch[j].spec.ReadOnly {
				j++
			}
		}
		group := batch[i:j]
		results, err := s.runGroup(rs, group)
		if err != nil {
			return err
		}
		for k, g := range group {
			if err := s.finish(rs, g, results[k]); err != nil {
				return err
			}
		}
		i = j
	}
	return nil
}

// runGroup runs calls in parallel. None outlives it, even if it fails.
func (s *Session) runGroup(rs *runState, group []*prepared) ([]ToolResult, error) {
	results := make([]ToolResult, len(group))
	var wg sync.WaitGroup
	started := false
	defer func() {
		if !started {
			rs.run.cancel()
		}
		wg.Wait()
	}()
	for k, g := range group {
		if !g.spec.ReadOnly && !g.rerun {
			if err := s.commit(rs.ctx, Entry{Kind: KindToolStart, Tool: &ToolMark{CallID: g.call.ID, Name: g.call.Name}}); err != nil {
				return nil, err
			}
		}
		s.emit(Event{Type: EventToolStarted, Run: rs.run.ID, Call: &CallInfo{ID: g.call.ID, Name: g.call.Name, Args: g.call.Args}})
		wg.Go(func() {
			results[k] = s.invoke(rs.ctx, g)
		})
	}
	started = true
	return results, nil
}

// invoke runs one tool call, turning errors and panics into error results.
func (s *Session) invoke(ctx context.Context, p *prepared) (res ToolResult) {
	tc := loom.ToolCall{ID: p.call.ID, Name: p.call.Name}
	defer func() {
		if v := recover(); v != nil {
			res = *errResult(tc, fmt.Sprintf("The tool failed: panic: %v", v))
		}
	}()
	r, err := p.tool.Run(ctx, p.call)
	if err != nil {
		msg := err.Error()
		if ctx.Err() != nil {
			msg = "Aborted by the user. " + msg
		}
		r = Result{Content: []loom.Part{loom.Text(msg)}, IsError: true, Details: r.Details}
	}
	for _, h := range s.agent.Hooks.AfterTool {
		h(ctx, p.call, &r)
	}
	res = ToolResult{CallID: tc.ID, Name: tc.Name, Content: r.Content, IsError: r.IsError}
	if r.Details != nil {
		if b, err := json.Marshal(r.Details); err == nil {
			res.Details = jsontext.Value(b)
		}
	}
	if len(res.Content) == 0 {
		res.Content = []loom.Part{loom.Text("(no output)")}
	}
	return res
}

func (s *Session) finish(rs *runState, p *prepared, r ToolResult) error {
	r.CallID, r.Name = p.call.ID, p.call.Name
	if err := s.commit(rs.ctx, Entry{Kind: KindToolResult, Result: &r}); err != nil {
		return err
	}
	s.emit(Event{Type: EventToolCompleted, Run: rs.run.ID, Call: &CallInfo{ID: r.CallID, Name: r.Name}, Result: &r})
	return nil
}
