<img align="right" src="https://images.luminyra.dev/luminyra/github/keel/logo-v5.webp" alt="A small sailboat with a coral sail and a deep teal keel." width="96" height="96">

# keel

[![Go Reference](https://pkg.go.dev/badge/github.com/luminyra/keel.svg)](https://pkg.go.dev/github.com/luminyra/keel)
[![CI](https://github.com/luminyra/keel/actions/workflows/ci.yml/badge.svg)](https://github.com/luminyra/keel/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/luminyra/keel)](https://goreportcard.com/report/github.com/luminyra/keel)
[![Go 1.27+](https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/doc/devel/release)

keel is a runtime for coding agents, written in Go: the loop that sends a conversation to a model, runs the tools it calls under your permission rules, and keeps going until the model has answered. Like a ship's keel, it is the part nobody sees that keeps the agent upright: every step is written down before it happens, so a run that crashes, waits for a person or switches models picks up where it was.

- **Durable sessions.** Every message, queued input, tool start, result, approval and decision is appended to the log before anyone sees it, in JSON Lines files or in PostgreSQL, MySQL or SQLite. Reopen a session after a crash and `Resume` reruns safe calls, reports interrupted ones to the model as having an unknown outcome, and answers what was left unanswered.
- **Permissions you can read.** Deny, ask and allow rules such as `Bash(npm run *)`, `Edit(src/**)` and `WebFetch(domain:go.dev)`; modes `default`, `acceptEdits`, `plan`, `dontAsk` and `bypassPermissions`; read-only work inside the project runs freely. Approvals can be answered at once or later, from another process, through an `Approver`.
- **Any model, mid-conversation.** Requests are built in the [loom](https://github.com/luminyra/loom) IR, so Anthropic, OpenAI (Chat Completions and Responses), Gemini and compatible APIs work, and a session can switch between them. Retries, prompt-cache breakpoints, tool-call ID cleanup and dropped foreign thinking are handled for you.
- **Coding tools.** Read, Write, Edit (exact or whitespace-tolerant, line endings preserved), apply_patch for GPT models, Glob, Grep, Bash with background jobs, WebFetch, TodoWrite for a task list, Skill and Task for subagents, plus every tool of your MCP servers.
- **Undo.** File changes are checkpointed; rewinding a prompt restores the files and continues from a copy of the conversation before it.
- **Cost limits.** With a [toll](https://github.com/luminyra/toll) price catalog, every request, run and session has a cost, and a run stops at its budget, subagents included.
- **Sandboxed shell.** Commands can run under Seatbelt on macOS or bubblewrap on Linux, and those of the `keel` command do by default: read anywhere, write only to the workspace, and reach no network, only the domains a filtering proxy lets through, or all of it. When the sandbox blocks something the task needs, the model can ask to run that one command outside, and a person decides.
- **Long sessions.** When the window fills, the session compacts into a structured summary (goal, constraints, progress, decisions, files, next steps) and keeps the recent turns verbatim. The log keeps everything.
- **Memory across sessions.** Optionally, keel learns decisions, rules and preferences from conversations, recalls those that bear on each prompt, and hands unfinished work to a later session. Changes to what it knows wait for your review.
- **Steer as it works.** Input sent during a run is stored, then taken between turns; follow-ups wait until the model is done. Hooks see prompts, requests, tool calls and the end of every run.
- **A terminal agent included.** `cmd/keel` answers one prompt (`-p`), streams JSON events, speaks a JSON Lines protocol for user interfaces, or talks with you line by line. It reads AGENTS.md and CLAUDE.md, skills and Claude Code-style command hooks.

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/keel/cover.webp" alt="A wooden sailboat with a coral sail and a deep teal keel visible below the waterline." width="640"></p>

## Contents

- [When to use it](#when-to-use-it) · [Install](#install) · [Getting started](#getting-started) · [The keel command](#the-keel-command)
- [Common tasks](#common-tasks) · [How it works](#how-it-works) · [Guarantees and limits](#guarantees-and-limits) · [API at a glance](#api-at-a-glance)

## When to use it

Use keel when a Go program should run an agent that works on files and commands: a coding assistant behind your own interface, a bot that fixes failing builds, a job that reviews changes, or a service that lets people approve what the agent does from a web page. Use the `keel` command when you want such an agent in a terminal or as a subprocess of another program.

keel runs the agent; it is not a model provider, a chat UI or a hosted service. It has no terminal UI beyond a line-based conversation. It does not serve tools to other agents; for that, see [dock](https://github.com/luminyra/dock).

## Install

```sh
go get github.com/luminyra/keel
go install github.com/luminyra/keel/cmd/keel@latest
```

keel requires Go 1.27 or later. The root package and its subpackages depend on the standard library and on [loom](https://github.com/luminyra/loom), [trans](https://github.com/luminyra/trans) (`trans/sse`), [toll](https://github.com/luminyra/toll), [cask](https://github.com/luminyra/cask) (for `sqlstore`), [amber](https://github.com/luminyra/amber) (for `memory` only) and [codec](https://github.com/luminyra/codec) (`codec/toml`, for the command only). The packages bring no database driver; `sqlstore` and `memory` use the one your program registers. The command brings a SQLite driver for its memory.

## Getting started

```go
type shoutIn struct {
	Text string `json:"text"`
}

shout := keel.Func(keel.ToolSpec{
	Name:        "shout",
	Description: "Upper-cases text.",
	Schema:      []byte(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
	ReadOnly:    true,
}, func(ctx context.Context, call *keel.Call, in shoutIn) (keel.Result, error) {
	return keel.Text(strings.ToUpper(in.Text)), nil
})

agent := &keel.Agent{
	Model: model.New(model.Anthropic(os.Getenv("ANTHROPIC_API_KEY")), keel.ModelInfo{Name: "claude-sonnet-5-5"}),
	Tools: append(tools.Files(tools.Options{Dir: dir}), shout),
	Store: keel.NewFileStore(filepath.Join(home, ".myagent", "sessions")),
	Dir:   dir,
}
s, err := agent.Open(ctx, "demo")
if err != nil {
	return err
}
s.Subscribe(func(e keel.Event) {
	if e.Type == keel.EventTextDelta {
		fmt.Print(e.Text)
	}
})
run, err := s.Submit(ctx, keel.Input{Text: "Shout ahoy."})
if err != nil {
	return err
}
out, err := run.Wait(ctx)
```

The model calls `shout` with `{"text":"ahoy"}`, reads `AHOY`, and answers; `out.Status` is `done` and `out.Text` holds the answer. Run the program again with the same session ID and the conversation continues from the log.

See [example_test.go](example_test.go) for this program with a scripted model, and an approval that waits and is resolved.

## The keel command

```sh
export ANTHROPIC_API_KEY=...
keel                              # talk in this directory
keel -p "fix the failing test"    # one prompt, answer on stdout
keel -p --output json "list the TODOs" | jq .
keel --continue                   # continue the latest session here
keel --resume 20261216-101500-a1b2c3   # continue a session, answering approvals
keel rpc                          # JSON Lines protocol on stdin/stdout
keel sessions                     # this project's sessions
```

In a conversation, keel asks before running anything that is not read-only work inside the project: answer `y` once, `a` to always allow the suggested rule for this session, `n` to deny, or type why not, and the model reads it. The question shows every argument of the call, and where a path really leads if that is elsewhere; of long arguments it shows the beginning and end, says what is missing, and `v` shows all. Control characters in anything that keel prints, whoever wrote it, appear as `\u001b` and the like and do nothing to your terminal. `/help` lists the commands (`/model`, `/mode`, `/compact`, `/cost`, `/todos`, `/undo`, `/new`, `/sessions`, `/resume`, …). `/undo` restores the files the last prompt changed and continues in a copy of the conversation from before it.

With `-p`, calls that need approval are denied, unless `--approve pending` leaves them waiting: keel exits with status 3, and `keel --resume <id>` asks about them later. Other exit statuses: 0 done, 1 failed, 2 usage, 4 out of turns, 130 interrupted.

Configuration lives in `~/.keel/config.toml` and, once you trust a project with `--trust` or the `trusted` list, in its `.keel/config.toml`:

```toml
model = "claude-sonnet-5-5"      # or "openai/gpt-5", "deepseek/deepseek-chat", a [models] key
reasoning = "medium"
max_cost = "2.50"                # dollars per run; needs prices
allow_imports = ["~/notes"]      # what AGENTS.md and skills may load from outside the project; user config only
apply_patch = true               # offer apply_patch; by default only to OpenAI models
prices_file = "model_prices_and_context_window.json"  # LiteLLM's price list, relative to ~/.keel

[prices."claude-sonnet-5-5"]     # dollars per million tokens; overrides prices_file
input = "3"
output = "15"
cache_read = "0.3"
cache_write = "3.75"

[permissions]
mode = "default"                 # acceptEdits, plan, dontAsk, bypassPermissions
allow = ["Bash(go test *)", "Bash(git diff *)", "WebFetch(domain:pkg.go.dev)"]
deny = ["Read(.env)", "Bash(git push *)"]

[sandbox]
mode = "workspace-write"         # default; or read-only, full-access, off
network = false                  # true opens the whole network
domains = ["proxy.golang.org", "sum.golang.org", "*.npmjs.org"]  # reachable through keel's proxy
deny_read = [".env", "secrets", "~/.ssh"]  # files and directories commands cannot read; no patterns
writable = ["~/.npm"]            # more directories commands may write to; they must exist
strict = false                   # true: never offer to run outside the sandbox

[web]
allow_internal = ["localhost"]   # internal hosts, IPs or networks WebFetch may fetch from; none by default

[memory]
mode = "auto"                    # off (default), manual (recall and tools only)
model = "claude-haiku-5-5"       # what learns; by default the session's model
review = false                   # true: everything learned waits for /memories accept

[providers.local]
dialect = "openai"
base_url = "http://localhost:11434/v1"

[models.qwen]
provider = "local"
name = "qwen3-coder"
window = 131072

[mcp.github]
command = "github-mcp-server"
args = ["stdio"]
env = { GITHUB_TOKEN = "${GITHUB_TOKEN}" }
trust_read_only = true           # run tools it marks as read-only without asking; user config only, default false

[[hooks.pre_tool_use]]
matcher = "Bash"
command = "./scripts/check-command.sh"

[agents.reviewer]
description = "Reviews a change for bugs and reports them."
tools = ["Read", "Grep", "Glob"]
```

Built-in providers are `anthropic`, `openai`, `gemini`, `deepseek`, `moonshot` and `ollama`, with keys from `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `DEEPSEEK_API_KEY` and `MOONSHOT_API_KEY`; `ANTHROPIC_BASE_URL` and `OPENAI_BASE_URL` point them at a gateway. Without a configured model, the first of these providers whose key is set gives the default one: `claude-sonnet-5-5`, `gpt-5`, `gemini-2.5-pro`, `deepseek-chat` or `kimi-k3.1-pro`. Hooks follow the Claude Code contract: JSON on stdin, exit status 2 blocks, and JSON output can allow, deny, ask or rewrite a call. `{"continue": false, "stopReason": "…"}` ends the run and wins over any other decision: before a tool the call does not run, after a tool its result is kept, and either way the model is not asked again, the reason is printed and `keel -p` exits with status 130; at `user_prompt_submit` it rejects the prompt, and at `stop` it lets the run finish although another hook wants more, without showing the reason. Sessions are stored under `~/.keel/sessions/`, one directory per project.

`keel rpc` prints `{"type":"ready"}`, then reads one command per line (`prompt`, `abort`, `resolve`, `resume`, `compact`, `set_model`, `set_mode`, `state`, `entries`, `sessions`, `open`, `rewind`, `memories`, `review_memory`, `forget_memory`) and writes `{"type":"response","id":…}` answers and `{"type":"event","event":…}` events. Approvals wait for a `resolve` command.

## Common tasks

### Write tools

`Func[In]` decodes arguments strictly into `In`, calls its `Validate` method if it has one, and runs your function. A decoding or validation error, or a returned error, becomes an error result the model reads; the run goes on. Panics are recovered the same way.

```go
type deployIn struct {
	Service string `json:"service"`
}

func (d deployIn) Validate() error {
	if d.Service == "" {
		return errors.New("service is required")
	}
	return nil
}

deploy := keel.Func(keel.ToolSpec{
	Name:        "deploy",
	Description: "Deploys a service to staging.",
	Schema:      schema,
	Idempotent:  true, // safe to rerun after a crash
}, func(ctx context.Context, call *keel.Call, in deployIn) (keel.Result, error) {
	call.Progress("building " + in.Service)
	return keel.Result{Content: []loom.Part{loom.Text("deployed")}, Details: report}, nil
})
```

`ToolSpec` tells keel how to treat a tool: `ReadOnly` tools may run in parallel and without approval inside the project; `ReadOnly` or `Idempotent` tools are rerun after a crash; `Edits` marks tools that change files, which `acceptEdits` mode allows and `Edit` rules cover. `Result.Details` is stored and sent with events but never shown to the model, for interfaces that render diffs or tables. A tool that implements `Scoper` reports the paths, commands and domains it touches, so rules can match them. `Scope.Aliases` are other names of the same files, such as the real path when the working directory is a link on another machine: deny and ask rules cover them, and nothing is allowed because of them.

### Set permissions

```go
rules := []keel.Rule{}
for _, s := range []string{"Bash(go test *)", "Edit(src/**)", "WebFetch(domain:go.dev)"} {
	r, err := keel.ParseRule(keel.Allow, s)
	if err != nil {
		return err
	}
	rules = append(rules, r)
}
deny, _ := keel.ParseRule(keel.Deny, "Read(.env)")
agent.Policy = keel.Policy{Mode: keel.ModeDefault, Rules: append(rules, deny), Approver: approver}
```

The decision for each call, in order:

1. A matching deny rule denies; a matching ask rule asks.
2. Edits inside a `.git` or `.keel` directory ask, whatever the rules, except in `bypassPermissions` mode; `plan` and `dontAsk` deny them. Hooks, git configuration and project configuration run programs or grant permissions later.
3. `bypassPermissions` allows everything; `plan` allows only read-only tools; `acceptEdits` allows edits inside the working directory.
4. The call is allowed when every command, path and domain it touches is covered by an allow rule, or when the tool is read-only and stays inside the working directory.
5. `dontAsk` denies the rest; the other modes ask.

Paths follow gitignore: `src/**`, `/src/**` and `./src/**` are relative to the working directory, `../shared/**` is beside it, `//etc/**` is absolute, `~/` is your home, a trailing `/` covers what is beneath a directory, and a bare name such as `.env` matches at any depth, while `/.env` and `./.env` match only the one in the working directory.

**Deny and ask rules cover directories, allow rules do not.** A deny or ask rule that matches a directory covers everything in it, as in gitignore: `Read(secrets)` stands for every `secrets`, file or directory, at any depth, `Read(./secrets)` for the one in the working directory, and `Read(secrets/*)` for all that is in it, however deep. Mind wide patterns: `Read(~/*)` covers your whole home, with the project if it is there. The same holds for the rules of all tools that take paths. An allow rule covers only the paths its pattern matches: `Edit(src)` allows nothing in `src`, and `Edit(src/*)` only what is directly in it. To allow a directory, write `Edit(src/**)`.

A path reached through a symbolic link counts as both the link and where it leads: a link inside the project to a file outside is outside, and deny rules for either path apply. `Bash(npm run *)` matches `npm run test` and also `npm run`; a command line joined with `&&`, `;` or `|` must have every part allowed. Variable assignments before a command stay part of it, except harmless ones such as `LANG`, `LC_*` and `TZ`: `Bash(git diff *)` does not cover `GIT_EXTERNAL_DIFF=x git diff`. Hooks run first and may allow, deny, ask, rewrite the arguments, or end the run with `Call.EndRun`.

A deny rule for `Read` with a path covers everything that reads files without a shell:

- Grep and Glob leave out the files it denies, without saying so, and return the rest. A call that names a denied file or directory is denied. The same holds for every other read-only tool whose `Scoper` reports paths; a tool of yours that walks directories asks `Call.ReadRules` about each file.
- The file that is read or changed is the one the rules were checked for: the tools go to the place the path led to then and follow no symbolic link on the way, so a command in the background cannot swap one in between. If the place itself has turned into a link, the call fails and can be tried again. An approval that is given later, even in another process, holds for the paths it was asked for: if they lead elsewhere by the time the call runs, the rules decide anew, and may ask again. The same goes for a call that runs again after a crash. Approvals that were already waiting when you upgraded from v0.4.3 or older lack this record and are only checked against the deny rules.
- Edit, Write and apply_patch do not change, replace, move or delete a file that must not be read, as their results and errors would tell what is in it. They can still create one; to forbid that too, add a deny rule for `Edit` with the same path.
- The command `keel` leaves denied files out of the system prompt: instruction files, what they import with `@path`, and skills. With the library, pass `Policy.ReadDenied` as `Skip` in `project.InstructionOptions` and `project.SkillOptions`. Ask rules do not matter here, as there is no one to ask yet: a file of the project that only an ask rule covers can be imported.
- `/undo` and `Checkpoints.Restore` are your own act and follow neither these rules nor `DenyRead`: they write back what a file had before the agent changed it, also if you denied it since. They go by the changes that keel's own Write, Edit and apply_patch recorded, and to the place where the file was then: if a symbolic link leads elsewhere by now, they change nothing and say so, also with `force`.
- Subagents have the same rules.

An ask rule for `Read` with a path covers the same read-only tools, and Edit, Write and apply_patch when they change, replace, move or delete a file that exists: a moved file could be read without asking, and whether an edit fits tells what is in the file. They then ask in every mode, also in `acceptEdits` and `bypassPermissions`. Creating a file does not ask. A search does not ask for every file it comes across:

- A Grep or Glob call that names a file or directory the rule covers asks. Once approved, it searches it; files beneath that another ask rule covers stay out.
- A search from a directory above leaves out the files the rule covers, returns the rest and ends with a note: that not all files were searched, which ask rules there are, and that naming a file asks for approval. No one is asked, so this also works without an `Approver`. The note is the same whichever files those are and whatever the search looked for, as it could be used to guess their names otherwise.
- A file under both a deny and an ask rule is denied, and not mentioned.

**A deny or ask rule for `Edit` with a path covers every tool that changes files:** Edit, Write, apply_patch and those of your own with `ToolSpec.Edits` whose `Scoper` reports paths. With `Edit(vendor)` denied, none of them creates, changes, replaces, moves or deletes anything in `vendor`, in any mode. A patch that touches one such file is denied as a whole. Rules for `Write` or `apply_patch` cover only that tool, and allow rules too are for one tool: `Edit(src/**)` does not allow Write.

Deny and ask rules ignore case where the file system does, so `Read(.env)` also stops `.ENV` on a Mac, and `Read(strasse*)` stops `straße.key`. `é` is the same as one character or two, everywhere. The other paths macOS has for a file, such as those beneath `/System/Volumes/Data`, count as the usual one. keel asks the file system that holds the file, not the operating system, and assumes the stricter answer when it cannot tell. Allow rules always match the exact spelling. A rule without a path is for that tool only: `Read` does not cover Grep, and `Edit` covers neither Write nor apply_patch. To forbid all changes with keel's own tools, deny `Edit`, `Write` and `apply_patch`, or use `Edit(//**)`.

`ParseRule` rejects patterns of the file tools and WebFetch that could not match what they seem to say, with the rule to write instead: `Read({.env,x})` or `Read(.env, x)` (write two rules), `Read(".env")`, `Read( .env )`, `Read([.env)`, `Read(!x)`, `WebFetch(go.dev)` (write `WebFetch(domain:go.dev)`), `WebFetch(*)` (write `WebFetch`).

If a name really has commas, braces, quotes or the like, put a `\` before each: `Read(a\,b.txt)`, `Edit(app/\{id\}/**)`. The error shows the rule to write if there is one. In TOML, use single quotes, which keep the `\`: `deny = ['Read(a\,b.txt)']`; so does the shell: `--allow 'Edit(app/\{id\}/**)'`.

IP addresses in `WebFetch(domain:…)` match however they are written: `[::1]` and `::1`, `2606:4700::1111` and `2606:4700:0::1111`, `1.1.1.1` and `::ffff:1.1.1.1`. A name with a part that starts or ends with `-`, such as `foo-.example.com`, is rejected: it is not a valid host name, though some DNS servers have such names.

The command `keel` does not start with a rule that `ParseRule` rejects, and warns about rules for tools it does not have, such as `read(.env)`.

**Path rules do not cover Bash.** keel does not look for file names in commands, as a shell has endless ways to spell one: with `Read(.env)` denied, `cat .env` still runs, without approval, and the model sees the file. Keep files from commands with the sandbox's [`DenyRead`](#keep-files-from-commands), which is a list of its own: keel does not derive it from the rules.

Path rules do not cover MCP tools, whose arguments keel does not understand: deny the tool itself, such as `mcp__files__*`. They do not see hard links either, nor, on Linux, that a directory is mounted in a second place: a rule covers the path you name, not the other mount. On HFS+ and exFAT disks a rule can miss a file whose name on the disk has invisible characters or, on exFAT, Korean letters in decomposed form; APFS and Linux file systems do not have this gap.

**Shell commands that only read**, such as `ls`, `git status`, `cat file | head` or `go list`, run without approval. All else asks, and so does whatever keel does not know for certain:

- Lines that are not plain: keel takes commands of words, with quotes, `$HOME`, `$?`, `$(...)` and globs, joined by `|`, `&&`, `||`, `;` and new lines, input from a file with `<`, and output to `/dev/null` or with `2>&1`. Anything else asks, though it may only read: `if` and loops, `( )` and `{ }`, `&`, `time`, `LANG=C ls`, here-documents, backticks, arithmetic, `${x:-y}`, `$'...'` and lines continued with `\`.
- Options that keel does not know to be harmless, and those that write or run programs (`sort --compress-program`, `rg --pre`, `git grep -O`, `go list -toolexec`, `tree -o`).
- Commands named by a path outside `/bin`, `/usr/bin`, `/sbin` and `/usr/sbin`, and redirections to files.
- `go list` and `go doc` with a module path or version to look up, and `lsof` without `-n` or with `@host`, as they send names or addresses to a server.
- For commands other than plain readers like `cat` and `grep`, words the shell expands from a glob or substitution, which could turn into such options.
- Lines with characters beyond ASCII when the locale of the environment, such as `zh_CN.GBK`, is neither UTF-8 nor `C`.
- Programs that the project may choose: those in the working directory, all behind a relative entry of `PATH`, and the stand-ins of version managers such as mise, asdf, pyenv and volta, which run what a file like `mise.toml` names. If `go` or `node` comes from such a `shims` directory, `go list` and `node --version` ask; put the directory of the real program first in `PATH` to have them run. What a command starts by itself counts as well: `node` for `npm --version`, `grep` for `egrep`, and the C compilers and `pkg-config` for `go list`, `go doc` and `go env`; if those are stand-ins, name real ones with `go env -w CC=... CXX=... PKG_CONFIG=...`. Every command asks if the shell itself is found there. Lines with `git`, `go` or a version command run without the entries of `PATH` in the working directory, such as `.venv/bin`, so that filters and toolchains are not looked up there.
- Every command when `BashOptions.Shell` is a shell not named `bash`, `sh` or `dash`.

Shell commands run with git's `safe.bareRepository` set to `explicit`, so that a repository the agent wrote cannot configure programs for git to run.

Lines that count as only reading also run without the scripts in git's hooks directory, which can be files of the project, without your `rg` configuration file, and without downloads by the go command and by git in partial clones: `GOPROXY` is `off` for them, and `GOFLAGS` has `-buildvcs=false`. `go list ./...` therefore fails if a module of `go.mod` is not in the module cache; `go mod download`, which asks, gets it. In a workspace with a `go.work`, `go list` may still ask the checksum database about modules and note the answer in `go.work.sum`. Other programs that your git configuration names, such as filters, `diff` drivers and hooks set with `hook.<name>.command`, do run: do not point them at files of the project that the agent may edit, or at stand-ins of a version manager.

**Rules for commands.** Allow rules go by a command as it is written. Deny and ask rules also see it as the shell does, without quotes and leading assignments, and by the name of a program given with its path: `Bash(git push *)` as an ask rule covers `'git' push`, `A=1 git push`, `/usr/bin/git push` and `env git push`, but not `git -C . push`, which is another text, nor `git $x`, whose value it cannot know. With braces, as in `git {push,origin}`, the call asks if such a rule may match. When a line has syntax that keel does not follow in full, such as arithmetic with variables, `${x@P}` or a function definition, or an expansion for the name of the program, it may run more than keel can list. Allow rules with a pattern then do not cover it, and if there is a deny or ask rule with a pattern for the tool, the call asks in every mode, also in `bypassPermissions`; `plan` and `dontAsk` deny it. Rules look behind commands such as `env`, `command`, `time`, `xargs` and `sudo`; if one of these has more arguments than keel checks, which takes hundreds of them, the call asks. Rules do not see what other programs run, as in `sh -c "..."` or a script: to keep something from happening whatever the command, use the [sandbox](#sandbox-the-shell). Tools of your own that run command lines get the same with `tools.CommandScope`.

### Approve calls

An `Approver` answers each call that needs approval. Answer at once for a prompt in the same process, or return `ErrPending` to leave it to someone else:

```go
agent.Policy.Approver = keel.ApproverFunc(func(ctx context.Context, req keel.ApprovalRequest) (keel.Decision, error) {
	notify(req.Session, req.Call.Name, req.Reason, req.Suggest) // a chat message, a ticket, a web page
	return keel.Decision{}, keel.ErrPending
})

// Later, maybe in another process:
s, _ := agent.Open(ctx, id)
for _, p := range s.Pending() {
	run, err := s.Resolve(ctx, keel.Decision{ID: p.ID, Allow: true, Always: true, By: "alice"})
	// run is nil until every pending call is decided
}
```

A pending run ends with `StatusWaiting` and `Outcome.Pending`. `Always` adds the suggested rule, such as `Bash(go test *)`, to the session's rules, which are stored and survive reopening. A denial's `Reason` reaches the model. Submitting new input while calls are pending denies them, as the user moved on.

<a href="https://images.luminyra.dev/luminyra/github/keel/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/keel/demo.webp" alt="keel pauses the deployment with one pending approval and zero tool calls. Approval runs the tool once and returns deployed. Denial skips it and tells the model the call was denied." width="960"></a>

### Steer and follow up

```go
s.Submit(ctx, keel.Input{Text: "Use the v2 API instead."})          // between turns
s.Submit(ctx, keel.Input{Text: "Then update the docs.", FollowUp: true}) // after it's done
s.Abort()                                                          // stops tools and the stream
```

`Submit` returns once the input is in the store. Input sent during a run is stored as a `queued` entry and announced with an `input.queued` event; `Session.Queue` lists what waits. If the process stops first, the next process finds the queue when it opens the session, and `Resume` takes it in. `Abort` drops the queue, and records that too.

`Input.RequestID` makes submits idempotent: sending the same ID again returns the run that took it, also after a restart, so a client can retry after losing a connection. An aborted stream is saved as a partial message, so the model sees what it had said.

### Run subagents and skills

`keel.TaskTool(subagents...)` gives the model a Task tool. Each call runs a child session, with its own context, filtered tools and optional model, stored in the parent's store as `<parent>.task-<call>`; it resumes after a crash like any session. `project.SkillTool` lists `SKILL.md` skills from `.keel/skills`, `.claude/skills` and their home equivalents, and loads one only when the model asks for it. Skills in the project may not be links to files outside it, unless [`allow_imports`](#load-project-instructions) names them; those in your home may be links to anywhere.

### Connect MCP servers

```go
tools, clients, closeAll, errs := mcp.ConnectAll(ctx, []mcp.Server{
	{Name: "github", Command: "github-mcp-server", Args: []string{"stdio"}},
	{Name: "docs", URL: "https://docs.example.com/mcp", Header: http.Header{"Authorization": {"Bearer " + token}}},
})
defer closeAll()
```

Tools are named `mcp__<server>__<tool>`. stdio and Streamable HTTP are supported, with protocol revisions 2025-03-26 to 2025-11-25.

**Every MCP tool asks before it runs, also one its server marks with `readOnlyHint`:** that is only what the server says about itself. For a server you trust to say so, set `TrustReadOnly` of `mcp.Server`, or `trust_read_only = true` under `[mcp.<name>]` in your `~/.keel/config.toml`:

| Tool | By default | Server trusted |
| --- | --- | --- |
| Marked `readOnlyHint: true` | Asks | Runs without asking, also in `plan` mode and in parallel with other read-only calls |
| Marked as writing, `readOnlyHint` together with `destructiveHint: true`, or not marked | Asks | Asks |

- Rules come first, trusted or not: a deny rule denies and an ask rule asks. An allow rule such as `mcp__github__list_issues` lets one tool run without trusting the server; answering `a` adds it for the session.
- The modes work as for every tool: `plan` denies what is not read-only, `dontAsk` denies what no allow rule covers, and `bypassPermissions` runs everything that no deny or ask rule matches.
- Where there is no one to ask, the call is denied and the model is told: with `keel -p`, unless `--approve pending` leaves it waiting, and in a program whose `Policy` has no `Approver`. Add allow rules for the tools such a run needs, or trust the server. `keel rpc` sends an approval request.
- A project's `.keel/config.toml` cannot trust a server, even when you trust the project: keel ignores the setting and says so. If the project defines a server with the name of one of yours, it replaces yours and is not trusted. Mind that a project you trust can still bring allow rules and hooks.
- A call that was interrupted by a crash runs again only if the tool is trusted as read-only or marked `idempotentHint`; otherwise the model is told that its outcome is unknown.

### Load project instructions

```go
prompt, skills, err := project.Load(dir)
```

`Load` reads `AGENTS.md` (or `AGENTS.override.md`, or `CLAUDE.md`) from the repository root down to `dir`, plus `~/.keel/AGENTS.md` or `~/.claude/CLAUDE.md`, follows `@path` imports, keeps within 32 KiB, and builds a system prompt with the environment and the skills list.

A repository's instruction files import only files of the project, that is the repository root, or `dir` outside a repository, and all beneath, by where a path really leads: `@~/notes.md`, `@../other/x.md` and a link in the project that leads out are left out, also when an imported file imports them. Your own global file may import anything, unless it is in the project itself; project files it imports are held to the project again. An `AGENTS.md` that is itself a link out of the project is left out, too, and so is a skill whose `SKILL.md` is outside: with a link, a repository could pass off any file of yours as a skill. `keel` says once at the start what it left out. To load such files, name them or a directory above, in your `~/.keel/config.toml` or for one run:

```toml
allow_imports = ["~/notes", "/srv/shared/AGENTS.md"]
```

```sh
keel --allow-import ../shared
```

The configuration of a project cannot allow them, even when you trust it. In a program, set `AllowImports` and `Refused` of `project.InstructionOptions` and `project.SkillOptions`; `Load` allows nothing.

### Fetch web pages

WebFetch refuses internal addresses, as the model picks the URLs and a page it read may have suggested one: loopback, private networks, link-local addresses with the metadata services of clouds, carrier-grade NAT, multicast, unspecified and reserved ranges, in IPv4, IPv6 and IPv4 written as IPv6. To fetch from a development server on your machine, allow it in the configuration, for one run, or in a program:

```toml
[web]
allow_internal = ["localhost"]
```

```sh
keel --allow-internal localhost
```

```go
fetch := tools.WebFetch(tools.WebOptions{AllowInternal: []string{"localhost", "10.20.0.0/16", "*.corp.example"}})
```

An entry is a host name, `*.` and a domain for the names beneath it, an IP address or a network, without a port. A name entry goes by the name in the URL and allows whatever it resolves to; `localhost` does not cover `http://127.0.0.1`. An entry that can match nothing, such as `127.1` or `localhost,foo`, or a network written as `127.0.0.1/8`, is an error. The permission rules still apply: an allowed host asks unless a `WebFetch(domain:…)` rule covers it.

Hosts are compared in the ASCII form that connections use, here and in `domain:` rules: `http://１２７.０.０.１` is `127.0.0.1`, and `bücher.example` is `xn--bcher-kva.example`. A host without such a form is refused.

The address is checked when the connection is made, for each redirect as well, so a public name that resolves to an internal address does not get through. **Proxies** make the connection themselves. When `HTTP_PROXY` or `HTTPS_PROXY` applies, keel uses the proxy, whatever its own address, and before each request refuses internal IP addresses and names that resolve to one here. A name that only the proxy can resolve, or that resolves differently there, is up to the proxy's own policy; so is one that gets no answer here within two seconds. The same goes for a `WebOptions.Client` whose transport dials by itself. Tools that answer every DNS query with an address in `198.18.0.0/15` (fake-IP mode) need that network allowed, which leaves the decision to them, too.

Addresses in your configuration, those of model providers and MCP servers, are not restricted. Bash is bound only by the sandbox's `network` and `domains`: without a sandbox, `curl` reaches everything.

### Sandbox the shell

The `keel` command runs shell commands in a `workspace-write` sandbox without network unless you say otherwise. What needs more, such as `git commit`, which writes to `.git`, or a download, fails in it; the model can then ask you to run that command outside. With `-p` there is no one to ask, so such commands do not run:

- Let commands reach hosts with `domains`, or everything with `network = true`, and write to caches with `writable`, all under `[sandbox]` in the configuration. A trusted project without a `mode` there adds to your settings; one with a `mode` replaces them, but for `deny_read`.
- Pass `--sandbox off`, or set `mode = "off"`, to run commands with all your permissions, as in a container or on a CI machine that is thrown away.

keel does not start where there is no working sandbox, unless you turn it off: on Linux, install `bubblewrap`, and allow unprivileged user namespaces if your system restricts them. MCP servers and hooks always run outside.

In a program, there is a sandbox only if you pass one:

```go
shell := tools.Shell(tools.BashOptions{Dir: dir, Sandbox: &sandbox.Policy{Mode: sandbox.WorkspaceWrite}})
```

Commands can then write only to `dir`, the temporary directory and `Writable` paths, never to the `.git` and `.keel` directories beneath them, nor can they create these. So `git init` in a sandboxed command fails; approve it to run outside the sandbox. They have no network unless `Network` is true, or `Domains` lists hosts: then keel starts a filtering HTTP proxy, points `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY` at it, and lets the sandbox reach that proxy and nothing else. Requests for other hosts get a 403 that says `blocked by the keel sandbox`. `*.example.com` covers the names beneath example.com. On Linux the proxy is reached through `socat`, which must be installed.

On Linux, protecting a directory that is missing takes an empty one in its place: `.git` and `.keel` appear while commands run and go with the last of them. Git ignores such a directory and looks further up. `go build` would fail on it, so where there is no repository further up, commands get `-buildvcs=false` added to the `GOFLAGS` of keel's environment or `go env`; if you set `GOFLAGS` for the commands yourself, include it. Programs then built in repositories beneath the workspace have no version control stamp either. If keel is killed, the directories stay until the next command in the sandbox; until then a `go build` outside it needs `-buildvcs=false`, too. In a program, call `sandbox.Release` after a command of `sandbox.Command`; the tools do. What a foreground command leaves running ends with it there, so start servers with `run_in_background`. A `.git` or `.keel` that is a symbolic link fails the command, as it could be replaced. Commands have no capabilities, also when keel runs as root.

#### Keep files from commands

A sandboxed command can read everything you can, unless `DenyRead`, or `deny_read` in the configuration, lists it. To keep a file from the agent altogether, name it in both places:

```toml
[permissions]
deny = ["Read(.env)", "Read(secrets/**)"]   # Read, Grep, Glob and the other file tools

[sandbox]
mode = "workspace-write"                    # or read-only
deny_read = [".env", "secrets", "~/.ssh"]   # Bash and everything it starts
```

The system enforces the list, whatever program reads the file and however the path is written. Commands cannot write, rename, delete or hard-link the files either, nor rename the directories above them. Know its limits:

- An entry that exists must be readable by you, or keel cannot tell its real path and refuses to run commands.
- Entries are files and directories, relative to the working directory, absolute or beneath `~/`; a directory covers what is in it, as with deny rules. Unlike `Read(.env)` and `Read(secrets)`, the entries `.env` and `secrets` stand for those in the working directory, not for every one below. An entry with `*`, `?` or `[` is an error.
- keel fails rather than run a command with an entry it cannot enforce: without a sandbox or in `full-access` mode, for a path that covers the working directory, or one that goes through a symbolic link the command could replace. The error names the path to list instead.
- A path that does not exist when the command starts cannot be created on macOS. On Linux it is not covered until the next command, so a file that something else creates meanwhile can be read by a command already running in the background.
- On Linux, each directory between the workspace and a denied file is a mount point during the command, so programs cannot rename or hard-link files into or out of it (`mv` copies instead), and processes a command leaves behind end with it.
- keel's own Edit, Write and apply_patch refuse to change the listed files, as commands could read the copy they write. In a program, pass the policy as `Sandbox` in `tools.Options` as well.
- On Linux, **a listed file that another program replaces is no longer covered** for commands that are already running: most editors, `git checkout` and `sed -i` write a new file and rename it over the old one, and the same goes for a directory that is moved away and made again. The cover returns with the next command. Stop background commands before you edit a listed file. macOS is not affected.
- On Linux, a listed file is a device like `/dev/null` to commands. If git tracks it, `git status` in the sandbox shows it as modified, and `git diff` fails with `unsupported file type`; leave it out with `git diff -- . ':!.env'`. Outside the sandbox and on macOS, both work as usual.
- Copies elsewhere are not covered: an existing hard link, or a file that was committed and is in `.git`.
- `dangerously_disable_sandbox` runs a command without the list, after a person approved it. `strict = true` rules that out. MCP servers and hooks run outside the sandbox.

`sandbox.Available` reports whether the platform supports it; on other systems, or without `bwrap` on Linux, commands fail with `sandbox.ErrUnavailable` rather than run unconfined.

When a sandboxed command fails with output that looks like a sandbox denial, such as `Operation not permitted` or a failed host lookup, the result says so, and the model can run it again with `dangerously_disable_sandbox: true`. Such a call has `Scope.Unsandboxed` set: no allow rule or mode covers it, so it always asks a person, even in `bypassPermissions` mode, and plan and dontAsk modes deny it. Approving it once adds no rule. `BashOptions.Strict` removes the option.

Background shells, started with `run_in_background`, run in process groups of their own and outlive the call. Call `tools.StopBackgroundShells()` before the program exits to kill them and everything they started.

### Store sessions in SQL

```go
db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres}) // or cask.SQLite, or the cask/mysql dialect
store, err := sqlstore.New(db, sqlstore.Config{})              // table keel_entry
if err := store.CreateTables(ctx); err != nil {               // or add store.Schema() to your migrations
	return err
}
agent.Store = store
```

Each entry is a row keyed by session and sequence number, with its JSON in a text column; an append is one transaction, and it joins a transaction already in `ctx`. `List` returns the 1,000 most recently updated sessions with titles, newest first. Like the file store, it expects one writer per session at a time.

### Keep a task list

`tools.TodoWrite()` lets the model keep a list of what it plans, does and has done. The list is the details of its last call, so it survives restarts; `tools.Todos(s.Entries())` reads it back for display.

### Remember across sessions

```go
store, err := amber.Open(ctx, "memory.db") // needs a driver registered as "sqlite"
mem, err := memory.New(memory.Options{Store: store, Project: "shop", User: "ann", Model: small})
mem.Attach(agent)            // before opening sessions
_, err = mem.Learn(ctx, s)   // when a session ends or goes idle
err = mem.Wait(ctx)          // before the program exits
```

- **Recall.** Each prompt is searched for, and the facts that bear on it go to the model in `Message.Context`, apart from what the person typed. A session starts with the user's preferences and the project's constraints. A fact is shown once per session, and again when it changes.
- **Learning.** After enough conversation, a model picks out decisions, constraints, preferences, facts and lessons. New ones are stored. Changes to known ones, and lessons, wait for `Memory.Accept`. What you reject or forget is not proposed again. It costs extra requests, which `memory.Cost` sums up and `MaxCost` does not limit.
- **Tools.** Remember, Recall, Forget, WriteHandoff and TakeHandoff. Replacing and forgetting need approval in the default mode.
- **Handoffs.** WriteHandoff records goal, checks, blockers and next steps. The next session is told of it, and only one can take it.

For a service, pass a store from `amber.New` on PostgreSQL, one `Memory` per user and project, and `Readers` for a team. With `amber.Options.Embedder`, such as `memory.Embedder`, recall also works by meaning; its endpoint then gets the text of memories and prompts. `amber.Options.MaxFacts` limits how much each user and project may keep.

With many users, let a queue learn instead of the process that answers:

```go
queue, err := memory.NewQueue(memory.QueueOptions{
	DB:       db,       // PostgreSQL or SQLite, through cask
	Sessions: sessions, // the agents' Store
	Open: func(ctx context.Context, j memory.Job) (*memory.Memory, error) {
		return openMemory(j.User, j.Project) // with Options.Queue and Options.Model set
	},
})
err = queue.CreateTables(ctx) // or put queue.Schema() in a migration
go queue.Run(ctx)             // in the processes that shall learn
```

A session is read once it rested for `Delay`, 10 minutes by default, or when `LearnLater` says that the user left. Jobs survive restarts, any process may do them, each process does `Workers` at once, and users take turns. A user gets `Daily` requests to a model, 100 by default; the rest waits for the next day. Failures are tried again for most of a day. `OnDone` hears of every job with its cost, and `Backlog` tells a monitor how far behind the queue is. When a user leaves, call `Queue.Delete`, then `amber.Store.DeleteScope`.

Learning reads messages and tool arguments, never tool results, so what a web page or file says is not learned from directly. It can still get in when the agent repeats it in an answer, or is talked into calling Remember, which needs no approval for a new key: add an ask rule for `Remember` to confirm each one. Texts that look like passwords or keys are not stored, by patterns that do not catch every secret.

In the command, set `mode` under `[memory]` or pass `--memory auto`. Memories are in `~/.keel/memory.db`, by project path unless `project` names one. `/memories` lists them and reviews what waits, `/memories history|forget|skill <key>` works on one, and `/handoff` writes a handoff. A lesson becomes a skill in `.keel/skills` with `/memories skill <key>`. `embeddings = "openai/text-embedding-3-small"` turns on search by meaning.

### Undo file changes

```go
cp := tools.NewCheckpoints(filepath.Join(home, ".myagent", "checkpoints"))
fileTools := tools.Files(tools.Options{Dir: dir, Checkpoints: cp})

// Later: undo the last prompt.
next, report, err := cp.Rewind(ctx, s, newID, false)
```

With checkpoints, Write, Edit and apply_patch store each file's content before and after they change it, named by its SHA-256, and list the change in the result's details. `Rewind` restores the files the last prompt changed and forks the session to before that prompt; the original session stays as it was. If a file changed since, by a person or a shell command, nothing happens and the error is `tools.ErrConflict`, unless forced. `Changes` and `Restore` work on any range of entries. Changes made by shell commands are not recorded.

### Edit with patches

`tools.ApplyPatch(o)` takes Codex's patch format, which GPT models are trained on: add, delete, update and rename any number of files in one call. Every file is computed before any is written, so a patch that does not apply changes nothing, and if writing fails part way, the files already written are put back. Hunks match exactly, then ignoring trailing or surrounding whitespace, then typographic punctuation; context lines keep the file's own text.

### Limit spending

```go
catalog, err := toll.NewCatalog(entries) // or toll.ImportLiteLLM
agent.Prices = catalog
agent.MaxCost = 2 * toll.Dollar
```

Each assistant message and compaction records its cost, `Outcome.Cost` and the `turn.completed` and `run.completed` events report the run's cost, and `Session.Cost` the session's. A run that reaches `MaxCost` ends with `StatusLimit` before its next request; a subagent gets what is left of its parent's budget and charges its cost to the parent's run. Without prices, costs are zero.

### Compact and fork

```go
s.Compact(ctx, "keep the migration plan") // also happens near the window limit
agent.Fork(ctx, "demo", "demo-alt", entryID)
```

`CompactionConfig` sets the reserve before the window limit and how much recent conversation is kept verbatim. A request that still overflows is compacted and retried once. `Fork` copies a session up to an entry, to try another direction.

### Test agents

```go
m := keeltest.New(
	keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Read", `{"file_path":"go.mod"}`)}},
	keeltest.Reply{Text: "It is module example.com/app."},
)
```

`keeltest.Model` answers each request with the next scripted reply and records the requests, so tests of tools, hooks and policies need no network.

## How it works

A session's log is the truth. `Submit` commits the user message, then each turn builds a request from the log, streams the model's answer while publishing deltas, and commits the assistant message. Tool calls are checked by hooks and the policy; consecutive read-only calls run in parallel, others one at a time, each with a `tool_start` entry committed first, and results are committed in call order. The loop ends when the model stops calling tools, a call waits for approval, the run is aborted, a hook or tool calls `Call.EndRun`, or `MaxTurns` is reached.

Requests are assembled for the model in use: results are placed right after their calls, with an error result for any that is missing; consecutive messages of one role are merged; thinking from another model is dropped; tool-call IDs are cleaned up for Anthropic, with cache breakpoints on the system prompt, the tools and the last message; images become a note for models without vision. After a compaction, the request holds the summary and the entries kept after it.

`FileStore` writes each entry as one line with one write and an fsync, repairs a torn last line on the next append, and lists sessions with their titles. `sqlstore` writes each append in one transaction. `MemoryStore` keeps them in memory. Any `Store` with atomic appends works.

## Guarantees and limits

- Nothing reaches subscribers, tools or the model before it is in the store. If the process dies, the log says what happened up to the last committed entry.
- A non-idempotent call that started and has no result is never rerun automatically; the model is told its outcome is unknown.
- A call runs only after the policy allowed it or an approver said yes; with no approver, calls that need approval are denied.
- Queued input is taken in at least once: if the process dies after the run took it in but before that was stored, the next process takes it in again.
- Without a sandbox, which is the default of the library but not of the `keel` command, Bash runs with your permissions. Rules restrict what the model may ask for, not what an allowed command does; in a sandbox, commands still read every file that `DenyRead` does not list, also those that `Read` rules deny.
- The domain proxy filters by host name only, and only for clients that use the proxy variables; others stay offline. An allowed host that resolves to a private address is still reached.
- Token estimates between responses are approximations (bytes divided by four).

## API at a glance

| | API |
| --- | --- |
| Agent | `Agent`, `CompactionConfig`, `Agent.Open`, `Agent.Fork`, `ErrNoModel` |
| Sessions | `Session`, `Input`, `Run`, `Outcome`, `Status`, `Submit`, `Resume`, `Resolve`, `Abort`, `Compact`, `SetModel`, `Subscribe`, `Pending`, `Queue`, `Queued`, `Entries`, `Messages`, `ErrBusy`, `ErrNotPending` |
| Models | `Model`, `ModelInfo`, `IsContextOverflow`; `model.Provider`, `model.New`, `model.Anthropic`, `model.OpenAI`, `model.OpenAIResponses`, `model.Gemini`, `model.Compatible`, `model.Lookup` |
| Tools | `Tool`, `ToolSpec`, `Func`, `Call`, `Call.EndRun`, `Result`, `Text`, `Errorf`, `Scoper`, `Scope`, `State`, `TaskTool`, `Subagent`, `GeneralPurpose` |
| Coding tools | `tools.Files`, `tools.Shell`, `tools.WebFetch`, `tools.Read`, `tools.Write`, `tools.Edit`, `tools.ApplyPatch`, `tools.Glob`, `tools.Grep`, `tools.Bash`, `tools.StopBackgroundShells`, `tools.TodoWrite`, `tools.Todos` |
| Undo | `tools.Checkpoints`, `tools.NewCheckpoints`, `tools.FileChange`, `tools.Changes`, `Checkpoints.Restore`, `Checkpoints.Rewind`, `tools.LastPrompt`, `tools.ErrConflict` |
| Cost | `Agent.Prices`, `Agent.MaxCost`, `Message.Cost`, `Outcome.Cost`, `Session.Cost` |
| Permissions | `Policy`, `Mode`, `Rule`, `ParseRule`, `Effect`, `Approver`, `ApproverFunc`, `ApprovalRequest`, `Approval`, `Decision`, `ErrPending`, `Policy.ReadDenied`, `Call.ReadRules`, `Glob` |
| Hooks | `Hooks`, `ToolVerdict` |
| Memory | `memory.New`, `memory.Options`, `Memory.Attach`, `Learn`, `LearnLater`, `Wait`, `Facts`, `Pending`, `Accept`, `Reject`, `Find`, `Forget`, `History`, `Handoffs`; `memory.NewQueue`, `memory.QueueOptions`, `Queue.Run`, `Delete`, `Backlog`; `memory.Cost`, `memory.WriteSkill`, `memory.Embedder`; `Input.Context`, `Message.Context` |
| Log | `Store`, `Lister`, `FileStore`, `MemoryStore`, `Entry`, `EntryKind`, `Message`, `ToolResult`, `Compaction`, `Title`, `ValidSessionID`; `sqlstore.New`, `sqlstore.Config`, `sqlstore.Store` |
| Events | `Event`, `EventType`, `CallInfo` |
| Others | `sandbox.Policy`, `sandbox.Command`, `sandbox.AllowsDomain`; `mcp.Connect`, `mcp.ConnectAll`; `project.Load`, `project.Instructions`, `project.Skills`, `project.SkillTool`, `project.SystemPrompt`; `keeltest.New` |

Run `go doc -all .` to view the API.

## Works with

- [loom](https://github.com/luminyra/loom) is the request and event format, and encodes each provider's dialect.
- [amber](https://github.com/luminyra/amber) keeps the memories, in SQLite or PostgreSQL.
- [cask](https://github.com/luminyra/cask) carries `sqlstore` to PostgreSQL, MySQL and SQLite, in your transactions.
- [dock](https://github.com/luminyra/dock) serves your service's actions as MCP tools, which keel's MCP client calls.
- [tide](https://github.com/luminyra/tide) or your own store can hold approvals that an `Approver` leaves pending.
- [weir](https://github.com/luminyra/weir) can sit between keel and the providers, via `ANTHROPIC_BASE_URL` or a provider's `base_url`.

## Versioning

keel follows [Semantic Versioning](https://semver.org). Before 1.0, minor versions may change the API and the log format; [CHANGELOG.md](CHANGELOG.md) says what changed.

## Contributing

Issues and pull requests are welcome. Run `make check` before sending a change, and `make integration` (Docker) after touching `sqlstore`.
