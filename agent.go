package keel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/luminyra/toll"
	"log/slog"
	"time"

	"github.com/luminyra/loom"
)

// Agent is what a session runs with: a model, tools, instructions and a
// permission policy. An Agent is a value to configure and then share; it is
// safe for concurrent use once sessions are open, as long as it is not
// changed.
type Agent struct {
	// Model is the model new sessions use.
	Model Model
	// Resolve finds a model by the name a session recorded when it
	// switched models, so that a reopened session keeps its model. Nil
	// keeps Model.
	Resolve func(name string) (Model, error)
	// System is the system prompt. The project sub-package builds one from
	// AGENTS.md files, skills and the environment.
	System string
	// Tools are the tools the model may call.
	Tools []Tool
	// Policy decides which calls run.
	Policy Policy
	// Hooks are called at fixed points of each run.
	Hooks Hooks
	// Store keeps the session logs. Nil keeps each session in memory on
	// its own; nothing persists and [Agent.Fork] is unavailable.
	Store Store
	// Dir is the working directory, which tools resolve relative paths
	// against and the policy treats as the workspace.
	Dir string
	// MaxTurns limits the model requests of one run. Zero is unlimited.
	MaxTurns int
	// MaxTokens is the output limit of each request. Zero uses the
	// model's default.
	MaxTokens int
	// Reasoning tunes thinking. Nil leaves the model's default.
	Reasoning *loom.Reasoning
	// Compaction tunes automatic compaction.
	Compaction CompactionConfig
	// Prices prices each request by model name, for [Message.Cost],
	// [Outcome.Cost] and MaxCost. Nil leaves costs at zero.
	Prices *toll.Catalog
	// MaxCost limits what one run may spend, its subagents included. A run
	// that reaches it ends with StatusLimit before its next request. Zero
	// is unlimited; it needs Prices.
	MaxCost toll.Amount
	// Logger receives diagnostics. Nil discards them.
	Logger *slog.Logger
}

// CompactionConfig tunes when and how a session is summarized.
type CompactionConfig struct {
	// Disabled turns automatic compaction off; [Session.Compact] still
	// works.
	Disabled bool
	// Reserve is how many tokens of the window to keep free for the next
	// response. Compaction runs before a request when the context would
	// leave less. Zero is 16384.
	Reserve int
	// KeepRecent is roughly how many tokens of the most recent messages to
	// keep as they are. Zero is 20000.
	KeepRecent int
	// Instructions are added to the summary prompt.
	Instructions string
}

func (c CompactionConfig) reserve() int {
	if c.Reserve > 0 {
		return c.Reserve
	}
	return 16384
}

func (c CompactionConfig) keepRecent() int {
	if c.KeepRecent > 0 {
		return c.KeepRecent
	}
	return 20000
}

// Errors of sessions. Compare them with [errors.Is].
var (
	// ErrBusy is returned by operations that need the session to be idle.
	ErrBusy = errors.New("keel: session is running")
	// ErrNoModel is returned when the agent has no model.
	ErrNoModel = errors.New("keel: agent has no model")
	// ErrNotPending is returned by [Session.Resolve] for an unknown or
	// already decided approval.
	ErrNotPending = errors.New("keel: no such pending approval")
)

// Price returns the cost of a request of model with usage u, or zero when
// the model has no price.
func (a *Agent) Price(model string, u loom.Usage) toll.Amount {
	if a.Prices == nil || u.IsZero() {
		return 0
	}
	p, ok := a.Prices.Lookup(model, time.Now())
	if !ok {
		return 0
	}
	b, err := p.Charge(toll.Usage{
		toll.InputTokens:        u.Input,
		toll.CacheReadTokens:    u.CacheRead,
		toll.CacheWrite5mTokens: u.CacheWrite5m,
		toll.CacheWrite1hTokens: u.CacheWrite1h,
		toll.OutputTokens:       u.Output,
		toll.ReasoningTokens:    u.Reasoning,
	}, "")
	if err != nil {
		return 0
	}
	return b.Total
}

func (a *Agent) logger() *slog.Logger {
	if a.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return a.Logger
}

// Open loads the session id, creating it on first use. A session whose
// last run was cut short, by a crash or by a waiting approval, keeps that
// state: [Session.Resume] continues it and [Session.Pending] lists what
// waits.
func (a *Agent) Open(ctx context.Context, id string) (*Session, error) {
	if !ValidSessionID(id) {
		return nil, fmt.Errorf("keel: invalid session ID %q", id)
	}
	if a.Model == nil {
		return nil, ErrNoModel
	}
	store := a.Store
	if store == nil {
		store = NewMemoryStore()
	}
	entries, err := store.Load(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("keel: load session %s: %w", id, err)
	}
	s := &Session{agent: a, id: id, store: store, entries: entries, model: a.Model, state: &State{}, subs: map[int]func(Event){}}
	s.tools = map[string]Tool{}
	for _, t := range a.Tools {
		s.tools[t.Spec().Name] = t
	}
	for _, e := range entries {
		switch e.Kind {
		case KindModel:
			if e.Model == a.Model.Info().Name || a.Resolve == nil {
				s.model = a.Model
				continue
			}
			m, err := a.Resolve(e.Model)
			if err != nil {
				return nil, fmt.Errorf("keel: session %s uses model %s: %w", id, e.Model, err)
			}
			s.model = m
		case KindRule:
			if r, err := ParseRule(Allow, e.Rule); err == nil {
				s.rules = append(s.rules, r)
			}
		}
	}
	s.queue = queueOf(entries)
	return s, nil
}

// Fork copies the entries of session src before the entry with ID before
// (all of them when before is empty) into the new session dst and opens it.
// A run that was open at the cut is closed in the copy.
func (a *Agent) Fork(ctx context.Context, src, dst, before string) (*Session, error) {
	if !ValidSessionID(dst) {
		return nil, fmt.Errorf("keel: invalid session ID %q", dst)
	}
	if a.Store == nil {
		return nil, errors.New("keel: forking needs a store")
	}
	entries, err := a.Store.Load(ctx, src)
	if err != nil {
		return nil, err
	}
	if existing, err := a.Store.Load(ctx, dst); err != nil {
		return nil, err
	} else if len(existing) > 0 {
		return nil, fmt.Errorf("keel: session %s already exists", dst)
	}
	if before != "" {
		cut := -1
		for i, e := range entries {
			if e.ID == before {
				cut = i
				break
			}
		}
		if cut < 0 {
			return nil, fmt.Errorf("keel: session %s has no entry %s", src, before)
		}
		entries = entries[:cut]
	}
	if open := openRun(entries); open != "" {
		entries = append(entries, Entry{ID: newID(), Time: time.Now().UTC(), Kind: KindRun,
			Run: &RunMark{ID: open, End: true, Outcome: &Outcome{Status: StatusAborted, Error: "forked"}}})
	}
	if len(entries) > 0 {
		if err := a.Store.Append(ctx, dst, entries...); err != nil {
			return nil, err
		}
	}
	return a.Open(ctx, dst)
}

// openRun returns the ID of a run that started and did not end.
func openRun(entries []Entry) string {
	open := ""
	for _, e := range entries {
		if e.Kind == KindRun && e.Run != nil {
			if e.Run.End {
				open = ""
			} else {
				open = e.Run.ID
			}
		}
	}
	return open
}

// newID returns a time-ordered random identifier.
func newID() string {
	var b [10]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	_, _ = rand.Read(b[6:])
	return hex.EncodeToString(b[:])
}
