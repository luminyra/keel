package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/mcp"
	"github.com/luminyra/keel/project"
	"github.com/luminyra/keel/sandbox"
	"github.com/luminyra/keel/tools"
	"github.com/luminyra/toll"
)

// options are the command-line flags.
type options struct {
	print        bool
	output       string
	model        string
	mode         string
	resume       string
	session      string
	cont         bool
	cwd          string
	maxTurns     int
	maxCost      string
	allow, deny  listFlag
	sandbox      string
	trust        bool
	noMCP        bool
	appendSystem string
	approve      string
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
	ref := a.opts.model
	if ref == "" {
		ref = a.env("KEEL_MODEL")
	}
	if ref == "" {
		ref = cfg.Model
	}
	if ref == "" {
		ref = defaultModel(a.env)
	}
	m, err := a.newModel(ref)
	if err != nil {
		return err
	}

	modeName := a.opts.mode
	if modeName == "" {
		modeName = cfg.Permissions.Mode
	}
	mode, err := keel.ParseMode(modeName)
	if err != nil {
		return err
	}
	cfg.Permissions.Allow = append(cfg.Permissions.Allow, a.opts.allow...)
	cfg.Permissions.Deny = append(cfg.Permissions.Deny, a.opts.deny...)
	rules, err := cfg.rules()
	if err != nil {
		return err
	}
	effort, err := reasoning(cfg.Reasoning)
	if err != nil {
		return err
	}

	sessions := cfg.Sessions
	if sessions == "" {
		sessions = filepath.Join(a.keelHome, "sessions")
	}
	sessions = filepath.Join(sessions, slug(a.root))
	a.store = keel.NewFileStore(sessions)

	a.checkpoints = tools.NewCheckpoints(filepath.Join(a.keelHome, "checkpoints"))
	files := tools.Options{Dir: dir, Checkpoints: a.checkpoints}
	var ts []keel.Tool
	ts = append(ts, tools.Files(files)...)
	patch := cfg.ApplyPatch
	if patch == nil {
		// GPT models are trained on apply_patch.
		d := m.Info().Dialect
		patch = new(d == "openai" || d == "responses")
	}
	if *patch {
		ts = append(ts, tools.ApplyPatch(files))
	}
	ts = append(ts, tools.TodoWrite())
	bash := tools.BashOptions{Dir: dir}
	sbMode := a.opts.sandbox
	if sbMode == "" {
		sbMode = cfg.Sandbox.Mode
	}
	if sbMode != "" && sbMode != "off" {
		sm, err := sandbox.ParseMode(sbMode)
		if err != nil {
			return err
		}
		if _, ok := sandbox.Available(); !ok && sm != sandbox.FullAccess {
			return fmt.Errorf("sandbox %s requested, but this system has no sandbox (sandbox-exec or bwrap)", sbMode)
		}
		bash.Sandbox = &sandbox.Policy{Mode: sm, Network: cfg.Sandbox.Network, Domains: cfg.Sandbox.Domains, Writable: cfg.Sandbox.Writable}
		bash.Strict = cfg.Sandbox.Strict
	}
	ts = append(ts, tools.Shell(bash)...)
	a.closers = append(a.closers, func() error { tools.StopBackgroundShells(); return nil })
	ts = append(ts, tools.WebFetch(tools.WebOptions{}))

	docs, derr := project.Instructions(dir, project.InstructionOptions{})
	if derr != nil {
		a.warn("instructions: %v", derr)
	}
	skills, serr := project.Skills(project.DefaultSkillDirs(dir)...)
	if serr != nil {
		a.warn("skills: %v", serr)
	}
	if len(skills) > 0 {
		ts = append(ts, project.SkillTool(skills))
	}

	appendText := strings.TrimSpace(cfg.SystemAppend + "\n\n" + a.opts.appendSystem)
	if !a.opts.noMCP {
		if servers := cfg.mcpServers(a.env); len(servers) > 0 {
			mts, clients, closeAll, errs := mcp.ConnectAll(a.ctx, servers)
			a.closers = append(a.closers, closeAll)
			for name, err := range errs {
				a.warn("MCP server %s: %v", name, err)
			}
			ts = append(ts, mts...)
			for _, c := range clients {
				if ins := strings.TrimSpace(c.Instructions()); ins != "" {
					appendText += "\n\n<mcp-server name=\"" + c.ServerInfo().Name + "\">\n" + ins + "\n</mcp-server>"
				}
			}
		}
	}

	subagents := []keel.Subagent{keel.GeneralPurpose}
	names := make([]string, 0, len(cfg.Agents))
	for n := range cfg.Agents {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		ac := cfg.Agents[n]
		sa := keel.Subagent{Name: n, Description: ac.Description, System: ac.System, Tools: ac.Tools, MaxTurns: ac.MaxTurns}
		if ac.Model != "" {
			if sa.Model, err = a.newModel(ac.Model); err != nil {
				return fmt.Errorf("agent %s: %w", n, err)
			}
		}
		subagents = append(subagents, sa)
	}
	ts = append(ts, keel.TaskTool(subagents...))

	toolNames := make([]string, len(ts))
	for i, t := range ts {
		toolNames[i] = t.Spec().Name
	}
	system := project.SystemPrompt(project.PromptOptions{Dir: dir, Append: strings.TrimSpace(appendText), Docs: docs, Skills: skills, ToolNames: toolNames})

	hooks, err := newCommandHooks(cfg.Hooks, dir, func(id string) string { return filepath.Join(sessions, id+".jsonl") })
	if err != nil {
		return err
	}
	maxTurns := cfg.MaxTurns
	if a.opts.maxTurns > 0 {
		maxTurns = a.opts.maxTurns
	}
	prices, err := cfg.catalog(a.keelHome)
	if err != nil {
		return err
	}
	var maxCost toll.Amount
	if limit := orDefault(a.opts.maxCost, cfg.MaxCost); limit != "" {
		if maxCost, err = toll.ParseAmount(limit); err != nil {
			return fmt.Errorf("max cost %q: %w", limit, err)
		}
		if prices == nil {
			a.warn("max cost $%s has no effect: no prices are configured", maxCost)
		}
	}
	a.agent = &keel.Agent{
		Model:     m,
		Resolve:   a.newModel,
		System:    system,
		Tools:     ts,
		Policy:    keel.Policy{Mode: mode, Rules: rules},
		Hooks:     hooks.hooks(),
		Store:     a.store,
		Dir:       dir,
		MaxTurns:  maxTurns,
		Prices:    prices,
		MaxCost:   maxCost,
		Reasoning: effort,
		Compaction: keel.CompactionConfig{Disabled: cfg.Compaction.Disabled, Reserve: cfg.Compaction.Reserve,
			KeepRecent: cfg.Compaction.KeepRecent},
	}
	return nil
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
