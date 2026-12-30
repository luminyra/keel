package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/amber"
	"github.com/luminyra/keel"
	"github.com/luminyra/keel/memory"
	"github.com/luminyra/keel/model"
	_ "modernc.org/sqlite" // amber's driver
)

// MemoryConfig configures the memory that outlives sessions.
type MemoryConfig struct {
	// Mode is off (default), manual (recall and the tools) or auto, which
	// also learns from conversations with requests to a model.
	Mode string `toml:"mode"`
	// Model learns; a small one does. Empty is the session's own.
	Model string `toml:"model"`
	// Review makes everything learned wait for /memories accept.
	Review bool `toml:"review"`
	// Project names the project's memory, so that several checkouts can
	// share it. Empty is the project's path.
	Project string `toml:"project"`
	// Embeddings is an embedding model as provider/model, to find memories
	// by meaning. Its provider gets the text of memories and prompts.
	Embeddings string `toml:"embeddings"`
	// Budget is the most characters of memories to add to a prompt.
	Budget int `toml:"budget"`
	// File is the database; default ~/.keel/memory.db.
	File string `toml:"file"`
}

// memoryUser owns the memories in the user's own database.
const memoryUser = "local"

// openMemory opens the memory if it is on.
func (a *app) openMemory() error {
	c := a.cfg.Memory
	mode := orDefault(a.opts.memory, c.Mode)
	switch mode {
	case "", "off":
		return nil
	case "manual", "auto":
	default:
		return fmt.Errorf("unknown memory mode %q (off, manual or auto)", mode)
	}
	o := memory.Options{User: memoryUser, Manual: mode == "manual", Review: c.Review, Budget: c.Budget,
		OnError: a.memoryFailed,
		OnLearn: func(session string, l memory.Learned) {
			if a.onMemory != nil {
				a.onMemory(rpcLearned{Type: "memory", Session: session, Learned: &l})
				return
			}
			a.note(learnedText(l))
		}}
	if o.Project = c.Project; o.Project == "" {
		o.Project = a.root
		if real, err := filepath.EvalSymlinks(a.root); err == nil {
			o.Project = real
		}
	}
	var err error
	if c.Model != "" {
		if o.Model, err = a.newModel(c.Model); err != nil {
			return fmt.Errorf("memory.model: %w", err)
		}
	}
	var so amber.Options
	if c.Embeddings != "" {
		e, err := embedder(a.cfg, c.Embeddings, a.env, a.client)
		if err != nil {
			return fmt.Errorf("memory.embeddings: %w", err)
		}
		so.Embedder, so.Model = e, c.Embeddings
		so.OnError = func(err error) { a.memoryFailed(fmt.Errorf("memory: searching by words alone: %w", err)) }
	}
	file := orDefault(c.File, filepath.Join(a.keelHome, "memory.db"))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	// SQLite would let others read it.
	f, err := os.OpenFile(file, os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	if o.Store, err = amber.OpenWith(a.ctx, file, so); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	a.closers = append(a.closers, o.Store.Close)
	// Handoffs expire. Failing to free their space is no reason to stop.
	if _, err := o.Store.Purge(a.ctx); err != nil {
		a.memoryFailed(fmt.Errorf("memory: purge: %w", err))
	}
	if a.memory, err = memory.New(o); err != nil {
		return err
	}
	a.closers = append(a.closers, a.finishMemory)
	return nil
}

func (a *app) memoryFailed(err error) {
	if a.onMemory != nil {
		a.onMemory(rpcLearned{Type: "memory", Error: err.Error()})
		return
	}
	a.note("! " + err.Error())
}

// rpcLearned tells an RPC client what happened to the memory.
type rpcLearned struct {
	Type    string          `json:"type"`
	Session string          `json:"session,omitzero"`
	Learned *memory.Learned `json:"learned,omitzero"`
	Error   string          `json:"error,omitzero"`
}

var apiVersion = regexp.MustCompile(`/v\d+[a-z0-9]*$`)

// embedder returns the embedding model ref, a provider/model.
func embedder(cfg Config, ref string, env func(string) string, client *http.Client) (*memory.Embedder, error) {
	name, id, ok := strings.Cut(ref, "/")
	if !ok || id == "" {
		return nil, fmt.Errorf("%q is not of the form provider/model", ref)
	}
	pc, configured := cfg.Providers[name]
	builtin, known := model.LookupBuiltin(name)
	if !configured && !known {
		return nil, fmt.Errorf("unknown provider %q", name)
	}
	if d := cmp.Or(pc.Dialect, builtin.Dialect); d != "openai" && d != "responses" {
		return nil, fmt.Errorf("provider %q has no OpenAI-compatible embeddings", name)
	}
	e := &memory.Embedder{Model: id, Client: client}
	if keyEnv := cmp.Or(pc.APIKeyEnv, builtin.APIKeyEnv); keyEnv != "" {
		if e.Key = env(keyEnv); e.Key == "" {
			return nil, fmt.Errorf("the environment variable %s is not set", keyEnv)
		}
	}
	base := cmp.Or(pc.BaseURL, builtin.BaseURL)
	if base == "" && builtin.BaseURLEnv != "" {
		base = env(builtin.BaseURLEnv)
	}
	base = strings.TrimRight(orDefault(base, model.OpenAIBaseURL), "/")
	if !apiVersion.MatchString(base) {
		base += "/v1"
	}
	e.URL = base + "/embeddings"
	if len(pc.Headers) > 0 {
		e.Header = http.Header{}
		for k, v := range pc.Headers {
			e.Header.Set(k, os.Expand(v, env))
		}
	}
	return e, nil
}

// switched learns from session s when the user goes on with next, unless
// next is the same session or what is left of s after an undo.
func (a *app) switched(s, next *keel.Session, undo bool) {
	if !undo && s.ID() != next.ID() {
		a.leave(s)
	}
}

// leave learns from a session that the user leaves, in the background.
func (a *app) leave(s *keel.Session) {
	if a.memory != nil && a.ctx.Err() == nil {
		a.memory.LearnLater(s)
	}
}

// finishMemory waits for what is being learned, unless the user is in a
// hurry: a session that is opened again is learned from then.
func (a *app) finishMemory() error {
	ctx, stop := signal.NotifyContext(a.ctx, os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := a.memory.Wait(ctx)
	for _, n := range a.takeNotes() {
		fmt.Fprintln(a.stderr, n)
	}
	return err
}

// note keeps a line from the background until there is a place for it.
func (a *app) note(line string) {
	a.noteMu.Lock()
	defer a.noteMu.Unlock()
	if !slices.Contains(a.notes, line) {
		a.notes = append(a.notes, line)
	}
}

func (a *app) takeNotes() []string {
	a.noteMu.Lock()
	defer a.noteMu.Unlock()
	n := a.notes
	a.notes = nil
	return n
}

func learnedText(l memory.Learned) string {
	var parts []string
	if len(l.Stored) > 0 {
		parts = append(parts, "remembered "+strings.Join(l.Stored, ", "))
	}
	if len(l.Pending) > 0 {
		parts = append(parts, "to review with /memories: "+strings.Join(l.Pending, ", "))
	}
	return "· " + strings.Join(parts, "; ")
}

const memoriesHelp = `usage: /memories [accept <n> | reject <n> | forget <key> | history <key> | skill <key>]`

// memories runs the /memories command.
func (a *app) memories(arg string) {
	if a.memory == nil {
		fmt.Fprintf(a.stdout, "! memory is off; set mode = \"auto\" under [memory] in %s, or pass --memory auto\n", filepath.Join(a.keelHome, "config.toml"))
		return
	}
	if err := a.runMemories(arg); err != nil {
		switch {
		case errors.Is(err, amber.ErrNotFound):
			err = errors.New("there is no such memory")
		case errors.Is(err, amber.ErrConflict):
			err = errors.New("the memory changed meanwhile; list them again")
		}
		fmt.Fprintf(a.stdout, "! %v\n", err)
	}
}

func (a *app) runMemories(arg string) error {
	verb, name, _ := strings.Cut(arg, " ")
	name = strings.TrimSpace(name)
	switch verb {
	case "":
		return a.listMemories()
	case "accept", "reject":
		// The numbers are those of the last list, whatever came since.
		n, err := strconv.Atoi(name)
		if err != nil || n < 1 || n > len(a.reviewed) {
			return errors.New("give the number of a pending memory, as /memories lists them")
		}
		c := a.reviewed[n-1]
		if verb == "accept" {
			err = a.memory.Accept(a.ctx, c)
		} else {
			err = a.memory.Reject(a.ctx, c)
		}
		if err == nil {
			fmt.Fprintf(a.stdout, "· %sed %s/%s\n", verb, c.Scope.Kind, c.Key)
		}
		return err
	case "forget", "history", "skill":
		if name == "" {
			return errors.New(memoriesHelp)
		}
	default:
		return errors.New(memoriesHelp)
	}
	e, err := a.memory.Find(a.ctx, name)
	if err != nil {
		return err
	}
	switch verb {
	case "forget":
		if err := a.memory.Forget(a.ctx, e); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "· forgot %s/%s\n", e.Scope.Kind, e.Key)
	case "history":
		versions, err := a.memory.History(a.ctx, e)
		if err != nil {
			return err
		}
		for _, v := range versions {
			fmt.Fprintf(a.stdout, "  v%d %s  %s\n     from %s\n", v.Version, v.Updated.Local().Format(time.DateTime), indented(v.Text), v.Source)
		}
	case "skill":
		path, err := memory.WriteSkill(filepath.Join(a.root, ".keel", "skills"), e)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "· wrote %s; review it, new keel processes load it\n", path)
	}
	return nil
}

