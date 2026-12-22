package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/loom"
)

// commandHooks turns command hooks into keel hooks. A hook command gets a
// JSON object on stdin and answers with its exit status and output, as in
// Claude Code: exit 2 blocks with stderr as the reason; exit 0 may print a
// JSON object with a decision, or with "continue": false to end the run.
type commandHooks struct {
	cfg        HooksConfig
	dir        string
	transcript func(session string) string
	matchers   map[string]*regexp.Regexp
}

type hookOutput struct {
	Decision           string `json:"decision"`
	Reason             string `json:"reason"`
	Continue           *bool  `json:"continue"`
	StopReason         string `json:"stopReason"`
	HookSpecificOutput struct {
		PermissionDecision       string         `json:"permissionDecision"`
		PermissionDecisionReason string         `json:"permissionDecisionReason"`
		UpdatedInput             jsontext.Value `json:"updatedInput"`
		AdditionalContext        string         `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

type hookResult struct {
	code   int
	stdout string
	stderr string
	out    *hookOutput
}

// stopped reports whether the hook ends the run, and why.
func (r hookResult) stopped() (string, bool) {
	if r.out == nil || r.out.Continue == nil || *r.out.Continue {
		return "", false
	}
	return "stopped by a hook: " + orDefault(r.out.StopReason, "no reason given"), true
}

func newCommandHooks(cfg HooksConfig, dir string, transcript func(string) string) (*commandHooks, error) {
	h := &commandHooks{cfg: cfg, dir: dir, transcript: transcript, matchers: map[string]*regexp.Regexp{}}
	for _, list := range [][]HookConfig{cfg.PreToolUse, cfg.PostToolUse} {
		for _, hc := range list {
			if hc.Command == "" {
				return nil, errors.New("hook without command")
			}
			if hc.Matcher == "" || hc.Matcher == "*" || simpleMatcher.MatchString(hc.Matcher) {
				continue
			}
			re, err := regexp.Compile("^(?:" + hc.Matcher + ")$")
			if err != nil {
				return nil, fmt.Errorf("hook matcher %q: %w", hc.Matcher, err)
			}
			h.matchers[hc.Matcher] = re
		}
	}
	return h, nil
}

var simpleMatcher = regexp.MustCompile(`^[A-Za-z0-9_|]+$`)

func (h *commandHooks) matches(hc HookConfig, tool string) bool {
	switch {
	case hc.Matcher == "" || hc.Matcher == "*":
		return true
	case simpleMatcher.MatchString(hc.Matcher):
		for _, n := range strings.Split(hc.Matcher, "|") {
			if n == tool {
				return true
			}
		}
		return false
	}
	return h.matchers[hc.Matcher].MatchString(tool)
}

func (h *commandHooks) run(ctx context.Context, hc HookConfig, input map[string]any) hookResult {
	timeout := hc.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, _ := json.Marshal(input)
	cmd := exec.CommandContext(ctx, "sh", "-c", hc.Command)
	cmd.Dir = h.dir
	cmd.Env = append(os.Environ(), "KEEL_PROJECT_DIR="+h.dir, "CLAUDE_PROJECT_DIR="+h.dir)
	cmd.Stdin = bytes.NewReader(data)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	hookGroup(cmd)
	// Children that keep the output open must not hang the hook.
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	r := hookResult{stdout: strings.TrimSpace(stdout.String()), stderr: strings.TrimSpace(stderr.String())}
	switch exit, ok := errors.AsType[*exec.ExitError](err); {
	case ok:
		r.code = exit.ExitCode()
	case err != nil:
		r.code = 1
		r.stderr = strings.TrimSpace(r.stderr + "\n" + err.Error())
	}
	if r.code == 0 && strings.HasPrefix(r.stdout, "{") {
		var out hookOutput
		if json.Unmarshal([]byte(r.stdout), &out) == nil {
			r.out = &out
		}
	}
	return r
}

func (h *commandHooks) base(event, session string) map[string]any {
	return map[string]any{"session_id": session, "transcript_path": h.transcript(session), "cwd": h.dir, "hook_event_name": event}
}

func (h *commandHooks) hooks() keel.Hooks {
	var hk keel.Hooks
	if len(h.cfg.PreToolUse) > 0 {
		hk.BeforeTool = append(hk.BeforeTool, h.preToolUse)
	}
	if len(h.cfg.PostToolUse) > 0 {
		hk.AfterTool = append(hk.AfterTool, h.postToolUse)
	}
	if len(h.cfg.UserPromptSubmit) > 0 {
		hk.Prompt = append(hk.Prompt, h.userPromptSubmit)
	}
	if len(h.cfg.Stop) > 0 {
		hk.Stop = append(hk.Stop, h.stop)
	}
	return hk
}

func (h *commandHooks) preToolUse(ctx context.Context, call *keel.Call) keel.ToolVerdict {
	var v keel.ToolVerdict
	for _, hc := range h.cfg.PreToolUse {
		if !h.matches(hc, call.Name) {
			continue
		}
		in := h.base("PreToolUse", call.Session)
		in["tool_name"], in["tool_input"], in["tool_use_id"] = call.Name, call.Args, call.ID
		r := h.run(ctx, hc, in)
		if reason, ok := r.stopped(); ok {
			call.EndRun(reason)
			return keel.ToolVerdict{Effect: keel.Deny, Reason: "a hook ended the run"}
		}
		switch {
		case r.code == 2:
			return keel.ToolVerdict{Effect: keel.Deny, Reason: orDefault(r.stderr, "blocked by a hook")}
		case r.out == nil:
			continue
		case r.out.Decision == "block":
			return keel.ToolVerdict{Effect: keel.Deny, Reason: orDefault(r.out.Reason, "blocked by a hook")}
		}
		o := r.out.HookSpecificOutput
		if len(o.UpdatedInput) > 0 {
			v.Args = o.UpdatedInput
			call.Args = o.UpdatedInput
		}
		switch o.PermissionDecision {
		case "deny":
			return keel.ToolVerdict{Effect: keel.Deny, Reason: orDefault(o.PermissionDecisionReason, "blocked by a hook"), Args: v.Args}
		case "ask":
			v.Effect, v.Reason = keel.Ask, o.PermissionDecisionReason
		case "allow":
			if v.Effect == "" {
				v.Effect = keel.Allow
			}
		}
	}
	return v
}

func (h *commandHooks) postToolUse(ctx context.Context, call *keel.Call, res *keel.Result) {
	for _, hc := range h.cfg.PostToolUse {
		if !h.matches(hc, call.Name) {
			continue
		}
		var text strings.Builder
		for _, p := range res.Content {
			if p.Kind == loom.PartText {
				text.WriteString(p.Text)
			}
		}
		in := h.base("PostToolUse", call.Session)
		in["tool_name"], in["tool_input"], in["tool_use_id"] = call.Name, call.Args, call.ID
		in["tool_response"] = map[string]any{"content": text.String(), "is_error": res.IsError}
		r := h.run(ctx, hc, in)
		if reason, ok := r.stopped(); ok {
			call.EndRun(reason)
		}
		var feedback string
		switch {
		case r.code == 2:
			feedback = r.stderr
		case r.out != nil && r.out.Decision == "block":
			feedback = r.out.Reason
		case r.out != nil:
			feedback = r.out.HookSpecificOutput.AdditionalContext
		}
		if feedback != "" {
			res.Content = append(res.Content, loom.Text("\n\n[hook feedback] "+feedback))
		}
	}
}

func (h *commandHooks) userPromptSubmit(ctx context.Context, s *keel.Session, in *keel.Input) error {
	for _, hc := range h.cfg.UserPromptSubmit {
		data := h.base("UserPromptSubmit", s.ID())
		data["prompt"] = in.Text
		r := h.run(ctx, hc, data)
		if reason, ok := r.stopped(); ok {
			return errors.New(reason)
		}
		switch {
		case r.code == 2:
			return fmt.Errorf("blocked by a hook: %s", orDefault(r.stderr, "no reason given"))
		case r.out != nil && r.out.Decision == "block":
			return fmt.Errorf("blocked by a hook: %s", orDefault(r.out.Reason, "no reason given"))
		case r.out != nil && r.out.HookSpecificOutput.AdditionalContext != "":
			in.Parts = append(in.Parts, loom.Text("\n\n"+r.out.HookSpecificOutput.AdditionalContext))
		case r.out == nil && r.code == 0 && r.stdout != "":
			in.Parts = append(in.Parts, loom.Text("\n\n"+r.stdout))
		}
	}
	return nil
}

func (h *commandHooks) stop(ctx context.Context, s *keel.Session, last *keel.Message) string {
	active := false
	entries := s.Entries()
	for i := len(entries) - 1; i >= 0; i-- {
		if m := entries[i].Message; entries[i].Kind == keel.KindMessage && m.Role == keel.User {
			active = m.Meta == "stop_hook"
			break
		}
	}
	var more []string
	for _, hc := range h.cfg.Stop {
		data := h.base("Stop", s.ID())
		data["stop_hook_active"] = active
		data["last_assistant_message"] = last.Text()
		r := h.run(ctx, hc, data)
		if _, ok := r.stopped(); ok {
			return "" // The run is over anyway, whatever other hooks want.
		}
		switch {
		case r.code == 2 && r.stderr != "":
			more = append(more, r.stderr)
		case r.out != nil && r.out.Decision == "block" && r.out.Reason != "":
			more = append(more, r.out.Reason)
		}
	}
	return strings.Join(more, "\n\n")
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
