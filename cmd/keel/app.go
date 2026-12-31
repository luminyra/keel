package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/amber"
	"github.com/luminyra/keel"
	"github.com/luminyra/keel/mcp"
	"github.com/luminyra/keel/memory"
	"github.com/luminyra/keel/project"
	"github.com/luminyra/keel/sandbox"
	"github.com/luminyra/keel/tools"
	"github.com/luminyra/toll"
)

// options are the command-line flags.
type options struct {
	print         bool
	output        string
	model         string
	mode          string
	resume        string
	session       string
	cont          bool
	cwd           string
	maxTurns      int
	maxCost       string
	allow, deny   listFlag
	allowInternal listFlag
	allowImports  listFlag
	sandbox       string
	trust         bool
	noMCP         bool
	appendSystem  string
	approve       string
	memory        string
}

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// app is one invocation of the command.
type app struct {
	ctx      context.Context
	env      func(string) string
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	keelHome string
	dir      string
	root     string
	cfg      Config
	opts     options
	agent    *keel.Agent
	store    *keel.FileStore
	// checkpoints keeps file contents for /undo.
	checkpoints *tools.Checkpoints
	closers     []func() error
	// newModel builds a model from a reference; tests replace it.
	newModel func(ref string) (keel.Model, error)
	client   *http.Client
	// memory is nil when it is off.
	memory *memory.Memory
	// onMemory, when set, is told of what is otherwise noted.
	onMemory func(rpcLearned)
	// reviewed is what /memories last listed as pending.
	reviewed []amber.Candidate
	noteMu   sync.Mutex
	notes    []string
}

func (a *app) close() {
	for _, c := range slices.Backward(a.closers) {
		_ = c()
	}
}

func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.stderr, "keel: "+format+"\n", args...)
}

// setup reads the configuration and builds the agent.
func (a *app) setup() error {
	if err := a.configure(); err != nil {
		return err
	}
	m, err := a.newModel(a.modelRef())
	if err != nil {
		return err
	}
	policy, err := a.policy()
	if err != nil {
		return err
	}
	effort, err := reasoning(a.cfg.Reasoning)
	if err != nil {
		return err
	}
	sessions := filepath.Join(orDefault(a.cfg.Sessions, filepath.Join(a.keelHome, "sessions")), slug(a.root))
	a.store = keel.NewFileStore(sessions)

	ts, err := a.localTools(m.Info().Dialect)
	if err != nil {
		return err
	}
	imports, err := a.allowImports()
	if err != nil {
		return err
	}
	docs, skills := a.projectFiles(policy.ReadDenied(a.dir), imports)
	if len(skills) > 0 {
		ts = append(ts, project.SkillTool(skills))
	}
	if err := a.openMemory(); err != nil {
		return err
	}
	if a.memory != nil {
		ts = append(ts, a.memory.Tools()...)
	}
	mcpTools, mcpPrompt := a.connectMCP()
	ts = append(ts, mcpTools...)
	subagents, err := a.subagents()
	if err != nil {
		return err
	}
	ts = append(ts, keel.TaskTool(subagents...))

	toolNames := make([]string, len(ts))
	for i, t := range ts {
		toolNames[i] = t.Spec().Name
	}
	a.checkRuleTools(policy.Rules, toolNames)
	appendText := strings.TrimSpace(strings.TrimSpace(a.cfg.SystemAppend+"\n\n"+a.opts.appendSystem) + mcpPrompt)
	system := project.SystemPrompt(project.PromptOptions{Dir: a.dir, Append: appendText, Docs: docs, Skills: skills, ToolNames: toolNames})

	hooks, err := newCommandHooks(a.cfg.Hooks, a.dir, func(id string) string { return filepath.Join(sessions, id+".jsonl") })
	if err != nil {
		return err
	}
	agentHooks := hooks.hooks()
	if a.memory != nil {
		mh := a.memory.Hooks()
		agentHooks.Prompt = append(agentHooks.Prompt, mh.Prompt...)
		agentHooks.Stop = append(agentHooks.Stop, mh.Stop...)
	}
	prices, maxCost, err := a.costs()
	if err != nil {
		return err
	}
	maxTurns := a.cfg.MaxTurns
	if a.opts.maxTurns > 0 {
		maxTurns = a.opts.maxTurns
	}
	a.agent = &keel.Agent{
		Model:     m,
		Resolve:   a.newModel,
		System:    system,
		Tools:     ts,
		Policy:    policy,
		Hooks:     agentHooks,
		Store:     a.store,
		Dir:       a.dir,
		MaxTurns:  maxTurns,
		Prices:    prices,
		MaxCost:   maxCost,
		Reasoning: effort,
		Compaction: keel.CompactionConfig{Disabled: a.cfg.Compaction.Disabled, Reserve: a.cfg.Compaction.Reserve,
			KeepRecent: a.cfg.Compaction.KeepRecent},
	}
	return nil
}

