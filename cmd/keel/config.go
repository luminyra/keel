package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/codec/toml"
	"github.com/luminyra/keel"
	"github.com/luminyra/keel/mcp"
	"github.com/luminyra/keel/model"
	"github.com/luminyra/loom"
	"github.com/luminyra/toll"
)

// Config is the content of ~/.keel/config.toml, merged with a trusted
// project's .keel/config.toml.
type Config struct {
	// Model is the default model: a key of Models, or a model name such as
	// "claude-sonnet-5-5", optionally prefixed with a provider name
	// ("deepseek/deepseek-chat").
	Model       string                    `toml:"model"`
	Providers   map[string]ProviderConfig `toml:"providers"`
	Models      map[string]ModelConfig    `toml:"models"`
	Permissions PermissionConfig          `toml:"permissions"`
	Sandbox     SandboxConfig             `toml:"sandbox"`
	Web         WebConfig                 `toml:"web"`
	MCP         map[string]MCPConfig      `toml:"mcp"`
	Hooks       HooksConfig               `toml:"hooks"`
	Agents      map[string]AgentConfig    `toml:"agents"`
	Compaction  CompactionConfig          `toml:"compaction"`
	Memory      MemoryConfig              `toml:"memory"`
	// MaxTurns limits each run. Zero is unlimited.
	MaxTurns int `toml:"max_turns"`
	// MaxCost is the most one run may spend, in dollars, such as "2.50".
	// It needs prices for the model.
	MaxCost string `toml:"max_cost"`
	// Prices are model prices in dollars per million tokens, by model name
	// or * pattern. They take precedence over PricesFile.
	Prices map[string]PriceConfig `toml:"prices"`
	// ApplyPatch offers the apply_patch tool. Unset offers it to models
	// of the OpenAI dialects, which are trained on it.
	ApplyPatch *bool `toml:"apply_patch"`
	// PricesFile is a LiteLLM model_prices_and_context_window.json to read
	// prices from.
	PricesFile string `toml:"prices_file"`
	// Reasoning is the thinking effort: low, medium or high. Empty leaves
	// the model's default.
	Reasoning string `toml:"reasoning"`
	// SystemAppend is added to the system prompt.
	SystemAppend string `toml:"system_append"`
	// Sessions is the directory for session logs; default ~/.keel/sessions.
	Sessions string `toml:"sessions"`
	// Trusted lists project directories whose .keel/config.toml is read.
	// A project config can run commands through hooks and MCP servers, so
	// it is ignored until trusted. Only the user config may set it.
	Trusted []string `toml:"trusted"`
	// AllowImports lists files and directories outside the project that
	// its instruction files may import with @path and its skills may link
	// to, each absolute or beneath ~/. Only the user config may set it.
	AllowImports []string `toml:"allow_imports"`
}

// PriceConfig is a model's price in dollars per million tokens.
type PriceConfig struct {
	Input        string `toml:"input"`
	Output       string `toml:"output"`
	CacheRead    string `toml:"cache_read"`
	CacheWrite   string `toml:"cache_write"`
	CacheWrite1h string `toml:"cache_write_1h"`
}

// ProviderConfig is an API endpoint.
type ProviderConfig struct {
	// Dialect is anthropic, openai (Chat Completions), responses or gemini.
	Dialect string `toml:"dialect"`
	BaseURL string `toml:"base_url"`
	// APIKeyEnv names the environment variable that holds the key.
	APIKeyEnv string            `toml:"api_key_env"`
	Headers   map[string]string `toml:"headers"`
}

// ModelConfig is a model alias.
type ModelConfig struct {
	Provider  string `toml:"provider"`
	Name      string `toml:"name"`
	Window    int    `toml:"window"`
	MaxOutput int    `toml:"max_output"`
	Images    *bool  `toml:"images"`
}

// PermissionConfig holds the permission mode and rules.
type PermissionConfig struct {
	Mode  string   `toml:"mode"`
	Allow []string `toml:"allow"`
	Ask   []string `toml:"ask"`
	Deny  []string `toml:"deny"`
}

