package keel

import (
	"context"
	"errors"
	"strings"

	"github.com/luminyra/loom"
)

// Model is a language model the agent talks to. The model sub-package
// implements it over HTTP for every loom dialect; tests and embedders can
// implement it directly.
type Model interface {
	// Info describes the model.
	Info() ModelInfo
	// Stream sends req and passes the response's stream events to emit as
	// they arrive. It returns the complete response, or an error. An error
	// after some events were emitted means the response is incomplete. A
	// provider error is a *loom.Error. Retrying is the model's business:
	// the agent does not retry a failed request.
	Stream(ctx context.Context, req *loom.Request, emit func(loom.Event) error) (*loom.Response, error)
}

// ModelInfo describes a [Model].
type ModelInfo struct {
	// Name is the name the agent records in the session, such as
	// "claude-sonnet-5-5".
	Name string
	// Dialect is the API the model speaks, such as "anthropic". Thinking
	// signatures are only sent back to the dialect that issued them.
	Dialect string
	// Window is the context window in tokens. Zero disables automatic
	// compaction.
	Window int
	// MaxOutput is the default output limit in tokens. Zero leaves it to
	// the model.
	MaxOutput int
	// Images reports whether the model reads images. Image parts sent to a
	// model without it are replaced by a note.
	Images bool
}

// IsContextOverflow reports whether err is a provider error saying the
// request does not fit in the model's context window.
func IsContextOverflow(err error) bool {
	var le *loom.Error
	if !errors.As(err, &le) {
		return false
	}
	if le.Kind == loom.ErrorTooLarge {
		return true
	}
	if le.Kind != loom.ErrorInvalidRequest {
		return false
	}
	m := strings.ToLower(le.Message)
	for _, s := range []string{"context length", "context window", "context_length", "too many tokens", "prompt is too long", "maximum context", "input is too long", "exceeds the maximum"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}
