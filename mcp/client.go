package mcp

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// The protocol revisions the client negotiates, newest first. The client
// offers the first; a server may answer with any of them.
var versions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// Server says how to reach an MCP server: by starting a program that
// speaks MCP on its standard input and output, or at an HTTP endpoint of
// the Streamable HTTP transport. Set Command or URL.
type Server struct {
	// Name identifies the server; tool names are mcp__<Name>__<tool>.
	Name string

	// Command, Args, Env and Dir start a stdio server. Env entries
	// ("KEY=value") are added to the environment of the current process.
	Command string
	Args    []string
	Env     []string
	Dir     string

	// URL is the endpoint of a Streamable HTTP server. Header is sent with
	// every request, for example an Authorization header. Client is the
	// HTTP client; nil uses [http.DefaultClient].
	URL    string
	Header http.Header
	Client *http.Client

	// Timeout limits each request, tool calls included. Zero is two
	// minutes; a negative value is no limit beyond the caller's context.
	Timeout time.Duration

	// TrustReadOnly takes the server's word for which of its tools only
	// read: those with readOnlyHint, and without destructiveHint, become
	// [keel.ToolSpec.ReadOnly] and run without approval. By default the
	// hint is ignored and every tool needs approval, as a server can say
	// anything about its tools. Set it only on the user's own decision,
	// never because the project the agent works on asks for it.
	TrustReadOnly bool
}

func (s Server) timeout() time.Duration {
	if s.Timeout == 0 {
		return 2 * time.Minute
	}
	return s.Timeout
}

// Errors of the client. Compare them with [errors.Is].
var (
	// ErrClosed is returned by requests on a closed client.
	ErrClosed = errors.New("mcp: client closed")
	// ErrNoTransport is returned by [Connect] for a Server with neither a
	// Command nor a URL.
	ErrNoTransport = errors.New("mcp: server has neither a command nor a URL")
)

// Error is a JSON-RPC error answered by the server.
type Error struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    jsontext.Value `json:"data,omitzero"`
}

func (e *Error) Error() string { return fmt.Sprintf("mcp: server error %d: %s", e.Code, e.Message) }

// message is a JSON-RPC 2.0 request, notification or response.
type message struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id,omitzero"`
	Method  string         `json:"method,omitzero"`
	Params  jsontext.Value `json:"params,omitzero"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *Error         `json:"error,omitzero"`
}

// transport carries messages to and from a server.
type transport interface {
	// request sends a request and returns its response.
	request(ctx context.Context, id int64, body []byte) (*message, error)
	// notify sends a notification or a response to a server request.
	notify(ctx context.Context, body []byte) error
	close() error
}

// Info names the server, as it introduced itself.
type Info struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitzero"`
	Version string `json:"version,omitzero"`
}

// Client is a connection to one MCP server. It is safe for concurrent use.
type Client struct {
	server       Server
	t            transport
	nextID       atomic.Int64
	version      string
	info         Info
	instructions string
	stale        atomic.Bool
	closeOnce    sync.Once
	closeErr     error
	closed       atomic.Bool
}

// Connect starts or reaches the server and completes the MCP handshake.
func Connect(ctx context.Context, s Server) (*Client, error) {
	c := &Client{server: s}
	switch {
	case s.Command != "":
		t, err := startStdio(s, c.handle)
		if err != nil {
			return nil, err
		}
		c.t = t
	case s.URL != "":
		c.t = newHTTP(s, c.handle)
	default:
		return nil, ErrNoTransport
	}
	if err := c.initialize(ctx); err != nil {
		_ = c.t.close()
		if st, ok := c.t.(*stdio); ok {
			if tail := st.stderrTail(); tail != "" {
				err = fmt.Errorf("%w; stderr: %s", err, tail)
			}
		}
		return nil, fmt.Errorf("mcp: connect %s: %w", s.Name, err)
	}
	return c, nil
}

