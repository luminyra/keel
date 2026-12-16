package mcp

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/loom"
)

func stdioServer(t *testing.T, mode string) Server {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Server{Name: "fake", Command: exe, Args: []string{"-test.run=^$"}, Env: []string{fakeEnv + "=" + mode}, Timeout: 10 * time.Second}
}

func run(t *testing.T, tools []keel.Tool, name, args string) keel.Result {
	t.Helper()
	for _, tl := range tools {
		if tl.Spec().Name == name {
			r, err := tl.Run(ctxT(t), &keel.Call{Name: name, Args: jsontext.Value(args)})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return r
		}
	}
	t.Fatalf("no tool %s", name)
	return keel.Result{}
}

func texts(r keel.Result) string {
	var s []string
	for _, p := range r.Content {
		switch p.Kind {
		case loom.PartText:
			s = append(s, p.Text)
		case loom.PartImage:
			s = append(s, "image:"+p.Media.MIMEType+":"+p.Media.Data)
		}
	}
	return strings.Join(s, "|")
}

// exercise runs the shared checks against a connected client.
func exercise(t *testing.T, c *Client) []keel.Tool {
	t.Helper()
	if c.ServerInfo().Name != "fake" || c.ServerInfo().Version != "1.2.3" || c.Instructions() != "Use echo." {
		t.Errorf("info = %+v %q", c.ServerInfo(), c.Instructions())
	}
	if c.ProtocolVersion() != "2025-11-25" {
		t.Errorf("version = %s", c.ProtocolVersion())
	}
	tools, err := c.Tools(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != len(fakeTools) {
		t.Fatalf("got %d tools", len(tools))
	}
	echo := tools[0].Spec()
	if echo.Name != "mcp__fake__echo" || !echo.ReadOnly || !echo.Idempotent || echo.Description != "Echo the arguments." || string(echo.Schema) != `{"type":"object"}` {
		t.Errorf("echo spec = %+v", echo)
	}
	if d := tools[1].Spec().Description; d != "Image" {
		t.Errorf("img description = %q", d)
	}
	if d := tools[2].Spec().Description; d != "Failing" {
		t.Errorf("fail description = %q", d)
	}
	if s := tools[3].Spec(); s.ReadOnly || !strings.Contains(string(s.Schema), "object") {
		t.Errorf("rich spec = %+v", s)
	}
	if got := texts(run(t, tools, "mcp__fake__echo", `{"a":1}`)); got != `{"a":1}` {
		t.Errorf("echo = %q", got)
	}
	if got := texts(run(t, tools, "mcp__fake__echo", ``)); got != `{}` {
		t.Errorf("echo empty = %q", got)
	}
	if got := texts(run(t, tools, "mcp__fake__img", `{}`)); got != "image:image/png:aGk=" {
		t.Errorf("img = %q", got)
	}
	if r := run(t, tools, "mcp__fake__fail", `{}`); !r.IsError || texts(r) != "it broke" {
		t.Errorf("fail = %+v", r)
	}
	r := run(t, tools, "mcp__fake__rich", `{}`)
	want := "[audio (audio/wav) omitted]|Resource: file:///a (a)|Resource: file:///b|Resource file:///c:\nsee|Resource file:///d (application/zip, 4 bytes base64, not shown)|[video content omitted]"
	if texts(r) != want || string(r.Details.(jsontext.Value)) != `{"n":1}` {
		t.Errorf("rich = %q %v", texts(r), r.Details)
	}
	if got := texts(run(t, tools, "mcp__fake__structured", `{}`)); got != `{"n":2}` {
		t.Errorf("structured = %q", got)
	}
	if c.Stale() {
		t.Error("stale before change")
	}
	if got := texts(run(t, tools, "mcp__fake__ping_me", `{}`)); got != "pong: {}" {
		t.Errorf("ping_me = %q", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !c.Stale() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !c.Stale() {
		t.Error("list_changed not noted")
	}
	// A call the server does not know is a JSON-RPC error.
	bad := &tool{c: c, info: ToolInfo{Name: "nope"}, name: "x"}
	var rpcErr *Error
	if _, err := bad.Run(ctxT(t), &keel.Call{}); !errors.As(err, &rpcErr) || rpcErr.Code != -32602 || !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("unknown tool err = %v", err)
	}
	// Canceling a slow call reports the context error and tells the server.
	ctx, cancel := context.WithTimeout(ctxT(t), 200*time.Millisecond)
	defer cancel()
	slow := tools[6]
	if _, err := slow.Run(ctx, &keel.Call{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("slow err = %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		got := texts(run(t, tools, "mcp__fake__last_cancel", `{}`))
		if got != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Error("server never saw the cancellation")
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := c.Tools(ctxT(t)); err != nil || c.Stale() {
		t.Errorf("refresh: %v stale=%v", err, c.Stale())
	}
	return tools
}

func TestStdio(t *testing.T) {
	c, err := Connect(ctxT(t), stdioServer(t, "ok"))
	if err != nil {
		t.Fatal(err)
	}
	tools := exercise(t, c)
	if !strings.Contains(c.Stderr(), "fake server starting") {
		t.Errorf("stderr = %q", c.Stderr())
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := tools[0].Run(ctxT(t), &keel.Call{}); !errors.Is(err, ErrClosed) {
		t.Errorf("after close: %v", err)
	}
}

func TestStdioClosedServer(t *testing.T) {
	c, err := Connect(ctxT(t), stdioServer(t, "ok"))
	if err != nil {
		t.Fatal(err)
	}
	st := c.t.(*stdio)
	_ = st.stdin.Close() // the fake exits at the end of its input
	<-st.done
	if _, err := c.List(ctxT(t)); err == nil {
		t.Error("request to an exited server succeeded")
	}
	_ = c.Close()
}

func TestStdioPendingWhenServerExits(t *testing.T) {
	c, err := Connect(ctxT(t), stdioServer(t, "ok"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tools, err := c.Tools(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() {
		_, err := tools[6].Run(ctxT(t), &keel.Call{})
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	_ = c.t.(*stdio).cmd.Process.Kill()
	select {
	case err := <-errc:
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("pending call not released")
	}
}

func TestStdioFailures(t *testing.T) {
	if _, err := Connect(ctxT(t), stdioServer(t, "crash")); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("crash err = %v", err)
	}
	if _, err := Connect(ctxT(t), stdioServer(t, "badversion")); err == nil || !strings.Contains(err.Error(), "unsupported protocol version") {
		t.Errorf("version err = %v", err)
	}
	c, err := Connect(ctxT(t), stdioServer(t, "noinit"))
	if err != nil || c.ProtocolVersion() != "2025-06-18" {
		t.Errorf("older version: %v", err)
	} else {
		c.Close()
	}
	if _, err := Connect(ctxT(t), Server{Name: "x", Command: "/nonexistent/keel-mcp"}); err == nil {
		t.Error("missing command connected")
	}
	if _, err := Connect(ctxT(t), Server{Name: "x"}); !errors.Is(err, ErrNoTransport) {
		t.Errorf("no transport err = %v", err)
	}
}

func TestStdioCloseKillsStubbornServer(t *testing.T) {
	s := Server{Name: "sleep", Command: "sh", Args: []string{"-c", "trap '' TERM; exec 0<&-; sleep 30"}}
	tr, err := startStdio(s, func(*message) []byte { return nil })
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_ = tr.close()
	if time.Since(start) > 10*time.Second {
		t.Error("close took too long")
	}
	if err := tr.write([]byte("{}")); err == nil {
		t.Error("write after close succeeded")
	}
}

func TestHTTP(t *testing.T) {
	for _, sse := range []bool{false, true} {
		name := "json"
		if sse {
			name = "sse"
		}
		t.Run(name, func(t *testing.T) {
			h := newHTTPFake(t, sse)
			srv := httptest.NewServer(h)
			defer srv.Close()
			c, err := Connect(ctxT(t), Server{Name: "fake", URL: srv.URL, Header: http.Header{"Authorization": {"Bearer t"}}})
			if err != nil {
				t.Fatal(err)
			}
			if !h.f.initialized.Load() {
				t.Error("no initialized notification")
			}
			if sse {
				exercise(t, c)
			} else {
				tools, err := c.Tools(ctxT(t))
				if err != nil {
					t.Fatal(err)
				}
				if got := texts(run(t, tools, "mcp__fake__echo", `{"b":2}`)); got != `{"b":2}` {
					t.Errorf("echo = %q", got)
				}
				ctx, cancel := context.WithTimeout(ctxT(t), 100*time.Millisecond)
				defer cancel()
				if _, err := tools[6].Run(ctx, &keel.Call{}); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("slow err = %v", err)
				}
			}
			if c.Stderr() != "" {
				t.Error("stderr for HTTP")
			}
			last := h.header(len(h.headers) - 1)
			if last.Get("Authorization") != "Bearer t" || last.Get("Mcp-Session-Id") != "sess-1" || last.Get("MCP-Protocol-Version") != "2025-11-25" {
				t.Errorf("headers = %v", last)
			}
			if h.header(0).Get("Mcp-Session-Id") != "" || h.header(0).Get("MCP-Protocol-Version") != "" {
				t.Errorf("initialize headers = %v", h.header(0))
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			if h.deletes != 1 {
				t.Errorf("deletes = %d", h.deletes)
			}
		})
	}
}

func TestHTTPErrors(t *testing.T) {
	h := newHTTPFake(t, true)
	srv := httptest.NewServer(h)
	defer srv.Close()
	c, err := Connect(ctxT(t), Server{Name: "fake", URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.noResult = true
	h.mu.Unlock()
	if _, err := c.List(ctxT(t)); err == nil || !strings.Contains(err.Error(), "without a response") {
		t.Errorf("no result err = %v", err)
	}
	h.mu.Lock()
	h.noResult = false
	h.status, h.errBody = http.StatusInternalServerError, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"down"}}`
	h.mu.Unlock()
	var rpcErr *Error
	if _, err := c.List(ctxT(t)); !errors.As(err, &rpcErr) || rpcErr.Message != "down" {
		t.Errorf("rpc err = %v", err)
	}
	h.mu.Lock()
	h.errBody = "plain failure"
	h.mu.Unlock()
	if _, err := c.List(ctxT(t)); err == nil || !strings.Contains(err.Error(), "plain failure") {
		t.Errorf("plain err = %v", err)
	}
	_ = c.Close()

	// Unreachable server.
	if _, err := Connect(ctxT(t), Server{Name: "gone", URL: "http://127.0.0.1:1"}); err == nil {
		t.Error("connected to nothing")
	}
	// A JSON body that does not decode.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{oops"))
	}))
	defer bad.Close()
	if _, err := Connect(ctxT(t), Server{Name: "bad", URL: bad.URL}); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Errorf("bad json err = %v", err)
	}
	// A result that does not have the expected shape, and none at all.
	odd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("empty") != "" {
			w.Write([]byte(`{"jsonrpc":"2.0","id":1}`))
			return
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":[1]}`))
	}))
	defer odd.Close()
	if _, err := Connect(ctxT(t), Server{Name: "odd", URL: odd.URL}); err == nil || !strings.Contains(err.Error(), "decode initialize") {
		t.Errorf("odd err = %v", err)
	}
	if _, err := Connect(ctxT(t), Server{Name: "odd", URL: odd.URL + "?empty=1"}); err == nil || !strings.Contains(err.Error(), "no result") {
		t.Errorf("empty err = %v", err)
	}
	// A broken URL fails to build a request.
	if _, err := Connect(ctxT(t), Server{Name: "u", URL: "http://[::1"}); err == nil {
		t.Error("bad URL connected")
	}
}

func TestHTTPEventStreamBroken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: " + strings.Repeat("x", 9<<20) + "\n\n"))
	}))
	defer srv.Close()
	if _, err := Connect(ctxT(t), Server{Name: "big", URL: srv.URL}); err == nil || !strings.Contains(err.Error(), "read event stream") {
		t.Errorf("err = %v", err)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer slow.Close()
	if _, err := Connect(ctxT(t), Server{Name: "slow", URL: slow.URL, Timeout: 100 * time.Millisecond}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}

func TestCloseWithoutSession(t *testing.T) {
	tr := newHTTP(Server{URL: "http://127.0.0.1:1"}, nil)
	if err := tr.close(); err != nil {
		t.Fatal(err)
	}
	tr.session = "s"
	if err := tr.close(); err != nil {
		t.Fatal(err)
	}
	tr.s.URL = "http://[::1"
	if err := tr.close(); err == nil {
		t.Error("bad URL closed")
	}
}

func TestToolName(t *testing.T) {
	if got := ToolName("my server", "do.it"); got != "mcp__my_server__do_it" {
		t.Errorf("got %s", got)
	}
	long := ToolName("s", strings.Repeat("a", 100))
	if len(long) != 64 || long == ToolName("s", strings.Repeat("a", 99)) {
		t.Errorf("long = %s", long)
	}
}

func TestConnectAll(t *testing.T) {
	h := newHTTPFake(t, false)
	srv := httptest.NewServer(h)
	defer srv.Close()
	listFails := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var f fake
		var m message
		_ = jsonRead(r, &m)
		if m.Method == "tools/list" {
			http.Error(w, "nope", http.StatusBadGateway)
			return
		}
		resp := f.answer(m)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = jsonWrite(w, resp)
	}))
	defer listFails.Close()
	tools, clients, closeAll, errs := ConnectAll(ctxT(t), []Server{
		{Name: "good", URL: srv.URL},
		{Name: "bad"},
		{Name: "nolist", URL: listFails.URL},
	})
	if len(tools) != len(fakeTools) || len(clients) != 1 || len(errs) != 2 || errs["bad"] == nil || errs["nolist"] == nil {
		t.Fatalf("tools=%d clients=%d errs=%v", len(tools), len(clients), errs)
	}
	if tools[0].Spec().Name != "mcp__good__echo" {
		t.Errorf("name = %s", tools[0].Spec().Name)
	}
	if err := closeAll(); err != nil {
		t.Fatal(err)
	}
}

func TestHandle(t *testing.T) {
	c := &Client{}
	if b := c.handle(&message{Method: "notifications/x"}); b != nil {
		t.Error("answered a notification")
	}
	b := c.handle(&message{ID: jsontext.Value(`7`), Method: "roots/list"})
	if !strings.Contains(string(b), "-32601") {
		t.Errorf("answer = %s", b)
	}
	if _, ok := idOf(jsontext.Value(`"12"`)); !ok {
		t.Error("string id")
	}
	if _, ok := idOf(jsontext.Value(`"x"`)); ok {
		t.Error("bad id")
	}
	if (&Error{Code: 1, Message: "m"}).Error() != "mcp: server error 1: m" {
		t.Error("error text")
	}
}

func TestCallMarshalErrors(t *testing.T) {
	c := &Client{t: newHTTP(Server{URL: "http://127.0.0.1:1"}, nil)}
	if err := c.call(context.Background(), "x", func() {}, nil); err == nil {
		t.Error("marshaled a func")
	}
	if err := c.send(context.Background(), "x", func() {}); err == nil {
		t.Error("marshaled a func")
	}
}
