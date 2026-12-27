package model

import "strings"

// Builtin describes a provider available without configuration. APIKeyEnv
// and BaseURLEnv name its credential and optional gateway override. An
// empty variable name means no such setting applies to this provider.
type Builtin struct {
	Name, Dialect         string
	BaseURL               string
	APIKeyEnv, BaseURLEnv string
}

// Order selects the default when more than one key is set.
var builtins = []struct {
	Builtin
	prefixes     []string
	defaultModel string
}{
	{Builtin{Name: "anthropic", Dialect: "anthropic", APIKeyEnv: "ANTHROPIC_API_KEY", BaseURLEnv: "ANTHROPIC_BASE_URL"},
		[]string{"claude"}, "claude-sonnet-5-5"},
	{Builtin{Name: "openai", Dialect: "responses", APIKeyEnv: "OPENAI_API_KEY", BaseURLEnv: "OPENAI_BASE_URL"},
		[]string{"gpt", "o3", "o4", "codex"}, "gpt-5"},
	{Builtin{Name: "gemini", Dialect: "gemini", APIKeyEnv: "GEMINI_API_KEY"},
		[]string{"gemini"}, "gemini-2.5-pro"},
	{Builtin{Name: "deepseek", Dialect: "openai", BaseURL: "https://api.deepseek.com/v1", APIKeyEnv: "DEEPSEEK_API_KEY"},
		[]string{"deepseek"}, "deepseek-chat"},
	{Builtin{Name: "moonshot", Dialect: "openai", BaseURL: "https://api.moonshot.cn/v1", APIKeyEnv: "MOONSHOT_API_KEY"},
		[]string{"kimi", "moonshot"}, "kimi-k3.1-pro"},
	{Builtin{Name: "ollama", Dialect: "openai", BaseURL: "http://localhost:11434/v1"}, nil, ""},
}

// LookupBuiltin looks up an exact provider name.
func LookupBuiltin(name string) (Builtin, bool) {
	for _, p := range builtins {
		if p.Name == name {
			return p.Builtin, true
		}
	}
	return Builtin{}, false
}

// GuessBuiltin infers the provider of an unqualified model by its prefix.
// It returns the zero value when no prefix matches.
func GuessBuiltin(name string) Builtin {
	name = strings.ToLower(name)
	for _, p := range builtins {
		for _, prefix := range p.prefixes {
			if strings.HasPrefix(name, prefix) {
				return p.Builtin
			}
		}
	}
	return Builtin{}
}

// DefaultModel returns the first built-in model with a configured key,
// or the empty string when no key is set.
func DefaultModel(env func(string) string) string {
	for _, p := range builtins {
		if p.defaultModel != "" && env(p.APIKeyEnv) != "" {
			return p.defaultModel
		}
	}
	return ""
}