func (a *app) listMemories() error {
	facts, err := a.memory.Facts(a.ctx)
	if err != nil {
		return err
	}
	pending, err := a.memory.Pending(a.ctx)
	if err != nil {
		return err
	}
	a.reviewed = pending
	if len(facts)+len(pending) == 0 {
		fmt.Fprintln(a.stdout, "· nothing is remembered yet")
	}
	for _, e := range facts {
		fmt.Fprintf(a.stdout, "  %s/%s (%s)  %s\n", e.Scope.Kind, e.Key, e.Kind, indented(e.Text))
	}
	if len(pending) == 0 {
		return nil
	}
	fmt.Fprintln(a.stdout, "To review, with /memories accept <n> or reject <n>:")
	for i, c := range pending {
		change := "new"
		if c.Current > 0 {
			change = "changes the memory above"
		}
		fmt.Fprintf(a.stdout, "  %d. %s/%s (%s, %s)  %s\n", i+1, c.Scope.Kind, c.Key, c.Kind, change, indented(c.Text))
	}
	return nil
}

// handoffPrompt asks the agent for a handoff; it knows the session best.
func handoffPrompt(note string) string {
	p := "Write a handoff of this session with the WriteHandoff tool. Do no other work."
	if note != "" {
		p += " " + note
	}
	return p
}

