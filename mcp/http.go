package mcp

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sync"
	"time"

	"github.com/luminyra/trans/sse"
)

// httpTransport speaks the Streamable HTTP transport: each message is a
// POST, answered with JSON or with an event stream that carries the
// response and any messages the server sends meanwhile.
type httpTransport struct {
	s      Server
	client *http.Client
	handle func(*message) []byte

	mu      sync.Mutex
	session string
	version string
}

func newHTTP(s Server, handle func(*message) []byte) *httpTransport {
	c := s.Client
	if c == nil {
		c = http.DefaultClient
	}
	return &httpTransport{s: s, client: c, handle: handle}
}

func (t *httpTransport) setVersion(v string) {
	t.mu.Lock()
	t.version = v
	t.mu.Unlock()
}

func (t *httpTransport) newRequest(ctx context.Context, method string, body []byte) (*http.Request, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, t.s.URL, r)
	if err != nil {
		return nil, err
	}
	for k, vs := range t.s.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	t.mu.Lock()
	if t.session != "" {
		req.Header.Set("Mcp-Session-Id", t.session)
	}
	if t.version != "" {
		req.Header.Set("MCP-Protocol-Version", t.version)
	}
	t.mu.Unlock()
	return req, nil
}

func (t *httpTransport) post(ctx context.Context, body []byte) (*http.Response, error) {
	req, err := t.newRequest(ctx, http.MethodPost, body)
	if err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mcp: post: %w", err)
	}
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		t.mu.Lock()
		t.session = id
		t.mu.Unlock()
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		// A JSON-RPC error in the body is the more useful message.
		var m message
		if json.Unmarshal(b, &m) == nil && m.Error != nil {
			return nil, m.Error
		}
		return nil, fmt.Errorf("mcp: server answered %s: %s", resp.Status, bytes.TrimSpace(b))
	}
	return resp, nil
}

func (t *httpTransport) request(ctx context.Context, id int64, body []byte) (*message, error) {
	resp, err := t.post(ctx, body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	defer resp.Body.Close()
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if ct != "text/event-stream" {
		var m message
		if err := json.UnmarshalRead(resp.Body, &m); err != nil {
			return nil, fmt.Errorf("mcp: decode response: %w", err)
		}
		return &m, nil
	}
	r := sse.NewReader(resp.Body)
	for {
		ev, err := r.Next()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				return nil, errors.New("mcp: event stream ended without a response")
			}
			return nil, fmt.Errorf("mcp: read event stream: %w", err)
		}
		var m message
		if json.Unmarshal(ev.Data, &m) != nil {
			continue
		}
		if m.Method != "" {
			if answer := t.handle(&m); answer != nil {
				go t.answer(context.WithoutCancel(ctx), answer)
			}
			continue
		}
		if got, ok := idOf(m.ID); ok && got == id {
			return &m, nil
		}
	}
}

// answer posts a response to a server request.
func (t *httpTransport) answer(ctx context.Context, body []byte) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = t.notify(ctx, body)
}

func (t *httpTransport) notify(ctx context.Context, body []byte) error {
	resp, err := t.post(ctx, body)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.Body.Close()
}

// close ends the session with DELETE, when the server gave one.
func (t *httpTransport) close() error {
	t.mu.Lock()
	session := t.session
	t.mu.Unlock()
	if session == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := t.newRequest(ctx, http.MethodDelete, nil)
	if err != nil {
		return err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil // the session expires on its own
	}
	resp.Body.Close()
	return nil
}
