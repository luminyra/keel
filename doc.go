// Package keel is a runtime for coding agents: the loop that sends a
// conversation to a model, runs the tools it calls, and keeps going until the
// model has answered.
//
// An [Agent] holds the configuration: a [Model], the [Tool] set, a [Policy]
// for permissions, [Hooks], a [Store] and limits. [Agent.Open] returns a
// [Session], one conversation whose every step — messages, tool starts and
// results, approvals, decisions, compactions — is committed to the store as
// an [Entry] before anything else sees it. A session reopened after a crash
// continues where it stopped: [Session.Resume] reruns read-only and
// idempotent calls that had started, reports other interrupted calls to the
// model as having an unknown outcome, and answers an unanswered message.
//
// [Session.Submit] starts a run, or queues the input when one is running:
// steering input is taken between turns, follow-ups once the model is done.
// Queued input is stored too, so it survives a restart.
// Every step is published as an [Event] to [Session.Subscribe]rs, and the
// run ends with an [Outcome]: done, waiting for approval, aborted, out of
// turns, or failed.
//
// Before each call, the policy decides: deny, ask and allow rules in the
// style of "Bash(npm run *)" and "Edit(src/**)", a permission [Mode], and
// read-only tools inside the working directory run freely. A call that needs
// approval goes to the [Approver], which can answer at once or return
// [ErrPending]; the run then ends waiting, survives restarts, and continues
// when [Session.Resolve] has an answer for every pending call.
//
// Requests are built from the log in the loom IR, so a session can switch
// models and dialects mid-conversation. When the context window fills, the
// session compacts: a model-written summary replaces older entries, while
// the log keeps everything.
//
// Subpackages provide the parts of a coding agent: model (Anthropic,
// OpenAI, Gemini and compatible providers), tools (files, shell, web),
// sandbox (Seatbelt and bubblewrap, with a domain-filtering proxy), mcp
// (an MCP client), project (AGENTS.md instructions and skills), sqlstore
// (session logs in PostgreSQL, MySQL or SQLite) and keeltest (a scripted
// model for tests). The keel command in cmd/keel puts them together.
package keel
