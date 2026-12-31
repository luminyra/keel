# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.10.0] - 2026-12-31

Released as `v0.10.0`.

### Changed

- The `keel` command runs shell commands in a `workspace-write` sandbox without network by default. Commands that need more, such as `git commit` or a download, ask to run outside it, and do not run with `-p`: open hosts with `domains` or `network`, directories with `writable`, or turn the sandbox off with `--sandbox off` or `mode = "off"` under `[sandbox]`. On Linux it needs `bubblewrap`; keel does not start without a working sandbox unless it is off. The library's default is unchanged.
- A `[sandbox]` section of a trusted project that sets no `mode` adds its `network`, `domains`, `writable` and `strict` to those of the user instead of being ignored.

### Fixed

- `writable` of the sandbox takes `~/` for the home directory, and relative paths start at the working directory of the agent, not that of the process.

## [0.9.0] - 2026-12-31

Released as `v0.9.0`.

### Added

- `tools.CommandScope` returns the permission scope of a shell command line, for tools of your own that run them, and `Scope.Unclear` reports that a line has syntax keel does not follow in full.

### Changed

- In the Linux `workspace-write` sandbox, processes that a command leaves behind end with it; use `run_in_background` for those. Commands fail if `.git` or `.keel` of a workspace is a symbolic link.
- Bash runs without approval only lines in a small, plain part of the shell's language. Loops, `if`, subshells, `time ls` and `LANG=C ls` now ask, even if they only read. Here-documents, arithmetic, `${x:-y}` and its like, `$'...'`, words continued on the next line, assignments without a command, options that keel does not know, `go list` and `go doc` with modules to look up, and shells not named `bash`, `sh` or `dash` need approval. Plain lines such as `git status`, `ls`, `grep` and `cat file | head` run as before.
- When a line has syntax that keel does not follow, allow rules with a pattern do not cover it, and if there are deny or ask rules with a pattern for Bash, it asks in every mode; `plan` and `dontAsk` deny it. Among this syntax are arithmetic with variables, `${x@P}`, `${!x}`, words after the target of `&>`, function definitions, arrays, `x+=y`, `time` before a variable assignment, and text that is not ASCII after a change of the locale. A brace expansion such as `git {push,x}` asks if a deny or ask rule may match it, and so does a command with hundreds of arguments after `env`, `xargs` and the like.
- `SplitCommands` lists assignments that have no command, also of harmless variables: `LANG=C; ls` is two commands.
- WebFetch refuses redirects to URLs of more than 8 KiB. When resolving the links of a page has added 32 MiB to its text, the rest stay as the page has them.

### Fixed

