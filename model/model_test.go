package model

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/loom"
	"github.com/luminyra/loom/anthropic"
	"github.com/luminyra/loom/gemini"
	"github.com/luminyra/loom/openai"
	"github.com/luminyra/loom/responses"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".sse")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func request() *loom.Request {
	return &loom.Request{
		Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.Part{loom.Text("weather in Lyon?")}}},
		Tools:    []loom.Tool{{Name: "get_weather", Parameters: []byte(`{"type":"object","properties":{"city":{"type":"string"}}}`)}},
	}
}

// recorder collects the events passed to emit.
type recorder struct {
	mu     sync.Mutex
	events []loom.Event
}

func (r *recorder) emit(e loom.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return nil
}

func (r *recorder) text(kind loom.EventKind) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, e := range r.events {
		if e.Kind == kind {
			b.WriteString(e.Text)
		}
	}
	return b.String()
}

// noSleep records waits instead of sleeping.
type noSleep struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (n *noSleep) sleep(ctx context.Context, d time.Duration) error {
	n.mu.Lock()
	n.waits = append(n.waits, d)
	n.mu.Unlock()
	return ctx.Err()
}

func TestDialects(t *testing.T) {
	tests := []struct {
		name    string
		p       *Provider
		model   string
		path    string
		auth    func(h http.Header) bool
		thought bool
	}{
		{"anthropic", Anthropic("k1"), "claude-sonnet-5-5", "/v1/messages",
			func(h http.Header) bool {
				return h.Get("x-api-key") == "k1" && h.Get("anthropic-version") == "2023-06-01"
			}, true},
		{"openai", OpenAI("k2"), "gpt-5.1", "/v1/chat/completions",
			func(h http.Header) bool { return h.Get("Authorization") == "Bearer k2" }, true},
		{"responses", OpenAIResponses("k3"), "gpt-5.1", "/v1/responses",
			func(h http.Header) bool { return h.Get("Authorization") == "Bearer k3" }, true},
		{"gemini", Gemini("k4"), "gemini-3-pro", "/v1beta/models/gemini-3-pro:streamGenerateContent",
			func(h http.Header) bool { return h.Get("x-goog-api-key") == "k4" }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream := fixture(t, tt.name)
			var gotBody []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.path {
					t.Errorf("path = %s, want %s", r.URL.Path, tt.path)
				}
				if tt.name == "gemini" && r.URL.Query().Get("alt") != "sse" {
					t.Errorf("gemini without alt=sse: %s", r.URL)
				}
				if !tt.auth(r.Header) {
					t.Errorf("auth headers: %v", r.Header)
				}
				gotBody, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, stream)
			}))
			defer srv.Close()
			tt.p.BaseURL = srv.URL
			m := New(tt.p, keel.ModelInfo{Name: tt.model})
			if m.Info().Dialect != tt.name || m.Info().Window == 0 {
				t.Fatalf("info = %+v", m.Info())
			}
			var rec recorder
			resp, err := m.Stream(t.Context(), request(), rec.emit)
			if err != nil {
				t.Fatal(err)
			}
			if tt.name != "gemini" && !strings.Contains(string(gotBody), tt.model) {
				t.Errorf("request body lacks model: %s", gotBody)
			}
			if got := rec.text(loom.EventText); got != "It's sunny, 18°C." {
				t.Errorf("streamed text = %q", got)
			}
			var text, thinking string
			var call *loom.ToolCall
			for _, p := range resp.Parts {
				switch p.Kind {
				case loom.PartText:
					text += p.Text
				case loom.PartThinking:
					thinking += p.Text
				case loom.PartToolCall:
					call = p.ToolCall
				}
			}
			if text != "It's sunny, 18°C." {
				t.Errorf("text = %q", text)
			}
			if tt.thought && thinking != "Checking the weather." {
				t.Errorf("thinking = %q", thinking)
			}
			if call == nil || call.Name != "get_weather" || !strings.Contains(string(call.Args), "Lyon") {
				t.Fatalf("tool call = %+v", call)
			}
			if resp.Usage.IsZero() || resp.Stop == 0 {
				t.Errorf("usage = %+v, stop = %v", resp.Usage, resp.Stop)
			}
		})
	}
}