// configure finds the project and reads the configuration for it.
func (a *app) configure() error {
	dir := a.opts.cwd
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return err
		}
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	a.dir = dir
	a.root = project.Root(dir, project.DefaultMarkers)
	cfg, notes, err := loadConfig(a.keelHome, a.root, a.opts.trust)
	if err != nil {
		return err
	}
	for _, n := range notes {
		a.warn("%s", n)
	}
	a.cfg = cfg
	if a.newModel == nil {
		a.newModel = func(ref string) (keel.Model, error) { return resolveModel(a.cfg, ref, a.env, a.client) }
	}
	return nil
}

// modelRef names the model to use: that of --model, KEEL_MODEL, the
// configuration, or the first provider with a key.
func (a *app) modelRef() string {
	if ref := cmp.Or(a.opts.model, a.env("KEEL_MODEL"), a.cfg.Model); ref != "" {
		return ref
	}
	return defaultModel(a.env)
}

// policy combines the configured permissions with those of the flags.
func (a *app) policy() (keel.Policy, error) {
	mode, err := keel.ParseMode(orDefault(a.opts.mode, a.cfg.Permissions.Mode))
	if err != nil {
		return keel.Policy{}, err
	}
	cfg := a.cfg
	cfg.Permissions.Allow = append(cfg.Permissions.Allow, a.opts.allow...)
	cfg.Permissions.Deny = append(cfg.Permissions.Deny, a.opts.deny...)
	rules, err := cfg.rules()
	if err != nil {
		return keel.Policy{}, err
	}
	return keel.Policy{Mode: mode, Rules: rules}, nil
}

// checkRuleTools warns about rules for tools that do not exist. They may be
// tools of an MCP server that is not there now, so it is not an error.
func (a *app) checkRuleTools(rules []keel.Rule, names []string) {
	// Tools that depend on the model or the project.
	names = append(slices.Clone(names), "apply_patch", "Skill", "Remember", "Recall", "Forget", "WriteHandoff", "TakeHandoff")
	for _, r := range rules {
		prefix, wild := strings.CutSuffix(r.Tool, "*")
		if strings.HasPrefix(r.Tool, "mcp__") || slices.ContainsFunc(names, func(n string) bool {
			return n == r.Tool || wild && strings.HasPrefix(n, prefix)
		}) {
			continue
		}
		hint := ""
		if i := slices.IndexFunc(names, func(n string) bool { return strings.EqualFold(n, r.Tool) }); i >= 0 {
			hint = "; did you mean " + names[i] + "?"
		}
		a.warn("the %s rule %q has no effect: there is no tool named %q%s", r.Effect, r, r.Tool, hint)
	}
}

// localTools returns the file, todo, shell and web tools for a model that
// speaks dialect.
func (a *app) localTools(dialect string) ([]keel.Tool, error) {
	bash, err := a.bashOptions()
	if err != nil {
		return nil, err
	}
	a.checkpoints = tools.NewCheckpoints(filepath.Join(a.keelHome, "checkpoints"))
	files := tools.Options{Dir: a.dir, Checkpoints: a.checkpoints, Sandbox: bash.Sandbox}
	ts := tools.Files(files)
	// GPT models are trained on apply_patch.
	patch := dialect == "openai" || dialect == "responses"
	if a.cfg.ApplyPatch != nil {
		patch = *a.cfg.ApplyPatch
	}
	if patch {
		ts = append(ts, tools.ApplyPatch(files))
	}
	ts = append(ts, tools.TodoWrite())
	ts = append(ts, tools.Shell(bash)...)
	a.closers = append(a.closers, func() error { tools.StopBackgroundShells(); return nil })
	web := tools.WebOptions{AllowInternal: slices.Concat(a.cfg.Web.AllowInternal, a.opts.allowInternal)}
	if err := web.Validate(); err != nil {
		return nil, err
	}
	return append(ts, tools.WebFetch(web)), nil
}