- Glob and Grep reject a glob of more than 4096 bytes, or whose braces stand for more than 1000 patterns, and matching one with many `**` no longer takes exponential time.
- WebFetch converts HTML in time that grows with the size of the page alone, and stops when the run is aborted. It shows at most 16 levels of nested lists and quotes.
- When the command asks for approval, it shows all arguments of the call in full, among them the patch of apply_patch and those of MCP tools, and the real paths of files behind symbolic links. Long arguments are shortened visibly, and `v` shows them whole.
- The command prints control characters, and those that change the direction of text, as `\u001b` and the like instead of sending them to the terminal.
- `/undo` and `Checkpoints.Restore` write files back where they were changed. If a symbolic link leads elsewhere by now, they fail and change nothing. `/undo` lists the files it restored and removed.
- `tools.Changes`, and with it `/undo`, takes only changes that Write, Edit and apply_patch recorded, not what the results of other tools say.
- In the Linux sandbox, commands can no longer create `.git` and `.keel` in a workspace that has none, as was already so on macOS: an empty directory stands in their place while commands run. Where there is no git repository, commands get `-buildvcs=false` in `GOFLAGS`, as `go build` fails on such a directory. Programs that use `sandbox.Command` call the new `sandbox.Release` afterwards to remove it.
- Commands in the Linux sandbox have no capabilities when keel runs as root, so they cannot undo its mounts. On macOS, a `.git` or `.keel` that is a link protects what it leads to as well.
- Command lines are read as bash reads them: continued lines, quotes with escapes, here-documents and redirections without a command. The parser is tested against a real bash.
- Lines that run without approval no longer run the scripts in git's hooks directory, do not read `RIPGREP_CONFIG_PATH`, and download no modules, toolchains or git objects: `GOPROXY` is `off` for them. `go list` no longer runs version control systems, which the project can configure to run its programs, nor changes `go.mod` with `-mod=mod` in `GOFLAGS`.
- A command asks if its program, or the shell, lies in the working directory or is the stand-in of a version manager such as mise, asdf or pyenv, which runs what a file of the project names. If `go`, `node` or the C compiler that `go` uses is such a stand-in on your machine, `go list` and `node --version` now ask. Lines with `git`, `go` or a version command that run without approval do so without the entries of `PATH` in the working directory.
- On Linux, `sandbox.Command` fails if the `bwrap` or `socat` that `PATH` leads to is in a directory that commands can write to.
- A `BashOptions.Shell` without a path is looked up in the `PATH` of the program that uses keel, also in the sandbox, not in that of `BashOptions.Env`.
- `lsof` without `-n`, `terraform version`, `kubectl version`, `docker version`, `npm version` and git formats and sorting with signatures ask, as they go to the network or run gpg. So do lines beyond ASCII in a locale such as `zh_CN.GBK`.
- Commands with options or operands that run other commands no longer count as read-only, among them some of `test`, `printf`, `rg`, `wait` and `lsof`, and version commands that run a file or target of the project.
- Deny and ask rules for Bash also cover a command that is quoted, follows a variable assignment, is named by its path or runs through `env`, `command`, `time`, `xargs`, `sudo` and the like.

### Dependencies

- Requires `loom v0.8.0`.

## [0.8.1] - 2026-12-31

Released as `v0.8.1`.

### Fixed

- A panic during a run, such as in a model, hook, approver, store or subscriber, no longer ends the program. The run fails with an error, its stack goes to `Agent.Logger`, and the session stays usable: open tool calls get a result, queued input is kept and calls with side effects are not repeated.
- Read holds only the part of a line that it shows, so a file that is one huge line no longer exhausts memory. Its output is unchanged.
- Grep and Glob hold only the results that they show, however many there are, and Grep and image reads stop at the size limit if a file grows meanwhile. Only the first 1 MiB of a `.gitignore` file counts.

## [0.8.0] - 2026-12-29

Released as `v0.8.0`.

### Dependencies

