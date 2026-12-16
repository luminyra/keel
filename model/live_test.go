package model_test

// Live tests run an agent against real model APIs. They are skipped unless
// KEEL_LIVE is set, and each provider runs only when its key is set:
//
//	KEEL_LIVE=1 ANTHROPIC_API_KEY=… OPENAI_API_KEY=… GEMINI_API_KEY=… go test -run Live ./model
//
// KEEL_LIVE_OLLAMA points at an Ollama server, such as
// http://localhost:11434, to run every dialect Ollama speaks (OpenAI Chat
// Completions, Responses and Anthropic) with KEEL_LIVE_OLLAMA_MODEL, by
// default qwen3:1.7b. Override the hosted models with KEEL_LIVE_ANTHROPIC_MODEL,
// KEEL_LIVE_OPENAI_MODEL and KEEL_LIVE_GEMINI_MODEL.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/model"
	"github.com/luminyra/keel/tools"
	"github.com/luminyra/loom"
)

type liveTarget struct {
	name     string
	provider *model.Provider
	model    string
}

func liveTargets(t *testing.T) []liveTarget {
	if os.Getenv("KEEL_LIVE") == "" {
		t.Skip("set KEEL_LIVE=1 and provider keys to run live tests")
	}
	env := func(k, def string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return def
	}
	var out []liveTarget
	if k := os.Getenv("ANTHROPIC_API_KEY"); k != "" {
		out = append(out, liveTarget{"anthropic", model.Anthropic(k), env("KEEL_LIVE_ANTHROPIC_MODEL", "claude-haiku-5-5")})
	}
	if k := os.Getenv("OPENAI_API_KEY"); k != "" {
		out = append(out, liveTarget{"openai-responses", model.OpenAIResponses(k), env("KEEL_LIVE_OPENAI_MODEL", "gpt-5-mini")})
		out = append(out, liveTarget{"openai-chat", model.OpenAI(k), env("KEEL_LIVE_OPENAI_MODEL", "gpt-5-mini")})
	}
	if k := os.Getenv("GEMINI_API_KEY"); k != "" {
		out = append(out, liveTarget{"gemini", model.Gemini(k), env("KEEL_LIVE_GEMINI_MODEL", "gemini-2.5-flash")})
	}
	if base := os.Getenv("KEEL_LIVE_OLLAMA"); base != "" {
		m := env("KEEL_LIVE_OLLAMA_MODEL", "qwen3:1.7b")
		base = strings.TrimRight(base, "/") + "/v1"
		out = append(out,
			liveTarget{"ollama-chat", &model.Provider{Dialect: model.Dialects["openai"], BaseURL: base}, m},
			liveTarget{"ollama-responses", &model.Provider{Dialect: model.Dialects["responses"], BaseURL: base}, m},
			liveTarget{"ollama-anthropic", &model.Provider{Dialect: model.Dialects["anthropic"], BaseURL: base, APIKey: "ollama"}, m},
		)
	}
	if len(out) == 0 {
		t.Skip("no provider configured")
	}
	return out
}

// TestLiveAgent has each model read a file, edit it and answer, then
// answer a follow-up in a reopened session, which sends the first run's
// tool calls, results and thinking back to the API.
func TestLiveAgent(t *testing.T) {
	for _, target := range liveTargets(t) {
		t.Run(target.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "greeting.txt"), []byte("hello world\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			m := model.New(target.provider, keel.ModelInfo{Name: target.model})
			store := keel.NewFileStore(t.TempDir())
			newAgent := func() *keel.Agent {
				return &keel.Agent{
					Model:     m,
					System:    "You are a coding agent. Use the tools to do what is asked, then answer in one short sentence.",
					Tools:     tools.Files(tools.Options{Dir: dir}),
					Policy:    keel.Policy{Mode: keel.ModeBypass},
					Store:     store,
					Dir:       dir,
					MaxTurns:  8,
					MaxTokens: 4096,
					Reasoning: &loom.Reasoning{Effort: "low"},
				}
			}
			s, err := newAgent().Open(ctx, "live")
			if err != nil {
				t.Fatal(err)
			}
			var deltas, tools int
			s.Subscribe(func(e keel.Event) {
				switch e.Type {
				case keel.EventTextDelta:
					deltas++
				case keel.EventToolCompleted:
					tools++
					t.Logf("tool %s: %.200s", e.Result.Name, e.Result.Text())
				}
			})
			run, err := s.Submit(ctx, keel.Input{Text: "Read greeting.txt, then use the Edit tool to replace the word hello with goodbye in it."})
			if err != nil {
				t.Fatal(err)
			}
			out, err := run.Wait(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("outcome %s after %d turns, %d tool calls, %d text deltas, usage %+v: %.300s", out.Status, out.Turns, tools, deltas, out.Usage, out.Text)
			if out.Status != keel.StatusDone {
				t.Fatalf("run ended %s: %s", out.Status, out.Error)
			}
			if out.Usage.Output == 0 || out.Usage.TotalInput() == 0 {
				t.Errorf("no usage reported: %+v", out.Usage)
			}
			b, _ := os.ReadFile(filepath.Join(dir, "greeting.txt"))
			if string(b) != "goodbye world\n" {
				t.Errorf("greeting.txt = %q", b)
			}

			// A second process continues the conversation.
			s2, err := newAgent().Open(ctx, "live")
			if err != nil {
				t.Fatal(err)
			}
			run, err = s2.Submit(ctx, keel.Input{Text: "In one sentence, without using tools: what did you change in greeting.txt?"})
			if err != nil {
				t.Fatal(err)
			}
			out, err = run.Wait(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// What the answer says depends on the model; that the API took
			// the history and answered is what this checks.
			t.Logf("follow-up %s: %.200s", out.Status, out.Text)
			if out.Status != keel.StatusDone || strings.TrimSpace(out.Text) == "" {
				t.Errorf("follow-up %s %q (%s)", out.Status, out.Text, out.Error)
			}
		})
	}
}
