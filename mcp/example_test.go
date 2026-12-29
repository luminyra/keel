package mcp_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/mcp"
)

// A minimal MCP server with one tool, answering JSON.
func weatherServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     any    `json:"id,omitzero"`
			Method string `json:"method"`
		}
		_ = json.UnmarshalRead(r.Body, &m)
		var result any
		switch m.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "serverInfo": map[string]any{"name": "weather"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{
				"name": "forecast", "description": "Tomorrow's forecast.",
				"inputSchema": map[string]any{"type": "object"}, "annotations": map[string]any{"readOnlyHint": true},
			}}}
		case "tools/call":
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "Sunny, 21 °C"}}}
		default:
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}))
}

func Example() {
	srv := weatherServer()
	defer srv.Close()
	ctx := context.Background()

	// Without TrustReadOnly the agent asks before each call, although the
	// server marks the tool as read-only.
	c, err := mcp.Connect(ctx, mcp.Server{Name: "weather", URL: srv.URL, TrustReadOnly: true})
	if err != nil {
		panic(err)
	}
	defer c.Close()
	tools, err := c.Tools(ctx)
	if err != nil {
		panic(err)
	}
	spec := tools[0].Spec()
	fmt.Println(spec.Name, spec.ReadOnly)

	// The agent calls the tool like any other; here we call it directly.
	res, err := tools[0].Run(ctx, &keel.Call{Args: []byte(`{}`)})
	if err != nil {
		panic(err)
	}
	fmt.Println(res.Content[0].Text)
	// Output:
	// mcp__weather__forecast true
	// Sunny, 21 °C
}
