// Package memory gives a keel agent a memory that outlives its sessions.
// Facts live in an [amber] store: a SQLite file on one machine, or
// PostgreSQL for a service.
//
// Four things happen around a session:
//
//   - Recall. Each prompt is searched for, and the facts that bear on it go
//     to the model with the prompt. A session starts with the user's
//     preferences and the project's constraints.
//   - Learning. A model reads what the user and the agent said and keeps what
//     later sessions need. New facts are stored; changes to known ones and
//     lessons wait until a person accepts them.
//   - Tools. The model can Remember, Recall and Forget by itself.
//   - Handoffs. WriteHandoff records where the work stands, and a later
//     session, or another agent on the same store, goes on with TakeHandoff.
//
// Learning reads messages and the arguments of tool calls, never tool results.
// What a web page or a file says can still get in when the agent repeats it, or
// is talked into calling Remember; an ask rule for Remember has a person
// confirm each call. Texts that look like secrets are not stored, by patterns
// that do not catch every one.
//
//	store, err := amber.Open(ctx, "memory.db") // import a SQLite driver
//	mem, err := memory.New(memory.Options{Store: store, Project: "shop", User: "ann"})
//	mem.Attach(agent) // before opening sessions
//	...
//	_, err = mem.Learn(ctx, session) // when a session ends or goes idle
//	err = mem.Wait(ctx)              // before the program exits
//
// A service with many users learns through a [Queue] instead.
package memory
