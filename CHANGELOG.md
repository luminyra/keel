# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.2.0] - 2026-12-16

Released as `v0.2.0`.

### Added

- Queued input is durable: `KindQueued` and `KindDropped` entries, `Message.Queued`, `Session.Queue`, `Queued` and the `input.queued` event. A reopened session finds its queue, `Resume` takes it in, and request IDs of queued input still deduplicate after a restart.
- `sandbox.Policy.Domains`: a filtering HTTP proxy lets sandboxed commands reach listed hosts and nothing else, on macOS directly and on Linux through socat. `sandbox.AllowsDomain` and `sandbox.BlockedMessage`.
- Leaving the sandbox with approval: the Bash tool offers `dangerously_disable_sandbox` when commands are sandboxed, flags results that look like sandbox denials (`BashDetails.SandboxDenied`), and `Scope.Unsandboxed` makes such calls always ask a person. `BashOptions.Strict` turns the option off.
- Package `sqlstore`: a `keel.Store` and `keel.Lister` on PostgreSQL, MySQL and SQLite through cask, tested in the new `integration` module.
- `keel.Title`, the session title an entry gives.
- Command `keel`: `[sandbox] domains` and `strict`; the REPL takes in input left queued; the RPC `state` reports the queue; approvals without a rule to add no longer offer "always".

### Changed

- `Session.Submit` returns after the input is stored. An input that arrives while tool calls of the last response are unfinished waits in the queue until they have results.

## [0.1.0] - 2026-12-16

Released as `v0.1.0`.

### Added

- `Agent` and `Session`: the agent loop over the loom IR, with runs, steering and follow-up input, idempotent submits by request ID, abort, turn limits and outcomes.
- Durable sessions: every step is committed to a `Store` before it is published; `FileStore` (JSON Lines, fsync, torn-line repair, listing) and `MemoryStore`; crash recovery with `Session.Resume`; `Agent.Fork`.
- Tools: `Tool`, `ToolSpec`, `Func[In]` with strict decoding and `Validate`, parallel read-only calls, progress, details for interfaces, recovered panics.
- Permissions: deny, ask and allow rules with command, path and domain patterns; modes `default`, `acceptEdits`, `plan`, `dontAsk` and `bypassPermissions`; `Approver` with synchronous answers or `ErrPending`, stored approvals and decisions, and session rules from "always allow".
- `Hooks` for prompts, requests, tool calls, results, stops and compactions.
- Automatic and manual compaction with a structured summary, and one retry after a context overflow.
- Subagents with `TaskTool`.
- Package `model`: Anthropic, OpenAI Chat Completions and Responses, Gemini and compatible providers, with retries and idle timeouts.
- Package `tools`: Read, Write, Edit, Glob, Grep, Bash with background jobs, BashOutput, KillShell and WebFetch.
- Package `sandbox`: Seatbelt on macOS and bubblewrap on Linux.
- Package `mcp`: an MCP client over stdio and Streamable HTTP that turns server tools into keel tools.
- Package `project`: AGENTS.md and CLAUDE.md instructions, skills and the Skill tool, system prompts.
- Package `keeltest`: a scripted model for tests.
- Command `keel`: one-shot prompts with text or JSON events, a line-based conversation with approvals, a JSON Lines RPC protocol, TOML configuration, Claude Code-style command hooks and project trust.