func TestAnthropicSignature(t *testing.T) {
	srv := sseServer(t, fixture(t, "anthropic"))
	m := New(&Provider{Dialect: anthropic.Dialect, BaseURL: srv.URL}, keel.ModelInfo{Name: "claude-opus-5-5"})
	resp, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if resp.Parts[0].Kind != loom.PartThinking || resp.Parts[0].Signature.IsZero() {
		t.Fatalf("thinking part = %+v", resp.Parts[0])
	}
	if resp.Stop != loom.StopToolUse || resp.ID == "" {
		t.Errorf("stop = %v id = %q", resp.Stop, resp.ID)
	}
}

func sseServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// sequence serves the given handlers in order, then fails the test.
func sequence(t *testing.T, hs ...http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		if i >= len(hs) {
			t.Errorf("unexpected request %d", i+1)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		hs[i](w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func status(code int, header map[string]string, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

func stream(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, body)
	}
}

func anthropicModel(url string, ns *noSleep) (*Model, *Provider) {
	p := &Provider{Dialect: anthropic.Dialect, BaseURL: url, sleep: ns.sleep}
	return New(p, keel.ModelInfo{Name: "claude-sonnet-5-5"}), p
}

const overloaded = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`

func TestRetryAfter(t *testing.T) {
	srv, n := sequence(t,
		status(429, map[string]string{"Retry-After": "2"}, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`),
		status(529, nil, overloaded),
		status(503, map[string]string{"Retry-After-Ms": "1500"}, "unavailable"),
		stream(fixture(t, "anthropic")),
	)
	var ns noSleep
	m, p := anthropicModel(srv.URL, &ns)
	var retries []int
	p.OnRetry = func(attempt int, wait time.Duration, err error) { retries = append(retries, attempt) }
	if _, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 4 || len(ns.waits) != 3 || len(retries) != 3 {
		t.Fatalf("requests = %d waits = %v retries = %v", n.Load(), ns.waits, retries)
	}
	if ns.waits[0] != 2*time.Second || ns.waits[2] != 1500*time.Millisecond {
		t.Errorf("waits = %v", ns.waits)
	}
	if w := ns.waits[1]; w < 1500*time.Millisecond || w > 2500*time.Millisecond {
		t.Errorf("backoff of the second retry = %v", w)
	}
}