func (c *Client) initialize(ctx context.Context) error {
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      Info   `json:"serverInfo"`
		Instructions    string `json:"instructions,omitzero"`
	}
	err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": versions[0],
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "keel", "version": "0.1.0"},
	}, &res)
	if err != nil {
		return err
	}
	ok := false
	for _, v := range versions {
		ok = ok || v == res.ProtocolVersion
	}
	if !ok {
		return fmt.Errorf("unsupported protocol version %q", res.ProtocolVersion)
	}
	c.version, c.info, c.instructions = res.ProtocolVersion, res.ServerInfo, res.Instructions
	if h, ok := c.t.(*httpTransport); ok {
		h.setVersion(res.ProtocolVersion)
	}
	return c.send(ctx, "notifications/initialized", nil)
}

// ServerInfo returns the server's name and version.
func (c *Client) ServerInfo() Info { return c.info }

// Instructions returns the server's instructions for the model, which an
// embedder may add to the system prompt.
func (c *Client) Instructions() string { return c.instructions }

// ProtocolVersion returns the negotiated protocol revision.
func (c *Client) ProtocolVersion() string { return c.version }

// Stale reports whether the server announced that its tool list changed
// since the last call to [Client.Tools].
func (c *Client) Stale() bool { return c.stale.Load() }

// Stderr returns the end of what a stdio server wrote to its standard
// error, for diagnostics. It is empty for HTTP servers.
func (c *Client) Stderr() string {
	if st, ok := c.t.(*stdio); ok {
		return st.stderrTail()
	}
	return ""
}

// Close ends the connection: it stops a stdio server, or ends the session
// of an HTTP server.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		c.closeErr = c.t.close()
	})
	return c.closeErr
}

// call sends a request and decodes its result into out.
func (c *Client) call(ctx context.Context, method string, params, out any) error {
	if c.closed.Load() {
		return ErrClosed
	}
	if d := c.server.timeout(); d > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	id := c.nextID.Add(1)
	m := message{JSONRPC: "2.0", ID: jsontext.Value(strconv.FormatInt(id, 10)), Method: method}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		m.Params = b
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	resp, err := c.t.request(ctx, id, body)
	if err != nil {
		if ctx.Err() != nil && method != "initialize" && !c.closed.Load() {
			// Tell the server to stop working on it; best effort.
			n, _ := json.Marshal(map[string]any{"requestId": id, "reason": ctx.Err().Error()})
			b, _ := json.Marshal(message{JSONRPC: "2.0", Method: "notifications/cancelled", Params: n})
			nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_ = c.t.notify(nctx, b)
			cancel()
		}
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out == nil {
		return nil
	}
	if len(resp.Result) == 0 {
		return errors.New("mcp: response has no result")
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return fmt.Errorf("mcp: decode %s result: %w", method, err)
	}
	return nil
}

// send sends a notification.
func (c *Client) send(ctx context.Context, method string, params any) error {
	m := message{JSONRPC: "2.0", Method: method}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		m.Params = b
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return c.t.notify(ctx, body)
}

// handle processes a message the server sent on its own: a request, which
// gets an answer, or a notification. It returns the answer to send, if any.
func (c *Client) handle(m *message) []byte {
	if len(m.ID) == 0 {
		switch m.Method {
		case "notifications/tools/list_changed":
			c.stale.Store(true)
		}
		return nil
	}
	resp := message{JSONRPC: "2.0", ID: m.ID}
	if m.Method == "ping" {
		resp.Result = jsontext.Value("{}")
	} else {
		resp.Error = &Error{Code: -32601, Message: "method not found: " + m.Method}
	}
	b, _ := json.Marshal(resp)
	return b
}

// idOf parses a numeric JSON-RPC id.
func idOf(v jsontext.Value) (int64, bool) {
	v = bytes.TrimSpace(v)
	if len(v) > 1 && v[0] == '"' {
		v = v[1 : len(v)-1]
	}
	n, err := strconv.ParseInt(string(v), 10, 64)
	return n, err == nil
}