// bashOptions confines the shell to the configured sandbox, by default one
// that writes only to the workspace. It fails when the system has none, so
// that commands run unconfined only where the user said so.
func (a *app) bashOptions() (tools.BashOptions, error) {
	bash := tools.BashOptions{Dir: a.dir}
	sb := a.cfg.Sandbox
	name := orDefault(orDefault(a.opts.sandbox, sb.Mode), string(sandbox.WorkspaceWrite))
	if name == "off" {
		if len(sb.DenyRead) > 0 {
			return bash, errors.New("sandbox.deny_read needs a sandbox: set sandbox.mode or --sandbox to read-only or workspace-write, not off")
		}
		return bash, nil
	}
	mode, err := sandbox.ParseMode(name)
	if err != nil {
		return bash, err
	}
	bash.Sandbox = &sandbox.Policy{Mode: mode, Network: sb.Network, Domains: sb.Domains, Writable: sb.Writable, DenyRead: sb.DenyRead}
	// Say now what every command would fail with.
	if _, err := sandbox.Command(a.ctx, sandbox.Policy{Mode: mode, Writable: sb.Writable, DenyRead: sb.DenyRead}, a.dir, []string{"true"}); errors.Is(err, sandbox.ErrUnavailable) {
		return bash, fmt.Errorf("commands run in a sandbox (%s), but this system has none that works: on Linux install bubblewrap and allow unprivileged user namespaces; "+
			"to run commands without a sandbox, with all your permissions, pass --sandbox off or set mode = \"off\" under [sandbox] in %s",
			name, filepath.Join(a.keelHome, "config.toml"))
	} else if err != nil {
		return bash, err
	}
	bash.Strict = sb.Strict
	return bash, nil
}

// allowImports returns what the project's instruction files and skills may
// load from outside the project, by the user's configuration and the flags.
func (a *app) allowImports() ([]string, error) {
	var out []string
	for _, p := range a.cfg.AllowImports {
		if p != "~" && !strings.HasPrefix(p, "~/") && !filepath.IsAbs(p) {
			return nil, fmt.Errorf("allow_imports: %q must be absolute or start with ~/", p)
		}
		out = append(out, p)
	}
	for _, p := range a.opts.allowImports {
		if p != "~" && !strings.HasPrefix(p, "~/") {
			abs, err := filepath.Abs(p)
			if err != nil {
				return nil, err
			}
			p = abs
		}
		out = append(out, p)
	}
	return out, nil
}

// projectFiles reads the instruction files and skills. Files that cannot
// be read, that denied reports, or that are outside the project and not in
// allowImports, though its instructions or skills lead there, are left out
// with a warning.
func (a *app) projectFiles(denied func(path string) bool, allowImports []string) ([]project.Doc, []project.Skill) {
	told := map[string]bool{}
	skip := func(p string) bool {
		if denied == nil || !denied(p) {
			return false
		}
		if !told[p] {
			told[p] = true
			a.warn("the permission rules deny reading %s; it is left out of the prompt", p)
		}
		return true
	}
	var refused []string
	docs, err := project.Instructions(a.dir, project.InstructionOptions{Skip: skip, AllowImports: allowImports,
		Refused: func(p, by string) {
			s := fmt.Sprintf("%q", p)
			if by != "" {
				s += fmt.Sprintf(" (imported by %q)", by)
			}
			refused = append(refused, s)
		}})
	if err != nil {
		a.warn("instructions: %v", err)
	}
	skills, err := project.Skills(a.dir, project.SkillOptions{Skip: skip, AllowImports: allowImports,
		Refused: func(p string) { refused = append(refused, fmt.Sprintf("%q", p)) }})
	if err != nil {
		a.warn("skills: %v", err)
	}
	if len(refused) > 0 {
		a.warn("left out, as the project's instructions or skills lead outside the project: %s; to load such files, pass --allow-import with the file or a directory, or add it to allow_imports in %s",
			strings.Join(refused, ", "), filepath.Join(a.keelHome, "config.toml"))
	}
	return docs, skills
}

