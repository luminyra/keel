// Package model talks to language models over HTTP for keel. It implements
// [keel.Model] for every API that loom translates: the Anthropic Messages
// API, OpenAI Chat Completions and Responses, and Gemini, plus any OpenAI
// compatible endpoint such as DeepSeek, Moonshot, Ollama or a model
// gateway.
//
// A [Provider] is an endpoint with its credential; [New] makes a [Model] of
// it:
//
//	claude := model.New(model.Anthropic(os.Getenv("ANTHROPIC_API_KEY")),
//		keel.ModelInfo{Name: "claude-sonnet-5-5"})
//	agent := &keel.Agent{Model: claude}
//
// loom encodes the request and decodes the event stream; this package adds
// the transport. A Model streams every request, passes the events on as
// they arrive and assembles the complete response. A request that fails
// before any output is retried on rate limits, overload, server errors,
// timeouts and broken connections, waiting as long as the server's
// Retry-After asks or backing off exponentially, up to a minute. A stream
// that is silent for longer than [Provider.IdleTimeout] fails with
// [ErrIdleTimeout].
//
// [Lookup] supplies default context windows and output limits for common
// model families when a [keel.ModelInfo] leaves them zero.
package model
