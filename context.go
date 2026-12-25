package keel

import (
	"regexp"
	"slices"

	"github.com/luminyra/loom"
)

// view returns the entries the model sees: those after the last
// compaction's cut, and that compaction.
func view(entries []Entry) (summary *Compaction, rest []Entry) {
	for i, e := range slices.Backward(entries) {

		if e.Kind != KindCompaction || e.Compaction == nil {
			continue
		}
		c := e.Compaction
		// Entries written after the compaction (results of calls made
		// before it, new messages) come after the kept ones.
		var kept []Entry
		if c.Keep != "" {
			for j, k := range entries[:i] {
				if k.ID == c.Keep {
					kept = entries[j:i]
					break
				}
			}
		}
		return c, append(slices.Clip(kept), entries[i+1:]...)
	}
	return nil, entries
}

// Messages returns the conversation as the model would see it next, for
// the session's current model.
func (s *Session) Messages() []loom.Message {
	s.mu.Lock()
	info := s.model.Info()
	s.mu.Unlock()
	return s.buildRequest(info).Messages
}

var toolIDPattern = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// buildRequest assembles the next model request from the session log.
func (s *Session) buildRequest(info ModelInfo) *loom.Request {
	s.mu.Lock()
	entries := slices.Clone(s.entries)
	s.mu.Unlock()
	summary, rest := view(entries)

	results := map[string]*ToolResult{}
	for _, e := range rest {
		if e.Kind == KindToolResult && e.Result != nil {
			results[e.Result.CallID] = e.Result
		}
	}
	ids := map[string]string{}
	fixID := func(id string) string {
		if info.Dialect != "anthropic" || (id != "" && len(id) <= 64 && !toolIDPattern.MatchString(id)) {
			return id
		}
		if v, ok := ids[id]; ok {
			return v
		}
		v := toolIDPattern.ReplaceAllString(id, "_")
		if v == "" {
			v = "call"
		}
		if len(v) > 48 {
			v = v[:48]
		}
		v += "_" + newID()[:12]
		ids[id] = v
		return v
	}

	var msgs []loom.Message
	add := func(role loom.Role, parts ...loom.Part) {
		if len(parts) == 0 {
			return
		}
		if n := len(msgs); n > 0 && msgs[n-1].Role == role {
			msgs[n-1].Parts = append(msgs[n-1].Parts, parts...)
			return
		}
		msgs = append(msgs, loom.Message{Role: role, Parts: parts})
	}
	if summary != nil {
		add(loom.RoleUser, loom.Text("<summary>\nThe conversation so far was summarized to save context. Continue from this summary:\n\n"+summary.Summary+"\n</summary>"))
	}
	for _, e := range rest {
		if e.Kind != KindMessage || e.Message == nil {
			continue
		}
		m := e.Message
		if m.Role == User {
			add(loom.RoleUser, s.adaptParts(info, m.Parts)...)
			if m.Context != "" {
				add(loom.RoleUser, loom.Text(m.Context))
			}
			continue
		}
		same := m.Model == info.Name && m.Dialect == info.Dialect
		var parts []loom.Part
		var calls []loom.ToolCall
		for _, p := range m.Parts {
			switch p.Kind {
			case loom.PartThinking, loom.PartRedactedThinking:
				if !same {
					continue
				}
			case loom.PartToolCall:
				c := *p.ToolCall
				calls = append(calls, c)
				c.ID = fixID(c.ID)
				if len(c.Args) == 0 {
					c.Args = []byte("{}")
				}
				p.ToolCall = &c
			}
			parts = append(parts, p)
		}
		if len(parts) == 0 {
			continue
		}
		add(loom.RoleAssistant, parts...)
		var res []loom.Part
		for _, c := range calls {
			r := results[c.ID]
			tr := &loom.ToolResult{CallID: fixID(c.ID), Name: c.Name}
			if r == nil {
				tr.Content, tr.IsError = []loom.Part{loom.Text("No result: the call did not run to completion.")}, true
			} else {
				tr.Content, tr.IsError = s.adaptParts(info, r.Content), r.IsError
			}
			res = append(res, loom.Part{Kind: loom.PartToolResult, ToolResult: tr})
		}
		add(loom.RoleUser, res...)
	}

	req := &loom.Request{
		Model:     info.Name,
		Messages:  msgs,
		MaxTokens: s.agent.MaxTokens,
		Reasoning: s.agent.Reasoning,
		Stream:    true,
	}
	if req.MaxTokens == 0 {
		req.MaxTokens = info.MaxOutput
	}
	if s.agent.System != "" {
		req.System = []loom.Part{loom.Text(s.agent.System)}
	}
	for _, t := range s.agent.Tools {
		spec := t.Spec()
		schema := spec.Schema
		if len(schema) == 0 {
			schema = []byte(`{"type":"object","properties":{}}`)
		}
		req.Tools = append(req.Tools, loom.Tool{Name: spec.Name, Description: spec.Description, Parameters: schema})
	}
	if info.Dialect == "anthropic" {
		// Cache the stable prefix and the conversation so far.
		if n := len(req.System); n > 0 {
			req.System[n-1].Cache = &loom.Cache{}
		}
		if n := len(req.Tools); n > 0 {
			req.Tools[n-1].Cache = &loom.Cache{}
		}
		if n := len(msgs); n > 0 {
			if k := len(msgs[n-1].Parts); k > 0 {
				msgs[n-1].Parts[k-1].Cache = &loom.Cache{}
			}
		}
	}
	return req
}

// adaptParts replaces images for models that cannot read them.
func (s *Session) adaptParts(info ModelInfo, parts []loom.Part) []loom.Part {
	if info.Images {
		return parts
	}
	out := make([]loom.Part, 0, len(parts))
	for _, p := range parts {
		if p.Kind == loom.PartImage {
			p = loom.Text("[An image was omitted because this model does not read images.]")
		}
		out = append(out, p)
	}
	return out
}