// connectMCP connects to the configured MCP servers and returns their tools
// and their instructions for the system prompt. A server that cannot be
// reached is left out with a warning.
func (a *app) connectMCP() (ts []keel.Tool, prompt string) {
	if a.opts.noMCP {
		return nil, ""
	}
	servers := a.cfg.mcpServers(a.env)
	if len(servers) == 0 {
		return nil, ""
	}
	ts, clients, closeAll, errs := mcp.ConnectAll(a.ctx, servers)
	a.closers = append(a.closers, closeAll)
	for name, err := range errs {
		a.warn("MCP server %s: %v", name, err)
	}
	for _, c := range clients {
		if ins := strings.TrimSpace(c.Instructions()); ins != "" {
			prompt += "\n\n<mcp-server name=\"" + c.ServerInfo().Name + "\">\n" + ins + "\n</mcp-server>"
		}
	}
	return ts, prompt
}

// subagents returns the general-purpose subagent and the configured ones in
// order of their names.
func (a *app) subagents() ([]keel.Subagent, error) {
	out := []keel.Subagent{keel.GeneralPurpose}
	for _, n := range slices.Sorted(maps.Keys(a.cfg.Agents)) {
		ac := a.cfg.Agents[n]
		sa := keel.Subagent{Name: n, Description: ac.Description, System: ac.System, Tools: ac.Tools, MaxTurns: ac.MaxTurns}
		if ac.Model != "" {
			var err error
			if sa.Model, err = a.newModel(ac.Model); err != nil {
				return nil, fmt.Errorf("agent %s: %w", n, err)
			}
		}
		out = append(out, sa)
	}
	return out, nil
}

// costs returns the configured prices and the most a run may spend.
func (a *app) costs() (prices *toll.Catalog, limit toll.Amount, err error) {
	if prices, err = a.cfg.catalog(a.keelHome); err != nil {
		return nil, 0, err
	}
	if s := orDefault(a.opts.maxCost, a.cfg.MaxCost); s != "" {
		if limit, err = toll.ParseAmount(s); err != nil {
			return nil, 0, fmt.Errorf("max cost %q: %w", s, err)
		}
		if prices == nil {
			a.warn("max cost $%s has no effect: no prices are configured", limit)
		}
	}
	return prices, limit, nil
}

// openSession opens the session the flags ask for: --resume, --session,
// --continue (the most recent), or a new one.
func (a *app) openSession() (*keel.Session, error) {
	id := a.opts.resume
	if id == "" {
		id = a.opts.session
	}
	if id == "" && a.opts.cont {
		infos, err := a.store.List(a.ctx)
		if err != nil {
			return nil, err
		}
		if len(infos) == 0 {
			return nil, errors.New("no session to continue in this project")
		}
		id = infos[0].ID
	}
	if a.opts.resume != "" {
		if es, err := a.store.Load(a.ctx, id); err != nil {
			return nil, err
		} else if len(es) == 0 {
			return nil, fmt.Errorf("no session %s in this project", id)
		}
	}
	if id == "" {
		id = newSessionID()
	}
	return a.agent.Open(a.ctx, id)
}

func newSessionID() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

var slugUnsafe = regexp.MustCompile(`[^A-Za-z0-9]+`)

// slug names the session directory of a project, as Claude Code does.
func slug(dir string) string {
	s := strings.Trim(slugUnsafe.ReplaceAllString(dir, "-"), "-")
	if len(s) > 100 {
		sum := sha256.Sum256([]byte(dir))
		s = s[len(s)-80:] + "-" + hex.EncodeToString(sum[:6])
	}
	if s == "" {
		s = "root"
	}
	return s
}