func TestNoRetry(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"invalid":  status(400, nil, `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`),
		"auth":     status(401, nil, `{"type":"error","error":{"type":"authentication_error","message":"no key"}}`),
		"overflow": status(400, nil, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`),
		"too big":  status(413, nil, `{"type":"error","error":{"type":"request_too_large","message":"too large"}}`),
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			srv, n := sequence(t, h)
			var ns noSleep
			m, _ := anthropicModel(srv.URL, &ns)
			_, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil })
			if _, ok := errors.AsType[*loom.Error](err); !ok {
				t.Fatalf("err = %v", err)
			}
			if n.Load() != 1 {
				t.Errorf("requests = %d", n.Load())
			}
		})
	}
}

func TestRetriesExhausted(t *testing.T) {
	srv, n := sequence(t, status(500, nil, "boom"), status(500, nil, "boom"), status(500, nil, "boom"))
	var ns noSleep
	m, p := anthropicModel(srv.URL, &ns)
	p.MaxRetries = 2
	_, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil })
	var le *loom.Error
	if !errors.As(err, &le) || le.Status != 500 || n.Load() != 3 {
		t.Fatalf("err = %v requests = %d", err, n.Load())
	}
	p.MaxRetries = -1
	srv2, n2 := sequence(t, status(500, nil, "boom"))
	p.BaseURL = srv2.URL
	if _, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil }); err == nil || n2.Load() != 1 {
		t.Fatalf("disabled retries: err = %v requests = %d", err, n2.Load())
	}
}

const head = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-5-5\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n"

const textStart = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hel\"}}\n\n"

func TestNoRetryAfterOutput(t *testing.T) {
	srv, n := sequence(t, stream(head+textStart))
	var ns noSleep
	m, _ := anthropicModel(srv.URL, &ns)
	var rec recorder
	resp, err := m.Stream(t.Context(), request(), rec.emit)
	if !errors.Is(err, loom.ErrTruncated) {
		t.Fatalf("err = %v", err)
	}
	if n.Load() != 1 || rec.text(loom.EventText) != "Hel" {
		t.Fatalf("requests = %d text = %q", n.Load(), rec.text(loom.EventText))
	}
	if resp == nil || len(resp.Parts) != 1 || resp.Parts[0].Text != "Hel" {
		t.Fatalf("partial response = %+v", resp)
	}
}

func TestRetryTruncatedBeforeOutput(t *testing.T) {
	srv, n := sequence(t, stream(head), stream(fixture(t, "anthropic")))
	var ns noSleep
	m, _ := anthropicModel(srv.URL, &ns)
	var rec recorder
	if _, err := m.Stream(t.Context(), request(), rec.emit); err != nil {
		t.Fatal(err)
	}
	starts := 0
	for _, e := range rec.events {
		if e.Kind == loom.EventStart {
			starts++
		}
	}
	if n.Load() != 2 || starts != 1 || rec.events[0].Kind != loom.EventStart {
		t.Fatalf("requests = %d starts = %d first = %v", n.Load(), starts, rec.events[0].Kind)
	}
}

// A generated image comes whole in one event, which may be larger than the
// default limit of an event.
func TestGeneratedImage(t *testing.T) {
	data := strings.Repeat("QUJD", 3<<20)
	srv := sseServer(t, `data: {"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"`+data+`"}}]},"finishReason":"STOP"}]}`+"\n\n")
	m := New(&Provider{Dialect: gemini.Dialect, BaseURL: srv.URL}, keel.ModelInfo{Name: "gemini-3-pro-image"})
	resp, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Parts) != 1 || resp.Parts[0].Kind != loom.PartImage || resp.Parts[0].Media == nil || resp.Parts[0].Media.Data != data {
		t.Fatalf("%d parts", len(resp.Parts))
	}
}

func TestStreamErrorEvent(t *testing.T) {
	srv, n := sequence(t, stream(head+textStart+"event: error\ndata: "+overloaded+"\n\n"))
	var ns noSleep
	m, _ := anthropicModel(srv.URL, &ns)
	_, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil })
	var le *loom.Error
	if !errors.As(err, &le) || le.Kind != loom.ErrorOverloaded || n.Load() != 1 {
		t.Fatalf("err = %v requests = %d", err, n.Load())
	}
}

func TestEmitError(t *testing.T) {
	srv := sseServer(t, fixture(t, "anthropic"))
	var ns noSleep
	m, _ := anthropicModel(srv.URL, &ns)
	stop := errors.New("stop")
	if _, err := m.Stream(t.Context(), request(), func(loom.Event) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("err = %v", err)
	}
	// Held events are flushed at the end of a stream without output.
	srv2 := sseServer(t, head+"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	m2, _ := anthropicModel(srv2.URL, &ns)
	var calls int
	if _, err := m2.Stream(t.Context(), request(), func(e loom.Event) error {
		calls++
		if e.Kind == loom.EventStart {
			return stop
		}
		return nil
	}); !errors.Is(err, stop) {
		t.Fatalf("held flush err = %v calls = %d", err, calls)
	}
}

func TestIdleTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, head)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	var ns noSleep
	m, p := anthropicModel(srv.URL, &ns)
	p.IdleTimeout = 50 * time.Millisecond
	p.MaxRetries = 1
	_, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil })
	if !errors.Is(err, ErrIdleTimeout) || len(ns.waits) != 1 {
		t.Fatalf("err = %v waits = %v", err, ns.waits)
	}
}

func TestCancel(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, head+textStart)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	var ns noSleep
	m, _ := anthropicModel(srv.URL, &ns)
	ctx, cancel := context.WithCancel(t.Context())
	start := time.Now()
	_, err := m.Stream(ctx, request(), func(e loom.Event) error {
		if e.Kind == loom.EventText {
			cancel()
		}
		return nil
	})
	if err == nil || ctx.Err() == nil || time.Since(start) > 5*time.Second || len(ns.waits) != 0 {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	var ns noSleep
	m, p := anthropicModel(url, &ns)
	p.MaxRetries = 2
	_, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil })
	if err == nil || len(ns.waits) != 2 {
		t.Fatalf("err = %v waits = %v", err, ns.waits)
	}
	if strings.Contains(err.Error(), url) {
		t.Errorf("error repeats the URL: %v", err)
	}
}

