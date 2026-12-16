// Package mcp connects a keel agent to Model Context Protocol servers. It
// is an MCP client: [Connect] starts a server program that speaks MCP over
// its standard input and output, or reaches a server over the Streamable
// HTTP transport, completes the handshake, and [Client.Tools] turns the
// server's tools into keel tools named mcp__<server>__<tool>.
//
// Tool annotations carry over: a tool with readOnlyHint is read-only to the
// agent, so its calls run in parallel and need no approval inside the
// working directory; idempotentHint makes a call safe to repeat after a
// crash. Permission rules match the names, for example "mcp__github__*".
//
// Text, image and resource content becomes loom parts; structured content
// is kept as the result's details and shown to the model when there is no
// text. Canceling a call's context sends notifications/cancelled.
//
// The client negotiates protocol revisions 2025-11-25, 2025-06-18 and
// 2025-03-26. It answers the server's ping requests and notes
// notifications/tools/list_changed in [Client.Stale]; it declines sampling,
// elicitation and roots requests.
package mcp