// SandboxConfig confines Bash commands.
type SandboxConfig struct {
	// Mode is off (default), read-only, workspace-write or full-access.
	Mode    string `toml:"mode"`
	Network bool   `toml:"network"`
	// Domains are the hosts commands may reach through keel's filtering
	// proxy when network is false, such as "proxy.golang.org" or
	// "*.npmjs.org".
	Domains  []string `toml:"domains"`
	Writable []string `toml:"writable"`
	// DenyRead are files and directories that commands cannot read or
	// change, relative to the working directory or absolute; not patterns.
	DenyRead []string `toml:"deny_read"`
	// Strict never lets the model ask to run a command outside the
	// sandbox.
	Strict bool `toml:"strict"`
}

// WebConfig configures WebFetch.
type WebConfig struct {
	// AllowInternal are the internal hosts, addresses and networks it may
	// fetch from, such as "localhost" or "10.0.0.0/8". By default it
	// refuses all of them.
	AllowInternal []string `toml:"allow_internal"`
}

// MCPConfig is an MCP server: a command for stdio or a URL.
type MCPConfig struct {
	Command  string            `toml:"command"`
	Args     []string          `toml:"args"`
	Env      map[string]string `toml:"env"`
	URL      string            `toml:"url"`
	Headers  map[string]string `toml:"headers"`
	Timeout  time.Duration     `toml:"timeout"`
	Disabled bool              `toml:"disabled"`
}

// HooksConfig lists command hooks by event, in Claude Code's contract.
type HooksConfig struct {
	PreToolUse       []HookConfig `toml:"pre_tool_use"`
	PostToolUse      []HookConfig `toml:"post_tool_use"`
	UserPromptSubmit []HookConfig `toml:"user_prompt_submit"`
	Stop             []HookConfig `toml:"stop"`
}

// HookConfig is one command hook.
type HookConfig struct {
	// Matcher selects tools: empty or "*" for all, "Edit|Write" for a list,
	// otherwise a regular expression.
	Matcher string        `toml:"matcher"`
	Command string        `toml:"command"`
	Timeout time.Duration `toml:"timeout"`
}

// AgentConfig is a subagent for the Task tool.
type AgentConfig struct {
	Description string   `toml:"description"`
	System      string   `toml:"system"`
	Tools       []string `toml:"tools"`
	Model       string   `toml:"model"`
	MaxTurns    int      `toml:"max_turns"`
}

// CompactionConfig tunes automatic compaction.
type CompactionConfig struct {
	Disabled   bool `toml:"disabled"`
	Reserve    int  `toml:"reserve"`
	KeepRecent int  `toml:"keep_recent"`
}

// home returns the keel home directory: $KEEL_HOME or ~/.keel.
func home(env func(string) string) string {
	if h := env("KEEL_HOME"); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".keel")
	}
	return ".keel"
}

// loadConfig reads the user config and, when the project is trusted, the
// project config. notes collects warnings for the user.
func loadConfig(keelHome, root string, trust bool) (cfg Config, notes []string, err error) {
	userFile := filepath.Join(keelHome, "config.toml")
	if err := readTOML(userFile, &cfg); err != nil {
		return cfg, nil, err
	}
	projectFile := filepath.Join(root, ".keel", "config.toml")
	if _, err := os.Stat(projectFile); err != nil {
		return cfg, nil, nil
	}
	if !trust && !slices.ContainsFunc(cfg.Trusted, func(p string) bool { return samePath(p, root) }) {
		return cfg, []string{fmt.Sprintf("ignoring %s: the project is not trusted (pass --trust or add it to trusted in %s)",
			projectFile, userFile)}, nil
	}
	var p Config
	if err := readTOML(projectFile, &p); err != nil {
		return cfg, nil, err
	}
	merge(&cfg, p)
	if len(p.AllowImports) > 0 && !samePath(projectFile, userFile) {
		notes = append(notes, fmt.Sprintf("ignoring allow_imports in %s: only %s may set it", projectFile, userFile))
	}
	return cfg, notes, nil
}

func samePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