func TestWaitCanceled(t *testing.T) {
	srv, n := sequence(t, status(500, nil, "boom"))
	m := New(&Provider{Dialect: anthropic.Dialect, BaseURL: srv.URL}, keel.ModelInfo{Name: "claude-sonnet-5-5"})
	ctx, cancel := context.WithCancel(t.Context())
	m.p.OnRetry = func(int, time.Duration, error) { cancel() }
	_, err := m.Stream(ctx, request(), func(loom.Event) error { return nil })
	var le *loom.Error
	if !errors.As(err, &le) || n.Load() != 1 {
		t.Fatalf("err = %v requests = %d", err, n.Load())
	}
	// The real sleep finishes too.
	if err := (&Provider{}).wait(t.Context(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
}

// failingDialect cannot encode requests.
type failingDialect struct{ loom.Dialect }

func (failingDialect) EncodeRequest(*loom.Request, *loom.Options) ([]byte, error) {
	return nil, errors.New("cannot encode")
}

func TestEncodeError(t *testing.T) {
	m := New(&Provider{Dialect: failingDialect{anthropic.Dialect}, BaseURL: "http://127.0.0.1:1"}, keel.ModelInfo{Name: "claude-sonnet-5-5"})
	if _, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil }); err == nil || !strings.Contains(err.Error(), "cannot encode") {
		t.Fatalf("err = %v", err)
	}
}

func TestBadURL(t *testing.T) {
	var ns noSleep
	m := New(&Provider{Dialect: openai.Dialect, BaseURL: "http://bad host", sleep: ns.sleep}, keel.ModelInfo{Name: "x"})
	if _, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil }); err == nil || len(ns.waits) != 0 {
		t.Fatalf("err = %v waits = %v", err, ns.waits)
	}
	// The default client is used when none is set.
	if (&Provider{}).client() != http.DefaultClient || (&Provider{Client: &http.Client{}}).client() == http.DefaultClient {
		t.Error("client")
	}
}

func TestMalformedStream(t *testing.T) {
	srv, n := sequence(t, stream("data: {not json\n\n"))
	var ns noSleep
	p := &Provider{Dialect: openai.Dialect, BaseURL: srv.URL, sleep: ns.sleep}
	m := New(p, keel.ModelInfo{Name: "gpt-5.1"})
	_, err := m.Stream(t.Context(), request(), func(loom.Event) error { return nil })
	if err == nil || n.Load() != 1 {
		t.Fatalf("err = %v requests = %d", err, n.Load())
	}
}

func TestEndpoint(t *testing.T) {
	tests := []struct {
		d     loom.Dialect
		base  string
		model string
		want  string
	}{
		{anthropic.Dialect, "", "m", "https://api.anthropic.com/v1/messages"},
		{openai.Dialect, "", "m", "https://api.openai.com/v1/chat/completions"},
		{responses.Dialect, "", "m", "https://api.openai.com/v1/responses"},
		{gemini.Dialect, "", "gemini-3-pro", "https://generativelanguage.googleapis.com/v1beta/models/gemini-3-pro:streamGenerateContent?alt=sse"},
		{openai.Dialect, "https://api.deepseek.com", "m", "https://api.deepseek.com/v1/chat/completions"},
		{openai.Dialect, "https://api.deepseek.com/v1/", "m", "https://api.deepseek.com/v1/chat/completions"},
		{openai.Dialect, "https://ark.cn-beijing.volces.com/api/v3", "m", "https://ark.cn-beijing.volces.com/api/v3/chat/completions"},
		{openai.Dialect, "https://dashscope.aliyuncs.com/compatible-mode/v1", "m", "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions"},
		{openai.Dialect, "http://localhost:8080/openai", "m", "http://localhost:8080/openai/v1/chat/completions"},
		{gemini.Dialect, "https://proxy.example/v1beta", "g", "https://proxy.example/v1beta/models/g:streamGenerateContent?alt=sse"},
		{anthropic.Dialect, "https://gw.example/anthropic/v1", "m", "https://gw.example/anthropic/v1/messages"},
	}
	for _, tt := range tests {
		p := &Provider{Dialect: tt.d, BaseURL: tt.base}
		if got := p.endpoint(tt.model); got != tt.want {
			t.Errorf("%s %q: got %s, want %s", tt.d.Name(), tt.base, got, tt.want)
		}
	}
	if Compatible("https://x.example", "k").Dialect != openai.Dialect || len(Dialects) != 4 {
		t.Error("Compatible or Dialects")
	}
}

