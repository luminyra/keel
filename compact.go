package keel

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/luminyra/loom"
)

const summaryPrompt = `You are writing a handoff summary of a conversation between a user and an AI agent, so that the agent can continue the work with only this summary and the most recent messages.

Write it in the language of the conversation, under exactly these headings:

## Goal
What the user wants, in their words where possible.

## Constraints and preferences
Requirements, decisions about how to work, and things the user rejected.

## Progress
### Done
### In progress
### Blocked

## Key decisions
Choices made and why.

## Files and commands
Files read or changed, with what changed; commands that matter and their results.

## Next steps
What to do next, in order.

## Critical context
Exact values, names, error messages and anything else the agent cannot work without.

Be specific and complete; leave out pleasantries. Do not continue the conversation and do not call tools.`

// estimate returns a rough token count of the context the model would see:
// the input of the last response plus a quarter token per byte of the
// entries after it.
func estimate(entries []Entry) int64 {
	summary, rest := view(entries)
	var tokens int64
	from := 0
	for i, r := range slices.Backward(rest) {
		if m := r.Message; r.Kind == KindMessage && m != nil && m.Role == Assistant && !m.Usage.IsZero() {
			tokens = m.Usage.Total()
			from = i + 1
			break
		}
	}
	if from == 0 && summary != nil {
		tokens += int64(len(summary.Summary) / 4)
	}
	for _, e := range rest[from:] {
		tokens += int64(entrySize(e) / 4)
	}
	return tokens
}

func entrySize(e Entry) int {
	n := 0
	parts := func(ps []loom.Part) {
		for _, p := range ps {
			n += len(p.Text)
			if p.ToolCall != nil {
				n += len(p.ToolCall.Args) + len(p.ToolCall.Name)
			}
			if p.Media != nil {
				n += 4000 // an image costs about a thousand tokens
			}
		}
	}
	switch {
	case e.Message != nil:
		parts(e.Message.Parts)
		n += len(e.Message.Context)
	case e.Result != nil:
		parts(e.Result.Content)
	}
	return n
}

func (s *Session) autoCompact(ctx context.Context, rs *runState) error {
	cfg := s.agent.Compaction
	window := s.Model().Info().Window // not under mu: a model may panic
	s.mu.Lock()
	tokens := estimate(s.entries)
	s.mu.Unlock()
	if cfg.Disabled || window == 0 || tokens < int64(window-cfg.reserve()) {
		return nil
	}
	return s.compact(ctx, rs.run.ID, "")
}

// Compact summarizes the session now, keeping the most recent messages as
// they are. focus is added to the summary instructions, such as "keep the
// API design details".
func (s *Session) Compact(ctx context.Context, focus string) error {
	s.mu.Lock()
	if s.run != nil {
		s.mu.Unlock()
		return ErrBusy
	}
	s.mu.Unlock()
	return s.compact(ctx, "", focus)
}

func (s *Session) compact(ctx context.Context, run, focus string) error {
	s.mu.Lock()
	entries := s.entries
	model := s.model
	s.mu.Unlock()
	summary, rest := view(entries)
	keep := cutPoint(rest, s.agent.Compaction.keepRecent())
	old := rest[:keep]
	if len(old) == 0 {
		return errors.New("keel: nothing to compact")
	}
	var b strings.Builder
	if summary != nil {
		b.WriteString("[Earlier summary]\n")
		b.WriteString(summary.Summary)
		b.WriteString("\n\n")
	}
	writeTranscript(&b, old)
	var instructions strings.Builder
	instructions.WriteString(summaryPrompt)
	if s.agent.Compaction.Instructions != "" {
		instructions.WriteString("\n\n" + s.agent.Compaction.Instructions)
	}
	for _, h := range s.agent.Hooks.Compact {
		if t := h(ctx, s); t != "" {
			instructions.WriteString("\n\n" + t)
		}
	}
	if focus != "" {
		instructions.WriteString("\n\nFocus: " + focus)
	}
	info := model.Info()
	req := &loom.Request{
		Model:  info.Name,
		System: []loom.Part{loom.Text(instructions.String())},
		Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.Part{loom.Text(
			"<transcript>\n" + b.String() + "\n</transcript>\n\nWrite the summary now.")}}},
		MaxTokens: min(max(info.MaxOutput, 4096), 16384),
		Stream:    true,
	}
	resp, err := model.Stream(ctx, req, func(loom.Event) error { return nil })
	if err != nil {
		return fmt.Errorf("keel: compaction: %w", err)
	}
	var text strings.Builder
	for _, p := range resp.Parts {
		if p.Kind == loom.PartText {
			text.WriteString(p.Text)
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return errors.New("keel: compaction: empty summary")
	}
	c := &Compaction{Summary: strings.TrimSpace(text.String()), Tokens: estimate(entries),
		Usage: resp.Usage, Cost: s.agent.Price(info.Name, resp.Usage)}
	s.addRunCost(c.Cost)
	if keep < len(rest) {
		c.Keep = rest[keep].ID
	}
	if err := s.commit(ctx, Entry{Kind: KindCompaction, Compaction: c}); err != nil {
		return err
	}
	s.emit(Event{Type: EventCompacted, Run: run, Compaction: c})
	return nil
}

// cutPoint returns the index of the first entry to keep: a user message
// (not a tool result), so that no tool call is separated from its result,
// with roughly keepTokens of conversation from it to the end. It returns
// len(entries) to keep nothing.
func cutPoint(entries []Entry, keepTokens int) int {
	size := 0
	cut := len(entries)
	for i, e := range slices.Backward(entries) {
		size += entrySize(e) / 4

		if e.Kind == KindMessage && e.Message != nil && e.Message.Role == User {
			if size > keepTokens {
				break
			}
			cut = i
		}
	}
	if cut == 0 {
		// Keeping everything compacts nothing; keep only from the last
		// user message.
		for i := len(entries) - 1; i > 0; i-- {
			if e := entries[i]; e.Kind == KindMessage && e.Message != nil && e.Message.Role == User {
				return i
			}
		}
		return len(entries)
	}
	return cut
}

// writeTranscript renders entries as plain text for the summarizer. Tool
// results are cut to 2000 bytes; thinking is left out.
func writeTranscript(b *strings.Builder, entries []Entry) {
	for _, e := range entries {
		switch {
		case e.Kind == KindMessage && e.Message != nil:
			m := e.Message
			role := "User"
			if m.Role == Assistant {
				role = "Assistant"
			}
			for _, p := range m.Parts {
				switch p.Kind {
				case loom.PartText:
					fmt.Fprintf(b, "[%s]: %s\n\n", role, p.Text)
				case loom.PartImage:
					fmt.Fprintf(b, "[%s]: (image)\n\n", role)
				case loom.PartToolCall:
					fmt.Fprintf(b, "[Assistant called %s]: %s\n\n", p.ToolCall.Name, clipBytes(string(p.ToolCall.Args), 2000))
				}
			}
		case e.Kind == KindToolResult && e.Result != nil:
			label := "Result"
			if e.Result.IsError {
				label = "Error"
			}
			fmt.Fprintf(b, "[%s of %s]: %s\n\n", label, e.Result.Name, clipBytes(e.Result.Text(), 2000))
		}
	}
}

// clipBytes cuts s to at most n bytes at a rune boundary and says how much
// it left out.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && cut < len(s) && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + fmt.Sprintf("… (%d more bytes)", len(s)-cut)
}
