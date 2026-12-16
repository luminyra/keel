package model_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/model"
	"github.com/luminyra/loom"
)

func Example() {
	// A stand-in for the Anthropic API that streams one short answer.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"usage":{"input_tokens":12,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Paris."}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}

event: message_stop
data: {"type":"message_stop"}

`)
	}))
	defer srv.Close()

	p := model.Anthropic("sk-ant-example")
	p.BaseURL = srv.URL // normally left empty for api.anthropic.com
	claude := model.New(p, keel.ModelInfo{Name: "claude-sonnet-5-5"})

	req := &loom.Request{Messages: []loom.Message{{
		Role: loom.RoleUser, Parts: []loom.Part{loom.Text("Capital of France?")},
	}}}
	resp, err := claude.Stream(context.Background(), req, func(e loom.Event) error {
		if e.Kind == loom.EventText {
			fmt.Printf("delta %q\n", e.Text)
		}
		return nil
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(resp.Stop, resp.Usage.Input, resp.Usage.Output, claude.Info().Window)
	// Output:
	// delta "Paris."
	// end 12 3 200000
}