// rpcMemories is the data of a memories response.
type rpcMemories struct {
	Facts    []rpcMemory      `json:"facts"`
	Pending  []rpcMemory      `json:"pending"`
	Handoffs []memory.Handoff `json:"handoffs"`
}

type rpcMemory struct {
	Scope   string    `json:"scope"`
	Key     string    `json:"key"`
	Kind    string    `json:"kind"`
	Text    string    `json:"text"`
	Source  string    `json:"source"`
	Version int64     `json:"version"`
	Time    time.Time `json:"time"`
}

// rpcMemory runs the memory commands of the RPC protocol.
func (a *app) rpcMemory(c rpcCommand) (any, error) {
	if a.memory == nil {
		return nil, errors.New("memory is off")
	}
	switch c.Type {
	case "forget_memory":
		e, err := a.memory.Find(a.ctx, c.Scope+"/"+c.Key)
		if err != nil {
			return nil, err
		}
		return nil, a.memory.Forget(a.ctx, e)
	case "review_memory":
		pending, err := a.memory.Pending(a.ctx)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(pending, func(p amber.Candidate) bool { return p.Scope.Kind == c.Scope && p.Source == c.Source })
		if i < 0 {
			return nil, amber.ErrNotFound
		}
		if !c.Allow {
			return nil, a.memory.Reject(a.ctx, pending[i])
		}
		pending[i].Current = c.Version // What the user saw.
		return nil, a.memory.Accept(a.ctx, pending[i])
	}
	facts, err := a.memory.Facts(a.ctx)
	if err != nil {
		return nil, err
	}
	pending, err := a.memory.Pending(a.ctx)
	if err != nil {
		return nil, err
	}
	out := rpcMemories{Facts: []rpcMemory{}, Pending: []rpcMemory{}}
	if out.Handoffs, err = a.memory.Handoffs(a.ctx); err != nil {
		return nil, err
	}
	for _, e := range facts {
		out.Facts = append(out.Facts, rpcMemory{e.Scope.Kind, e.Key, e.Kind, e.Text, e.Source, e.Version, e.Updated})
	}
	for _, p := range pending {
		out.Pending = append(out.Pending, rpcMemory{p.Scope.Kind, p.Key, p.Kind, p.Text, p.Source, p.Current, p.Created})
	}
	return out, nil
}
