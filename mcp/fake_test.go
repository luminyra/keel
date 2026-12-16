package mcp

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The fake server shared by the stdio and HTTP tests.

const fakeEnv = "KEEL_MCP_FAKE"

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeEnv); mode != "" {
		runStdioFake(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func result(id jsontext.Value, v any) message {
	b, _ := json.Marshal(v)
	return message{JSONRPC: "2.0", ID: id, Result: b}
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

var fakeTools = []map[string]any{
	{"name": "echo", "description": "Echo the arguments.", "inputSchema": map[string]any{"type": "object"}, "annotations": map[string]any{"readOnlyHint": true, "idempotentHint": true}},
	{"name": "img", "title": "Image"},
	{"name": "fail", "annotations": map[string]any{"title": "Failing"}},
	{"name": "rich"},
	{"name": "structured"},
	{"name": "ping_me"},
	{"name": "slow"},
	{"name": "last_cancel"},
}

// fake answers one request. It returns nil for requests it does not answer
// right away.
type fake struct {
	version     string
	mu          sync.Mutex
	lastCancel  string
	initialized atomic.Bool
}

func (f *fake) answer(m message) *message {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		v := p.ProtocolVersion
		if f.version != "" {
			v = f.version
		}
		r := result(m.ID, map[string]any{"protocolVersion": v, "serverInfo": map[string]any{"name": "fake", "version": "1.2.3"},
			"instructions": "Use echo.", "capabilities": map[string]any{"tools": map[string]any{"listChanged": true}}})
		return &r
	case "notifications/initialized":
		f.initialized.Store(true)
		return nil
	case "notifications/cancelled":
		var p struct {
			RequestID jsontext.Value `json:"requestId"`
		}
		_ = json.Unmarshal(m.Params, &p)
		f.mu.Lock()
		f.lastCancel = string(p.RequestID)
		f.mu.Unlock()
		return nil
	case "tools/list":
		var p struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(m.Params, &p)
		var r message
		if p.Cursor == "" {
			r = result(m.ID, map[string]any{"tools": fakeTools[:3], "nextCursor": "p2"})
		} else {
			r = result(m.ID, map[string]any{"tools": fakeTools[3:]})
		}
		return &r
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments jsontext.Value `json:"arguments"`
		}
		_ = json.Unmarshal(m.Params, &p)
		var r message
		switch p.Name {
		case "echo":
			r = result(m.ID, map[string]any{"content": []any{text(string(p.Arguments))}})
		case "img":
			r = result(m.ID, map[string]any{"content": []any{map[string]any{"type": "image", "data": "aGk=", "mimeType": "image/png"}}})
		case "fail":
			r = result(m.ID, map[string]any{"content": []any{text("it broke")}, "isError": true})
		case "rich":
			r = result(m.ID, map[string]any{"content": []any{
				map[string]any{"type": "audio", "data": "x", "mimeType": "audio/wav"},
				map[string]any{"type": "resource_link", "uri": "file:///a", "name": "a"},
				map[string]any{"type": "resource_link", "uri": "file:///b"},
				map[string]any{"type": "resource", "resource": map[string]any{"uri": "file:///c", "text": "see"}},
				map[string]any{"type": "resource", "resource": map[string]any{"uri": "file:///d", "mimeType": "application/zip", "blob": "AAAA"}},
				map[string]any{"type": "resource"},
				map[string]any{"type": "video"},
			}, "structuredContent": map[string]any{"n": 1}})
		case "structured":
			r = result(m.ID, map[string]any{"content": []any{}, "structuredContent": map[string]any{"n": 2}})
		case "last_cancel":
			f.mu.Lock()
			c := f.lastCancel
			f.mu.Unlock()
			r = result(m.ID, map[string]any{"content": []any{text(c)}})
		case "slow", "ping_me":
			return nil
		default:
			r = message{JSONRPC: "2.0", ID: m.ID, Error: &Error{Code: -32602, Message: "unknown tool " + p.Name}}
		}
		return &r
	case "ping":
		r := result(m.ID, map[string]any{})
		return &r
	}
	if len(m.ID) == 0 {
		return nil
	}
	return &message{JSONRPC: "2.0", ID: m.ID, Error: &Error{Code: -32601, Message: "no method " + m.Method}}
}

func toolName(m message) string {
	var p struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(m.Params, &p)
	return p.Name
}

// runStdioFake serves the fake over standard input and output.
func runStdioFake(mode string) {
	fmt.Fprintln(os.Stderr, "fake server starting")
	if mode == "crash" {
		fmt.Fprintln(os.Stderr, "boom")
		os.Exit(3)
	}
	f := &fake{}
	if mode == "badversion" {
		f.version = "1999-01-01"
	}
	if mode == "noinit" {
		f.version = "2025-06-18"
	}
	var wmu sync.Mutex
	write := func(v any) {
		b, _ := json.Marshal(v)
		wmu.Lock()
		os.Stdout.Write(append(b, '\n'))
		wmu.Unlock()
	}
	os.Stdout.WriteString("this is a log line, not JSON\n\n")
	var pingCall jsontext.Value
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var m message
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Method == "" { // a response to our ping
			if string(m.ID) == `"s1"` && pingCall != nil {
				write(map[string]any{"jsonrpc": "2.0", "id": 999999, "result": map[string]any{}}) // unknown id
				write(map[string]any{"jsonrpc": "2.0", "id": "x", "result": map[string]any{}})    // bad id
				write(result(pingCall, map[string]any{"content": []any{text("pong: " + string(m.Result))}}))
				pingCall = nil
			}
			continue
		}
		if m.Method == "tools/call" && toolName(m) == "ping_me" {
			pingCall = m.ID
			write(map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed"})
			write(map[string]any{"jsonrpc": "2.0", "method": "notifications/other"})
			write(map[string]any{"jsonrpc": "2.0", "id": "s0", "method": "sampling/createMessage"})
			write(map[string]any{"jsonrpc": "2.0", "id": "s1", "method": "ping"})
			continue
		}
		if r := f.answer(m); r != nil {
			write(r)
		}
	}
}

// httpFake serves the fake over Streamable HTTP.
type httpFake struct {
	f       *fake
	sse     bool
	session string
	t       *testing.T

	mu       sync.Mutex
	deletes  int
	headers  []http.Header
	answers  chan message
	status   int    // when set, answer every request with this status
	errBody  string // and this body
	noResult bool   // SSE: end the stream without a response
}

func newHTTPFake(t *testing.T, sse bool) *httpFake {
	return &httpFake{f: &fake{}, sse: sse, session: "sess-1", t: t, answers: make(chan message, 4)}
}

func (h *httpFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.headers = append(h.headers, r.Header.Clone())
	status, body := h.status, h.errBody
	h.mu.Unlock()
	if r.Method == http.MethodDelete {
		h.mu.Lock()
		h.deletes++
		h.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		io.WriteString(w, body)
		return
	}
	var m message
	if err := json.UnmarshalRead(r.Body, &m); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if m.Method == "" { // a response to a server request
		h.answers <- m
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != h.session {
		http.Error(w, "no session", http.StatusNotFound)
		return
	}
	if m.Method == "initialize" {
		w.Header().Set("Mcp-Session-Id", h.session)
	}
	resp := h.f.answer(m)
	if len(m.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !h.sse {
		if resp == nil {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, resp)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	fl := w.(http.Flusher)
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		fl.Flush()
	}
	io.WriteString(w, ": comment\n\ndata: not json\n\n")
	send(map[string]any{"jsonrpc": "2.0", "id": 424242, "result": map[string]any{}})
	if h.noResult {
		return
	}
	if m.Method == "tools/call" && toolName(m) == "ping_me" {
		send(map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed"})
		send(map[string]any{"jsonrpc": "2.0", "id": "s1", "method": "ping"})
		var a message
		select {
		case a = <-h.answers:
		case <-time.After(5 * time.Second):
			h.t.Error("no answer to the server's ping")
		}
		send(result(m.ID, map[string]any{"content": []any{text("pong: " + string(a.Result))}}))
		return
	}
	if resp == nil {
		<-r.Context().Done()
		return
	}
	send(resp)
}

func (h *httpFake) header(i int) http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.headers[i]
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func jsonRead(r *http.Request, v any) error        { return json.UnmarshalRead(r.Body, v) }
func jsonWrite(w http.ResponseWriter, v any) error { return json.MarshalWrite(w, v) }