- [`keel`](https://github.com/luminyra/keel/compare/v0.7.1...v0.8.0) updates its Go module dependencies, including `cask v0.8.1`, `codec v0.7.1`, `resil v0.8.1`, `toll v0.5.0`.

### Added

- `TrustReadOnly` of `mcp.Server`, and `trust_read_only` under `[mcp.<name>]` in the user's configuration, let the tools a server marks as read-only run without approval. The configuration of a project cannot set it, even when the project is trusted.

### Changed

- **Breaking:** MCP tools with `readOnlyHint` need approval like all other MCP tools, as the hint is only the server's word. They are no longer read-only to the agent: `plan` mode and `dontAsk` mode without an allow rule deny them, and so do `keel -p` and programs without an `Approver`; their calls do not run in parallel, and after a crash they run again only with `idempotentHint`. To go back to not asking, trust the server as above, or add an allow rule such as `mcp__github__list_issues`. Even then a tool marked with both `readOnlyHint` and `destructiveHint` asks.

## [0.7.1] - 2026-12-28

Released as `v0.7.1`.

### Changed

- The CLI checks simple hook matchers without allocating a list of all alternatives.

## [0.7.0] - 2026-12-27

Released as `v0.7.0`.

### Added

- Expose built-in model provider settings, prefix matching and default model selection in the model package. The CLI and embedding client use the same definitions.

## [0.6.0] - 2026-12-27

Released as `v0.6.0`.

### Added

- The package `memory` gives agents a memory across sessions, kept by [amber](https://github.com/luminyra/amber) in SQLite or PostgreSQL: it recalls facts for each prompt, learns from conversations, holds changes for review, and passes handoffs between sessions.
- `memory.Queue` learns in the background for services with many users: jobs are kept in PostgreSQL or SQLite, wait until a session rests, run on any process, a few at once, and are limited per user and day.
- The command has this memory with `[memory]` in the configuration or `--memory`, off by default, with `/memories` and `/handoff`, and `memories`, `review_memory` and `forget_memory` in the RPC protocol.
- `Input.Context` and `Message.Context` hold text for the model that the person did not write. `Message.Text`, titles and compaction summaries leave it out.
- `Agent.Price` returns the cost of a request, and `model.OpenAIBaseURL` is the address of OpenAI's API.
- `tools/search` is the part of Glob and Grep that does not depend on where the files are: arguments, matching, `.gitignore` files and the text of the result. Tools of the same names whose files are elsewhere, such as in a remote sandbox, build on it. `tools.GlobDetails` and `tools.GrepDetails` are aliases of its types.
- `Scope.Aliases` are other paths of a call's files, for tools whose files are where keel cannot follow links itself, such as in a remote sandbox. Deny and ask rules cover them, and so does the protection of `.git` and `.keel`; they never allow a call or put it outside the working directory. `Approval.Paths` includes them.

### Fixed

- Write, Edit and apply_patch ask before they change a file in `.git` or `.keel` also when the working directory is a link that leads into one. Such calls ran without approval in `acceptEdits` mode or with an allow rule.

## [0.5.0] - 2026-12-23

Released as `v0.5.0`.

### Added

- `sqlstore.Store.CreateTables` creates the tables and indexes that do not exist, in the transaction in its context if there is one, for programs that do not add `Schema` to their migrations.
- `Call.EndRun` lets a `BeforeTool` or `AfterTool` hook, or a tool, end the run: calls that have not started are not run, the model is not asked again, and the run ends as `StatusAborted` with the reason in `Outcome.Error`. In a subagent it ends the parent's run too.
- `Policy.ReadDenied` reports whether a deny rule keeps a file from being read, for programs that build prompts, and `Call.ReadRules` which deny or ask rule does, for tools that walk directories. `project.InstructionOptions.Skip` leaves files out of the instructions.
- `sandbox.Policy.DenyRead`, and `deny_read` under `[sandbox]`, keep files and directories from sandboxed commands, which could read everything until now: no reading, writing, renaming, deleting or hard-linking, and no renaming of the directories above. The list is empty by default. It takes paths, not patterns, and entries that cannot be enforced are errors. Deny rules such as `Read(.env)` do not cover Bash and are not added to it.
- `tools.Options.Sandbox` tells the file tools which files `deny_read` lists, and `sandbox.Policy.Hides` other programs that change files.
- `tools.WebOptions.AllowInternal`, `allow_internal` under `[web]` and the flag `--allow-internal` name internal hosts, IP addresses and networks that WebFetch may fetch from.
- `project.InstructionOptions.AllowImports`, `allow_imports` in the user's config and the flag `--allow-import` name files and directories outside the project that its instruction files may import and its skills may link to. `InstructionOptions.Refused` is told what was left out.
- `Scope.Reads` tells which files a tool that writes also reads or gives away, so that `Read` rules cover them.
- `Approval.Paths` are the paths a waiting call would touch, among them where links lead.

### Changed

- **Behavior change:** WebFetch refuses internal addresses: loopback, private, link-local, carrier-grade NAT, multicast, unspecified and reserved ones. To fetch from a development server, allow it, for example with `--allow-internal localhost`. The error says how. See Security.
- **Behavior change:** deny rules for `Read` with a path, such as `Read(.env)` or `Read(secrets/**)`, cover every read-only tool that reports paths. Grep and Glob leave out denied files and return the rest; a call that names a denied file or directory is denied. Deny rules for `Grep` and `Glob` filter their results the same way. See Security.
- **Behavior change:** ask rules for `Read` with a path cover every read-only tool that reports paths, too. A Grep or Glob call that names such a file or directory asks for approval; before, only Read did. A search from a directory above leaves the files out without asking and says so; before, it returned them. Ask rules for `Grep` and `Glob` work the same way.
- **Behavior change:** a deny or ask rule that matches a directory covers everything in it, as in gitignore, for all tools that take paths. `Read(secrets)` or `Edit(vendor)` matched only a path of that very name, so files in the directory were not covered. Rules that end in `/*` now reach deeper, too: `Read(secrets/*)` covers `secrets/deep/key.txt`, and `Read(~/*)` your whole home. Allow rules are as before and cover only what their pattern matches.
- **Behavior change:** `@path` imports in the instruction files of a project load only files of the project, by where the path really leads. Before, `AGENTS.md` could import `@~/notes.md` or any other file. `keel` warns about what it left out and how to allow it; `project.Load` leaves it out silently. An `AGENTS.md` that is a link out of the project needs the same permission. Imports of your global instruction file are not restricted, unless it is in the project.
- **Behavior change:** Edit, Write and apply_patch refuse to change, replace, move or delete a file that a `Read` rule denies, with the same error whether it exists or not. They can still create one. Before, only Edit and `*** Move to:` did.
- **Behavior change:** ask rules for `Read` with a path cover the change of a file, too: Edit, Write and apply_patch ask before they change, replace, move or delete an existing one, in every mode. In `acceptEdits` mode they did not.
- **Behavior change:** a skill of the project is loaded only if its `SKILL.md` is in the project, by where the path really leads, or `allow_imports` names it. Your own skills may still be links to anywhere. `project.Skills` takes the working directory and `project.SkillOptions` instead of the directories to read, and `project.DefaultSkillDirs` is gone: write `project.Skills(dir, project.SkillOptions{})` for `project.Skills(project.DefaultSkillDirs(dir)...)`.
- **Behavior change:** a call that was approved while it waited (`ErrPending`) runs only if its paths still lead where they did when approval was asked for. If not, the rules decide anew, and may ask again.
- **Behavior change:** deny and ask rules for `Edit` with a path cover every tool that changes files, that is Write, apply_patch and your own tools with `ToolSpec.Edits`, in every mode. With only `Edit(vendor)` denied, Write and apply_patch could change `vendor`, in `acceptEdits` mode without asking. If you denied `Edit` for a path but relied on Write there, that is now denied, too. Allow rules, rules for `Write` or `apply_patch`, and `Edit` without a path are as before and cover one tool.
- **Behavior change:** Edit, Write and apply_patch refuse to change files that the sandbox's `deny_read` lists. In a program, set `tools.Options.Sandbox`.
- **Behavior change:** `ParseRule` fails for patterns of the file tools and WebFetch that have braces, commas, quotes or spaces around them, `!`, unclosed brackets or no `domain:`, and says what to write. Most such rules matched nothing, so a deny rule like `Read({.env,x})` protected nothing. **Rules for names that really have commas or braces did work and must be changed:** `Read(a,b.txt)` is now `Read(a\,b.txt)`, and `Edit(app/{id}/**)` is `Edit(app/\{id\}/**)`. The error says what to write. `keel` does not start with such a rule. It warns about rules that name no tool, such as `read(.env)`.
- **Behavior change:** deny and ask rules ignore case where the file system does. A rule such as `Read(Makefile)` now also covers `makefile` on a Mac.
- `sqlstore` requires cask v0.8.0, for `cask.SplitName`.
- `sqlstore.Store.List` returns the 1,000 most recently updated sessions instead of all of them, and reads them with their titles in one query instead of one query per session.
- The sandbox's network proxy keeps connections for plain HTTP requests instead of dialing for each one. HTTPS goes through tunnels and is not affected.

### Removed

- `ErrToolNotFound`. Nothing returned it: a call to a tool the agent does not have gets an error result that says so.

### Fixed

- "Always allow" for a file in a directory whose name has `*`, `?`, `[` or `\` in it, such as `app/[slug]`, covers that directory. The rule matched nothing, so the next call asked again.
- Behind a proxy, WebFetch waits two seconds at most for the local DNS before it leaves a name to the proxy. Where DNS never answered, every fetch failed after 30 seconds.
- Rules such as `WebFetch(domain:bücher.example)` match the host however it is written: in Unicode, in its `xn--` form or with a trailing dot. IP addresses match in all their forms: a rule for `[::1]`, `2606:4700::1111` or `1.1.1.1` could be passed by with `::1`, `2606:4700:0::1111` or `::ffff:1.1.1.1`.
- `Write` and `apply_patch` create the file that a dangling symbolic link names. They replaced the link with a file, though the permission rules were checked for the file it names.
- `kimi-k3` models, `kimi-k3.1-pro` among them, have a context window of 1,048,576 tokens, accept images and answer with up to 131,072 tokens, the API's default. They were taken for K2 models, with 256,000 tokens and no images.
- Grep and Glob search a directory that is a symbolic link. They found nothing in it, also when it was the working directory.
- `keel` picks a default model, `kimi-k3.1-pro`, when `MOONSHOT_API_KEY` is the only key set. It said that no model was configured.
- `keel` honors `"continue": false` and `stopReason` in the output of command hooks, as Claude Code does. They were read and ignored, so the run went on. A `pre_tool_use` or `post_tool_use` hook ends the run, `user_prompt_submit` rejects the prompt, and `stop` lets the run finish whatever other stop hooks want.
- Grep and Glob say so when directories were left out because the system allows no more open files, as in trees of a thousand levels. Glob lists files whose path is too long to look up; it left them out without a word.
- `ParseRule` no longer suggests a rule that it rejects itself, as for `Read(a{b)`, or one that covers every call of the tool, as for `Read(.env,)`.

### Security

- A repository could put any file you can read into the system prompt, and so send it to the model provider, with an `@path` import in `AGENTS.md`. See Changed.
- A repository could do the same with a skill that is a link: with `.claude/skills/help/SKILL.md` leading to `~/.aws/credentials`, the model got the credentials as the text of the skill, without approval. With a link as `.git/HEAD`, a downloaded directory could put the start of a file into the system prompt as the name of the branch. The branch is now read only if `HEAD` is a regular file with a commit or a valid branch name of at most 255 bytes. See Changed.
- In `acceptEdits` mode, apply_patch could move a file that an ask rule for `Read` covers to where it could be read without asking, or tell by a patch that fits or not what is in it.
- An approval could be used for another file: if a link on the path of a waiting call was changed before the answer came, and the call continued in another process, it read the file the link led to by then. A Write that ran again after a crash was not checked again at all.
- WebFetch fetched whatever address the model gave it, such as `http://169.254.169.254/` or an admin port on localhost. It now checks the address of each connection, with the guard of trans, so that DNS names and redirects do not lead inside either. Behind a proxy it checks what names resolve to locally; the README says what is left to the proxy.
- `Read` deny rules could be passed by: Grep on the file or a directory above it; Glob, for names; another case, such as `.ENV`, or another Unicode form of the name, on file systems that take them for the same file; `/private/tmp/…` for a file beneath `/tmp` on macOS, and the like, when the working directory or the rule was reached through a symbolic link; links whose target has `..` after another link; `*** Move to:` in apply_patch; `@path` imports in instruction files and skills, whose text went into the system prompt. Edit, Write and apply_patch rules had the same gaps with case and links.
- A command in the background could turn a symbolic link elsewhere between the check of the permission rules and the use of the file. Read and Grep then returned the content of denied files, or of files outside the project that need approval, and Edit, Write and apply_patch changed or deleted them. The file tools now go to where the path led when it was checked and follow no link on the way, also when they create directories. Instruction files and skills are read the same way.
- Behind a proxy, WebFetch let internal addresses through that were written in other characters, such as `https://１２７.０.０.１/`: it checked the host as written, and the proxy got `127.0.0.1`.
- WebFetch refuses `::ffff:0:a.b.c.d`, an IPv4 address in translated form, when the IPv4 address is internal (with trans v0.8.0).
- `allow_internal` rejects entries that had no effect, such as `127.1` or `localhost,foo`, and networks with bits beyond their prefix, such as `127.0.0.1/8`, which allowed more than they seem to.
- apply_patch told whether a line was in a file that `Read` rules deny, by applying or not finding it, and Write that the file existed. While keel wrote a file of `deny_read`, a command in the background could read the temporary copy, and on Linux the new file.
- On macOS, rules did not see a file named by one of the system's other paths, such as `/System/Volumes/Data/…`, `/.nofollow/…` or `/.vol/…`, or by a link to one, and `deny_read` entries written that way had no effect. An entry whose real path the system does not tell is now an error.
- Rules with wildcards, such as `Read(config*)`, could be passed by with another Unicode form of the name, such as `conﬁg.json` with a ligature, and `Read(é*)` missed files whose name has `é` as two characters.
- Edits in `.GIT` or `.Keel` ask for approval, as those in `.git` and `.keel` do, where the file system takes them for the same directory.
- Path rules with a leading `./` or `/` apply to dotfiles. `Read(./.env)`, `Edit(/.env)` or `Write(./.github/**)` lost the dot along with the prefix and matched nothing, so a deny or ask rule was skipped without a word, and `./.env` matched a file named `env` instead.
- Path rules also hold when they contain `../`, `.//` or `/./`, when they end in `/` after a `./`, `/`, `~/` or `//` prefix, such as `Read(~/.ssh/)`, and when the name of the working directory contains `*`, `?`, `[` or `\`. Such rules matched nothing, or `./../x` a file inside the working directory. Allow rules written this way now take effect too, so review them.

## [0.4.3] - 2026-12-22

Released as `v0.4.3`.

### Fixed

- OpenAI's 12-hour cache writes are charged at a price's `cache_write_1h` instead of `cache_write` (loom v0.7.1, toll v0.4.6).
- Requests to Claude leave out the sampling settings and forced tool choices that the newest models answer with status 400 (loom v0.7.1).

## [0.4.2] - 2026-12-22

Released as `v0.4.2`.

### Changed

- Claude 4.6 and later get adaptive thinking with an effort instead of a token budget, which the newest models reject, and JSON schemas go to Anthropic as `output_config.format` (loom v0.7.0).
- An event of a model's stream may be up to 64 MiB, so that a generated image does not break it.

### Fixed

- Images that a Gemini model generates are kept in the answer.
- Usage counts one-hour Claude cache writes, cache writes of the Responses API and xAI's separate reasoning tokens in full, parallel tool calls sent at one index stay apart, and a Responses stream with an unknown item keeps its usage (loom v0.7.0).

## [0.4.1] - 2026-12-21

Released as `v0.4.1`.

### Changed

- Built against the latest Luminyra libraries: loom v0.6.1, cask v0.7.0, codec v0.6.0, conc v0.5.1, memo v0.9.2, resil v0.7.1, toll v0.4.4 and veto v0.3.3.

### Fixed

- Thinking turned off is sent as effort `none` to Chat Completions and Responses models, so they no longer think at their default effort (loom v0.6.0).

## [0.4.0] - 2026-12-20

Released as `v0.4.0`.

### Security

- tools: the Bash read-only classifier no longer lets these run without approval: commands after variable assignments such as `GIT_EXTERNAL_DIFF=x git diff`, `GIT_CONFIG_COUNT=…`, `PATH=…` or `LD_PRELOAD=…` (only `LANG`, `LC_*`, `TZ` and a few display variables stay harmless); substitutions inside `$((…))` and `${…}`; `git grep -O`/`--open-files-in-pager`; abbreviated long options such as `git diff --out=f` or `sort --compress=sh`; `git --git-dir`/`--work-tree`; commands named by a path outside `/bin`, `/usr/bin`, `/sbin` and `/usr/sbin`, such as `./ls`; `tree -o`/`-R`, `sort --compress-program`, `go list -toolexec`/`-exec`/`-export`/`-compiled`, `go doc -http`, `printf -v`, `file -C`, `date --set`; `cat <>file`, which creates the file; and, for commands other than plain readers such as `cat` and `grep`, words expanded from a glob or substitution, which could turn into options.
- tools: assignments other than harmless ones stay in the command text that permission rules match, so `Bash(git diff *)` no longer covers `GIT_EXTERNAL_DIFF=x git diff`. `SplitCommands` returns them too.
- tools: shell commands run with git's `safe.bareRepository=explicit`, so that a bare repository the agent wrote cannot configure programs for read-only git commands to run.
- tools: Read, Write, Edit, apply_patch, Glob and Grep report the path a symbolic link leads to besides the path given, so a link inside the working directory to a file outside counts as outside, and deny rules for the real path apply.
- Edits in `.git` and `.keel` directories ask for approval in every mode but `bypassPermissions`, even with allow rules or in `acceptEdits` mode; `plan` and `dontAsk` deny them.
- sandbox: workspace-write keeps `.keel` read-only as well as `.git`.

### Added

- tools: `StopBackgroundShells` kills the background shells the process started; `keel` calls it on exit.

### Fixed

- Session writes are serialized: the run loop, `Submit`, `Abort` and parallel tools no longer append to the store at once, which made the SQL store fail on duplicate sequence numbers and could order the in-memory log differently from the store.
- tools: Bash progress reports no longer buffer output without newlines without bound, or copy it on every write.
- tools: ended background shells are forgotten once BashOutput reported their end, and at most 16 unreported ones are kept.
- tools: apply_patch puts back the files it already wrote when a later write fails.
- tools: Write, Edit and apply_patch write through a symbolic link instead of replacing it with a file.
- tools: Read refuses FIFOs and devices instead of blocking.
- model: streamed text is assembled in a builder instead of by repeated string concatenation.
- keel: command hooks run in a process group that a timeout kills, and children that keep the output open no longer hold the hook past it.

## [0.3.2] - 2026-12-18

Released as `v0.3.2`.

### Changed

- model: `Retry-After` is read with `resil.ParseRetryAfter` from resil v0.7.0. Delay-seconds must be whole seconds in plain digits, so fractional values such as `1.5` and signed ones such as `+5` are now ignored and the exponential backoff applies; `Retry-After-Ms` still gives millisecond hints.
- Built against the latest Luminyra libraries: cask v0.6.0, conc v0.5.0, memo v0.9.1 and trans/sse v0.3.1, in the root and integration modules.

## [0.3.1] - 2026-12-18

Released as `v0.3.1`.

### Changed

- Built against the latest Luminyra libraries: toll v0.4.1 matches pricing windows on the wall clock and rejects negative factors, and memo v0.8.0 logs a Loader panic no caller waits for instead of crashing.

## [0.3.0] - 2026-12-16

Released as `v0.3.0`.

### Added

- Costs and budgets with toll: `Agent.Prices` and `Agent.MaxCost`, `Message.Cost`, `Compaction.Usage` and `Compaction.Cost`, `Outcome.Cost`, `Event.Cost` and `Session.Cost`. Subagents get the rest of their parent's budget and charge their cost to the parent's run; `TaskDetails.Cost`.
- `tools.TodoWrite` and `tools.Todos`: a task list the model keeps, stored in the log.
- `tools.ApplyPatch`: Codex's patch format, applied all or nothing, with tolerant matching.
- File checkpoints: `tools.Checkpoints` stores contents by SHA-256; Write, Edit and apply_patch list their `FileChange`s in their details; `Changes`, `Restore` (refusing to overwrite files changed since, `ErrConflict`), `LastPrompt` and `Rewind`, which restores a prompt's files and forks the session before it.
- Live tests against real APIs and Ollama, behind `KEEL_LIVE`.
- Command `keel`: `prices`, `prices_file`, `max_cost` and `--max-cost`, `apply_patch`; `/cost`, `/todos` and `/undo`; the task list is drawn as it changes; RPC `rewind` and the task list and cost in `state`; print mode reports the cost.

### Changed

- `Call.Decode` errors name the argument at fault and list the tool's arguments, without Go type names, so smaller models can correct their calls.
- apply_patch also accepts the patch as `patch` or `command`, as some models send it.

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