func TestHeader(t *testing.T) {
	p := Anthropic("")
	p.Header = http.Header{"anthropic-beta": {"b1"}, "User-Agent": {"mine"}}
	h := p.header()
	if h.Get("x-api-key") != "" || h.Get("Anthropic-Beta") != "b1" || h.Get("User-Agent") != "mine" {
		t.Errorf("header = %v", h)
	}
	if h := OpenAI("").header(); h.Get("Authorization") != "" {
		t.Errorf("empty key sends auth: %v", h)
	}
	if h := Gemini("").header(); h.Get("x-goog-api-key") != "" {
		t.Errorf("empty key sends auth: %v", h)
	}
}

func TestRetryAfterParse(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		h    http.Header
		want time.Duration
	}{
		{http.Header{}, 0},
		{http.Header{"Retry-After": {"3"}}, 3 * time.Second},
		{http.Header{"Retry-After": {"1.5"}}, 0}, // delay-seconds is whole seconds
		{http.Header{"Retry-After": {"+5"}}, 0},
		{http.Header{"Retry-After": {"-1"}}, 0},
		{http.Header{"Retry-After": {now.Add(10 * time.Second).Format(http.TimeFormat)}}, 10 * time.Second},
		{http.Header{"Retry-After": {now.Add(-time.Hour).Format(http.TimeFormat)}}, 0},
		{http.Header{"Retry-After": {"soon"}}, 0},
		{http.Header{"Retry-After-Ms": {"250"}, "Retry-After": {"9"}}, 250 * time.Millisecond},
		{http.Header{"Retry-After-Ms": {"x"}, "Retry-After": {"9"}}, 9 * time.Second},
	}
	for _, tt := range tests {
		if got := retryAfter(tt.h, now); got != tt.want {
			t.Errorf("%v: got %v, want %v", tt.h, got, tt.want)
		}
	}
}

func TestBackoff(t *testing.T) {
	if got := backoff(1, 5*time.Minute); got != maxBackoff {
		t.Errorf("hint cap = %v", got)
	}
	for n := 1; n <= 12; n++ {
		d := backoff(n, 0)
		base := time.Second << min(n-1, 6)
		if d < base*3/4 || d > min(base*5/4, maxBackoff) {
			t.Errorf("backoff(%d) = %v", n, d)
		}
	}
}

func TestLookup(t *testing.T) {
	tests := []struct {
		name   string
		window int
		images bool
		ok     bool
	}{
		{"claude-opus-5-5", 200_000, true, true},
		{"claude-haiku-5-5", 200_000, true, true},
		{"anthropic/claude-sonnet-5-5", 200_000, true, true},
		{"GPT-5.1", 400_000, true, true},
		{"gemini-3-pro", 1_048_576, true, true},
		{"deepseek-chat", 128_000, false, true},
		{"kimi-k3", 1_048_576, true, true},
		{"kimi-k3.1-pro", 1_048_576, true, true},
		{"kimi-k2.6", 256_000, false, true},
		{"llama-9", 0, false, false},
	}
	for _, tt := range tests {
		info, ok := Lookup(tt.name)
		if ok != tt.ok || info.Window != tt.window || info.Images != tt.images {
			t.Errorf("%s: %+v %v", tt.name, info, ok)
		}
		if ok && info.Name != tt.name {
			t.Errorf("%s: name %q", tt.name, info.Name)
		}
	}
	if h, _ := Lookup("claude-haiku-5-5"); h.MaxOutput != 16_000 {
		t.Errorf("longest prefix not chosen: %+v", h)
	}
	m := New(Anthropic(""), keel.ModelInfo{Name: "claude-opus-5-5", Window: 1_000_000, MaxOutput: 64_000})
	if m.Info().Window != 1_000_000 || m.Info().MaxOutput != 64_000 || !m.Info().Images {
		t.Errorf("explicit info overridden: %+v", m.Info())
	}
}
