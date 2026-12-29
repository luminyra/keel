package mcp

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"regexp"
	"sync"

	"github.com/luminyra/keel"
	"github.com/luminyra/loom"
)

// ToolInfo is a tool as the server lists it.
type ToolInfo struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitzero"`
	Description string         `json:"description,omitzero"`
	InputSchema jsontext.Value `json:"inputSchema,omitzero"`
	Annotations struct {
		Title           string `json:"title,omitzero"`
		ReadOnlyHint    bool   `json:"readOnlyHint,omitzero"`
		DestructiveHint *bool  `json:"destructiveHint,omitzero"`
		IdempotentHint  bool   `json:"idempotentHint,omitzero"`
		OpenWorldHint   *bool  `json:"openWorldHint,omitzero"`
	} `json:"annotations,omitzero"`
}

// List returns the server's tools as the server describes them, following
// pagination.
func (c *Client) List(ctx context.Context) ([]ToolInfo, error) {
	var all []ToolInfo
	cursor := ""
	for range 1000 {
		var params map[string]any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		var res struct {
			Tools      []ToolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor,omitzero"`
		}
		if err := c.call(ctx, "tools/list", params, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" || res.NextCursor == cursor {
			return all, nil
		}
		cursor = res.NextCursor
	}
	return nil, errors.New("mcp: tools/list did not end")
}

// Tools returns the server's tools as keel tools named
// mcp__<server>__<tool>. It clears [Client.Stale].
func (c *Client) Tools(ctx context.Context) ([]keel.Tool, error) {
	c.stale.Store(false)
	infos, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	tools := make([]keel.Tool, len(infos))
	for i, info := range infos {
		tools[i] = &tool{c: c, info: info, name: ToolName(c.server.Name, info.Name)}
	}
	return tools, nil
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// ToolName returns the keel name of a server's tool: mcp__<server>__<tool>
// with other characters than letters, digits, "_" and "-" replaced by "_",
// shortened to 64 characters with a hash suffix when longer.
func ToolName(server, name string) string {
	n := "mcp__" + unsafeChars.ReplaceAllString(server, "_") + "__" + unsafeChars.ReplaceAllString(name, "_")
	if len(n) <= 64 {
		return n
	}
	sum := sha1.Sum([]byte(server + "\x00" + name))
	return n[:55] + "_" + hex.EncodeToString(sum[:4])
}

// tool adapts a server tool to keel.
type tool struct {
	c    *Client
	info ToolInfo
	name string
}

func (t *tool) Spec() keel.ToolSpec {
	desc := t.info.Description
	if desc == "" {
		desc = t.info.Title
	}
	if desc == "" {
		desc = t.info.Annotations.Title
	}
	schema := t.info.InputSchema
	if len(schema) == 0 {
		schema = jsontext.Value(`{"type":"object","properties":{}}`)
	}
	return keel.ToolSpec{
		Name:        t.name,
		Description: desc,
		Schema:      schema,
		ReadOnly:    t.readOnly(),
		Idempotent:  t.info.Annotations.IdempotentHint,
	}
}

// readOnly reports whether the tool counts as read-only: its server must be
// trusted to say so, and not contradict itself.
func (t *tool) readOnly() bool {
	a := t.info.Annotations
	return t.c.server.TrustReadOnly && a.ReadOnlyHint && (a.DestructiveHint == nil || !*a.DestructiveHint)
}

// content is an MCP content block.
type content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitzero"`
	Data     string `json:"data,omitzero"`
	MimeType string `json:"mimeType,omitzero"`
	URI      string `json:"uri,omitzero"`
	Name     string `json:"name,omitzero"`
	Resource *struct {
		URI      string `json:"uri"`
		MimeType string `json:"mimeType,omitzero"`
		Text     string `json:"text,omitzero"`
		Blob     string `json:"blob,omitzero"`
	} `json:"resource,omitzero"`
}

// CallResult is the result of tools/call.
type CallResult struct {
	Content           []content      `json:"content"`
	StructuredContent jsontext.Value `json:"structuredContent,omitzero"`
	IsError           bool           `json:"isError,omitzero"`
}

func (t *tool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	args := call.Args
	if len(args) == 0 || string(args) == "null" {
		args = jsontext.Value("{}")
	}
	var res CallResult
	err := t.c.call(ctx, "tools/call", map[string]any{"name": t.info.Name, "arguments": args}, &res)
	if err != nil {
		return keel.Result{}, err
	}
	return convert(res), nil
}

// convert maps MCP content to keel content.
func convert(res CallResult) keel.Result {
	out := keel.Result{IsError: res.IsError}
	hasText := false
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			hasText = true
			out.Content = append(out.Content, loom.Text(c.Text))
		case "image":
			out.Content = append(out.Content, loom.Part{Kind: loom.PartImage, Media: &loom.Media{MIMEType: c.MimeType, Data: c.Data}})
		case "audio":
			out.Content = append(out.Content, loom.Text(fmt.Sprintf("[audio (%s) omitted]", c.MimeType)))
		case "resource_link":
			hasText = true
			s := "Resource: " + c.URI
			if c.Name != "" {
				s += " (" + c.Name + ")"
			}
			out.Content = append(out.Content, loom.Text(s))
		case "resource":
			if c.Resource == nil {
				continue
			}
			hasText = true
			s := "Resource " + c.Resource.URI
			switch {
			case c.Resource.Text != "":
				s += ":\n" + c.Resource.Text
			case c.Resource.Blob != "":
				s += fmt.Sprintf(" (%s, %d bytes base64, not shown)", c.Resource.MimeType, len(c.Resource.Blob))
			}
			out.Content = append(out.Content, loom.Text(s))
		default:
			out.Content = append(out.Content, loom.Text(fmt.Sprintf("[%s content omitted]", c.Type)))
		}
	}
	if len(res.StructuredContent) > 0 {
		if !hasText {
			out.Content = append(out.Content, loom.Text(string(res.StructuredContent)))
		}
		out.Details = res.StructuredContent
	}
	return out
}

// ConnectAll connects to the servers in parallel and returns the tools of
// those that answered. close closes every connection. errs maps the names
// of the servers that failed to their errors.
func ConnectAll(ctx context.Context, servers []Server) (tools []keel.Tool, clients []*Client, close func() error, errs map[string]error) {
	type result struct {
		c     *Client
		tools []keel.Tool
		err   error
	}
	results := make([]result, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Go(func() {
			c, err := Connect(ctx, s)
			if err != nil {
				results[i].err = err
				return
			}
			ts, err := c.Tools(ctx)
			if err != nil {
				_ = c.Close()
				results[i].err = fmt.Errorf("mcp: list tools of %s: %w", s.Name, err)
				return
			}
			results[i] = result{c: c, tools: ts}
		})
	}
	wg.Wait()
	errs = map[string]error{}
	for i, r := range results {
		if r.err != nil {
			errs[servers[i].Name] = r.err
			continue
		}
		clients = append(clients, r.c)
		tools = append(tools, r.tools...)
	}
	close = func() error {
		var all []error
		for _, c := range clients {
			all = append(all, c.Close())
		}
		return errors.Join(all...)
	}
	return tools, clients, close, errs
}