func readTOML(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := toml.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// merge lays a project config over the user config: values it sets win,
// maps are merged and permission rules, hooks, the sandbox's deny_read and
// the web's allow_internal are added.
func merge(c *Config, p Config) {
	if p.Model != "" {
		c.Model = p.Model
	}
	c.Providers = mergeMap(c.Providers, p.Providers)
	c.Models = mergeMap(c.Models, p.Models)
	c.MCP = mergeMap(c.MCP, p.MCP)
	c.Agents = mergeMap(c.Agents, p.Agents)
	if p.Permissions.Mode != "" {
		c.Permissions.Mode = p.Permissions.Mode
	}
	c.Permissions.Allow = append(c.Permissions.Allow, p.Permissions.Allow...)
	c.Permissions.Ask = append(c.Permissions.Ask, p.Permissions.Ask...)
	c.Permissions.Deny = append(c.Permissions.Deny, p.Permissions.Deny...)
	denyRead := append(c.Sandbox.DenyRead, p.Sandbox.DenyRead...)
	if p.Sandbox.Mode != "" {
		c.Sandbox = p.Sandbox
	}
	c.Sandbox.DenyRead = denyRead
	c.Web.AllowInternal = append(c.Web.AllowInternal, p.Web.AllowInternal...)
	c.Hooks.PreToolUse = append(c.Hooks.PreToolUse, p.Hooks.PreToolUse...)
	c.Hooks.PostToolUse = append(c.Hooks.PostToolUse, p.Hooks.PostToolUse...)
	c.Hooks.UserPromptSubmit = append(c.Hooks.UserPromptSubmit, p.Hooks.UserPromptSubmit...)
	c.Hooks.Stop = append(c.Hooks.Stop, p.Hooks.Stop...)
	if p.MaxTurns != 0 {
		c.MaxTurns = p.MaxTurns
	}
	if p.MaxCost != "" {
		c.MaxCost = p.MaxCost
	}
	c.Prices = mergeMap(c.Prices, p.Prices)
	if p.PricesFile != "" {
		c.PricesFile = p.PricesFile
	}
	if p.ApplyPatch != nil {
		c.ApplyPatch = p.ApplyPatch
	}
	if p.Reasoning != "" {
		c.Reasoning = p.Reasoning
	}
	if p.SystemAppend != "" {
		c.SystemAppend = strings.TrimSpace(c.SystemAppend + "\n\n" + p.SystemAppend)
	}
	if p.Compaction != (CompactionConfig{}) {
		c.Compaction = p.Compaction
	}
	c.Memory = MemoryConfig{Mode: cmp.Or(p.Memory.Mode, c.Memory.Mode), Model: cmp.Or(p.Memory.Model, c.Memory.Model),
		Review: c.Memory.Review || p.Memory.Review, Project: cmp.Or(p.Memory.Project, c.Memory.Project),
		Embeddings: cmp.Or(p.Memory.Embeddings, c.Memory.Embeddings), Budget: cmp.Or(p.Memory.Budget, c.Memory.Budget),
		File: cmp.Or(p.Memory.File, c.Memory.File)}
}

func mergeMap[V any](a, b map[string]V) map[string]V {
	if len(b) == 0 {
		return a
	}
	if a == nil {
		a = map[string]V{}
	}
	for k, v := range b {
		a[k] = v
	}
	return a
}

// provider is a provider available without configuration.
type provider struct {
	name string
	ProviderConfig
	// baseURLEnv names the variable that points the provider at a gateway.
	baseURLEnv string
	// prefixes are how the names of its models start.
	prefixes []string
	// defaultModel is used when no model is configured and the key is set.
	defaultModel string
}

// builtinProviders is ordered: the first provider whose key is set gives
// the default model.
var builtinProviders = []provider{
	{"anthropic", ProviderConfig{Dialect: "anthropic", APIKeyEnv: "ANTHROPIC_API_KEY"}, "ANTHROPIC_BASE_URL",
		[]string{"claude"}, "claude-sonnet-5-5"},
	{"openai", ProviderConfig{Dialect: "responses", APIKeyEnv: "OPENAI_API_KEY"}, "OPENAI_BASE_URL",
		[]string{"gpt", "o3", "o4", "codex"}, "gpt-5"},
	{"gemini", ProviderConfig{Dialect: "gemini", APIKeyEnv: "GEMINI_API_KEY"}, "",
		[]string{"gemini"}, "gemini-2.5-pro"},
	{"deepseek", ProviderConfig{Dialect: "openai", BaseURL: "https://api.deepseek.com/v1", APIKeyEnv: "DEEPSEEK_API_KEY"}, "",
		[]string{"deepseek"}, "deepseek-chat"},
	{"moonshot", ProviderConfig{Dialect: "openai", BaseURL: "https://api.moonshot.cn/v1", APIKeyEnv: "MOONSHOT_API_KEY"}, "",
		[]string{"kimi", "moonshot"}, "kimi-k3.1-pro"},
	{"ollama", ProviderConfig{Dialect: "openai", BaseURL: "http://localhost:11434/v1"}, "", nil, ""},
}

// builtinProvider returns the built-in provider called name.
func builtinProvider(name string) (p provider, ok bool) {
	i := slices.IndexFunc(builtinProviders, func(p provider) bool { return p.name == name })
	if i < 0 {
		return provider{}, false
	}
	return builtinProviders[i], true
}

// providerFor guesses the provider of a model name.
func providerFor(model string) string {
	model = strings.ToLower(model)
	for _, p := range builtinProviders {
		if slices.ContainsFunc(p.prefixes, func(prefix string) bool { return strings.HasPrefix(model, prefix) }) {
			return p.name
		}
	}
	return ""
}

// defaultModel picks a model when none is configured: that of the first
// provider whose key is set.
func defaultModel(env func(string) string) string {
	for _, p := range builtinProviders {
		if p.defaultModel != "" && env(p.APIKeyEnv) != "" {
			return p.defaultModel
		}
	}
	return ""
}

// resolveModel builds the model named ref, a key of cfg.Models or a model
// name with an optional "provider/" prefix.
func resolveModel(cfg Config, ref string, env func(string) string, client *http.Client) (keel.Model, error) {
	if ref == "" {
		return nil, errors.New("no model configured: set model in ~/.keel/config.toml, pass --model, or set ANTHROPIC_API_KEY")
	}
	mc, ok := cfg.Models[ref]
	if !ok {
		mc = ModelConfig{Name: ref}
		if prov, name, found := strings.Cut(ref, "/"); found {
			_, configured := cfg.Providers[prov]
			if _, builtin := builtinProvider(prov); configured || builtin {
				mc = ModelConfig{Provider: prov, Name: name}
			}
		}
	}
	if mc.Name == "" {
		mc.Name = ref
	}
	if mc.Provider == "" {
		mc.Provider = providerFor(mc.Name)
	}
	// What the configuration leaves out comes from the built-in provider of
	// the same name.
	pc, configured := cfg.Providers[mc.Provider]
	builtin, ok := builtinProvider(mc.Provider)
	if !configured && !ok {
		return nil, fmt.Errorf("model %q: unknown provider %q; configure it under [providers.%s]", ref, mc.Provider, mc.Provider)
	}
	dialectName := cmp.Or(pc.Dialect, builtin.Dialect)
	dialect, ok := model.Dialects[dialectName]
	if !ok {
		return nil, fmt.Errorf("provider %q: unknown dialect %q (anthropic, openai, responses or gemini)", mc.Provider, dialectName)
	}
	key := ""
	if keyEnv := cmp.Or(pc.APIKeyEnv, builtin.APIKeyEnv); keyEnv != "" {
		key = env(keyEnv)
		if key == "" {
			return nil, fmt.Errorf("model %q: the environment variable %s is not set", ref, keyEnv)
		}
	}
	base := cmp.Or(pc.BaseURL, builtin.BaseURL)
	if base == "" && builtin.baseURLEnv != "" {
		base = env(builtin.baseURLEnv)
	}
	p := &model.Provider{Dialect: dialect, BaseURL: base, APIKey: key, Client: client}
	if len(pc.Headers) > 0 {
		p.Header = http.Header{}
		for k, v := range pc.Headers {
			p.Header.Set(k, os.Expand(v, env))
		}
	}
	info := keel.ModelInfo{Name: mc.Name, Window: mc.Window, MaxOutput: mc.MaxOutput}
	if mc.Images != nil {
		info.Images = *mc.Images
	}
	m := model.New(p, info)
	if mc.Images != nil {
		// New fills Images from the known models; an explicit false wins.
		return imagesOverride{m, *mc.Images}, nil
	}
	return m, nil
}

type imagesOverride struct {
	*model.Model
	images bool
}

func (m imagesOverride) Info() keel.ModelInfo {
	i := m.Model.Info()
	i.Images = m.images
	return i
}

func reasoning(effort string) (*loom.Reasoning, error) {
	switch effort {
	case "":
		return nil, nil
	case "off", "none":
		return &loom.Reasoning{Disabled: true}, nil
	case "minimal", "low", "medium", "high", "xhigh", "max":
		return &loom.Reasoning{Effort: effort}, nil
	}
	return nil, fmt.Errorf("unknown reasoning effort %q", effort)
}

func (c Config) rules() ([]keel.Rule, error) {
	var out []keel.Rule
	for _, set := range []struct {
		effect keel.Effect
		rules  []string
	}{{keel.Deny, c.Permissions.Deny}, {keel.Ask, c.Permissions.Ask}, {keel.Allow, c.Permissions.Allow}} {
		for _, s := range set.rules {
			r, err := keel.ParseRule(set.effect, s)
			if err != nil {
				return nil, err
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func (c Config) mcpServers(env func(string) string) []mcp.Server {
	var out []mcp.Server
	names := make([]string, 0, len(c.MCP))
	for n := range c.MCP {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		m := c.MCP[n]
		if m.Disabled {
			continue
		}
		s := mcp.Server{Name: n, Command: m.Command, Args: m.Args, URL: m.URL, Timeout: m.Timeout}
		for k, v := range m.Env {
			s.Env = append(s.Env, k+"="+os.Expand(v, env))
		}
		slices.Sort(s.Env)
		if len(m.Headers) > 0 {
			s.Header = http.Header{}
			for k, v := range m.Headers {
				s.Header.Set(k, os.Expand(v, env))
			}
		}
		out = append(out, s)
	}
	return out
}

// catalog builds the price catalog from the config, or nil when it has no
// prices.
func (c Config) catalog(home string) (*toll.Catalog, error) {
	var entries []toll.Entry
	if c.PricesFile != "" {
		path := c.PricesFile
		if !filepath.IsAbs(path) {
			path = filepath.Join(home, path)
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("prices_file: %w", err)
		}
		defer f.Close()
		imported, _, err := toll.ImportLiteLLM(f)
		if err != nil {
			return nil, fmt.Errorf("prices_file %s: %w", path, err)
		}
		for _, e := range imported {
			if _, overridden := c.Prices[e.Model]; !overridden {
				entries = append(entries, e)
			}
		}
	}
	names := slices.Sorted(maps.Keys(c.Prices))
	for _, name := range names {
		pc := c.Prices[name]
		rates := map[toll.Meter]toll.Rate{}
		for meter, v := range map[toll.Meter]string{
			toll.InputTokens: pc.Input, toll.OutputTokens: pc.Output, toll.CacheReadTokens: pc.CacheRead,
			toll.CacheWrite5mTokens: pc.CacheWrite, toll.CacheWrite1hTokens: pc.CacheWrite1h,
		} {
			if v == "" {
				continue
			}
			r, err := toll.ParseRate(v)
			if err != nil {
				return nil, fmt.Errorf("prices.%s: %w", name, err)
			}
			rates[meter] = r
		}
		entries = append(entries, toll.Entry{Model: name, Price: toll.Price{Rates: rates}})
	}
	if len(entries) == 0 {
		return nil, nil
	}
	return toll.NewCatalog(entries)
}
