package model

import (
	"context"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/luminyra/loom"
	"github.com/luminyra/loom/anthropic"
	"github.com/luminyra/loom/gemini"
	"github.com/luminyra/loom/openai"
	"github.com/luminyra/loom/responses"
)

// Provider is an HTTP endpoint that speaks one loom dialect, with its
// credential. A Provider is safe for concurrent use once configured.
type Provider struct {
	// Dialect is the API the endpoint speaks.
	Dialect loom.Dialect
	// BaseURL is the scheme and host of the endpoint, optionally with a
	// path prefix, such as "https://api.deepseek.com" or
	// "http://localhost:8080/openai". When its last path segment is an API
	// version, such as "/v1", "/v1beta" or "/api/v3", it replaces the
	// version the dialect would add; otherwise the dialect's version is
	// appended. Empty uses the dialect's official endpoint.
	BaseURL string
	// APIKey is the credential, sent the way the dialect expects: x-api-key
	// for Anthropic, x-goog-api-key for Gemini, a bearer token otherwise.
	// Empty sends none.
	APIKey string
	// Header holds extra request headers, such as anthropic-beta or an
	// organization ID. They override the defaults.
	Header http.Header
	// Client sends the requests. Nil uses a client without a timeout;
	// streams are bounded by IdleTimeout instead.
	Client *http.Client
	// MaxRetries is how often a request that failed before any output is
	// retried. Zero is 4; a negative value disables retries.
	MaxRetries int
	// IdleTimeout is the longest gap allowed between two stream events, and
	// before the first. Zero is 300 seconds.
	IdleTimeout time.Duration
	// OnRetry, when not nil, is called before each retry with the attempt
	// number (1 for the first retry), the wait and the error.
	OnRetry func(attempt int, wait time.Duration, err error)

	// sleep waits for d; tests replace it.
	sleep func(ctx context.Context, d time.Duration) error
}

// Anthropic returns a provider for the Anthropic Messages API.
func Anthropic(key string) *Provider { return &Provider{Dialect: anthropic.Dialect, APIKey: key} }

// OpenAI returns a provider for the OpenAI Chat Completions API.
func OpenAI(key string) *Provider { return &Provider{Dialect: openai.Dialect, APIKey: key} }

// OpenAIResponses returns a provider for the OpenAI Responses API.
func OpenAIResponses(key string) *Provider {
	return &Provider{Dialect: responses.Dialect, APIKey: key}
}

// Gemini returns a provider for the Gemini API.
func Gemini(key string) *Provider { return &Provider{Dialect: gemini.Dialect, APIKey: key} }

// Compatible returns a provider for an OpenAI Chat Completions compatible
// endpoint, such as DeepSeek, Moonshot, Ollama or a model gateway.
func Compatible(baseURL, key string) *Provider {
	return &Provider{Dialect: openai.Dialect, BaseURL: baseURL, APIKey: key}
}

// Dialects maps the dialect names a configuration may use to dialects:
// "anthropic", "openai", "responses" and "gemini".
var Dialects = map[string]loom.Dialect{
	anthropic.Dialect.Name(): anthropic.Dialect,
	openai.Dialect.Name():    openai.Dialect,
	responses.Dialect.Name(): responses.Dialect,
	gemini.Dialect.Name():    gemini.Dialect,
}

var officialBase = map[string]string{
	anthropic.Dialect.Name(): "https://api.anthropic.com",
	openai.Dialect.Name():    "https://api.openai.com",
	responses.Dialect.Name(): "https://api.openai.com",
	gemini.Dialect.Name():    "https://generativelanguage.googleapis.com",
}

var versionSegment = regexp.MustCompile(`^v\d+([a-z]+\d*)?$`)

// endpoint returns the URL that streams a response from model.
func (p *Provider) endpoint(model string) string {
	name := p.Dialect.Name()
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = officialBase[name]
	}
	version := "v1"
	if name == gemini.Dialect.Name() {
		version = "v1beta"
	}
	if i := strings.LastIndexByte(base, '/'); i < 0 || !versionSegment.MatchString(base[i+1:]) {
		base += "/" + version
	}
	switch name {
	case anthropic.Dialect.Name():
		return base + "/messages"
	case responses.Dialect.Name():
		return base + "/responses"
	case gemini.Dialect.Name():
		return base + "/models/" + model + ":streamGenerateContent?alt=sse"
	}
	return base + "/chat/completions"
}

// header returns the request headers.
func (p *Provider) header() http.Header {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	h.Set("User-Agent", "keel")
	switch p.Dialect.Name() {
	case anthropic.Dialect.Name():
		h.Set("anthropic-version", "2023-06-01")
		if p.APIKey != "" {
			h.Set("x-api-key", p.APIKey)
		}
	case gemini.Dialect.Name():
		if p.APIKey != "" {
			h.Set("x-goog-api-key", p.APIKey)
		}
	default:
		if p.APIKey != "" {
			h.Set("Authorization", "Bearer "+p.APIKey)
		}
	}
	for k, vs := range p.Header {
		h[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	return h
}

func (p *Provider) client() *http.Client {
	if p.Client != nil {
		return p.Client
	}
	return http.DefaultClient
}

func (p *Provider) maxRetries() int {
	switch {
	case p.MaxRetries < 0:
		return 0
	case p.MaxRetries == 0:
		return 4
	}
	return p.MaxRetries
}

func (p *Provider) idleTimeout() time.Duration {
	if p.IdleTimeout > 0 {
		return p.IdleTimeout
	}
	return 300 * time.Second
}

func (p *Provider) wait(ctx context.Context, d time.Duration) error {
	if p.sleep != nil {
		return p.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// maxBackoff caps the wait between retries.
const maxBackoff = 60 * time.Second

// backoff returns the wait before retry attempt n (1-based): the server's
// hint when it gave one, otherwise exponential from one second with
// jitter.
func backoff(n int, hint time.Duration) time.Duration {
	if hint > 0 {
		return min(hint, maxBackoff)
	}
	d := time.Second << min(n-1, 6)
	d = d*3/4 + time.Duration(rand.Int64N(int64(d/2)+1))
	return min(d, maxBackoff)
}

// retryAfter reads the server's retry hint from a response's headers.
func retryAfter(h http.Header, now time.Time) time.Duration {
	if v := h.Get("Retry-After-Ms"); v != "" {
		if ms, err := time.ParseDuration(strings.TrimSpace(v) + "ms"); err == nil && ms > 0 {
			return ms
		}
	}
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := time.ParseDuration(v + "s"); err == nil {
		return max(secs, 0)
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}
