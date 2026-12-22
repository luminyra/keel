package model

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/loom"
	"github.com/luminyra/trans/sse"
)

// ErrIdleTimeout reports a stream that sent no event for the provider's
// IdleTimeout.
var ErrIdleTimeout = errors.New("keel/model: stream idle timeout")

// Model is one model of a [Provider]. It implements [keel.Model] and is
// safe for concurrent use.
type Model struct {
	p    *Provider
	info keel.ModelInfo
}

var _ keel.Model = (*Model)(nil)

// New returns the model info.Name of provider p. Fields of info left zero
// are filled from [Lookup] where the name is known, and Dialect is always
// the provider's.
func New(p *Provider, info keel.ModelInfo) *Model {
	if known, ok := Lookup(info.Name); ok {
		if info.Window == 0 {
			info.Window = known.Window
		}
		if info.MaxOutput == 0 {
			info.MaxOutput = known.MaxOutput
		}
		if !info.Images {
			info.Images = known.Images
		}
	}
	info.Dialect = p.Dialect.Name()
	return &Model{p: p, info: info}
}

// Info describes the model.
func (m *Model) Info() keel.ModelInfo { return m.info }

// Stream sends req and passes the response's events to emit as they
// arrive. A request that fails before any event reached emit is retried
// when the failure is transient: rate limits, overload, server errors,
// timeouts and broken connections. A request that does not fit the
// context window, and a failure after output started, is not retried.
// Provider errors are returned as *loom.Error.
func (m *Model) Stream(ctx context.Context, req *loom.Request, emit func(loom.Event) error) (*loom.Response, error) {
	r := *req
	r.Stream = true
	body, err := m.p.Dialect.EncodeRequest(&r, &loom.Options{Model: m.info.Name, MaxTokens: m.info.MaxOutput})
	if err != nil {
		return nil, fmt.Errorf("keel/model: encode request: %w", err)
	}
	retries := m.p.maxRetries()
	for attempt := 0; ; attempt++ {
		resp, started, hint, err := m.once(ctx, body, emit)
		if err == nil {
			return resp, nil
		}
		if started || attempt >= retries || ctx.Err() != nil || !retryable(err) {
			return resp, err
		}
		wait := backoff(attempt+1, hint)
		if m.p.OnRetry != nil {
			m.p.OnRetry(attempt+1, wait, err)
		}
		if werr := m.p.wait(ctx, wait); werr != nil {
			return nil, err
		}
	}
}

// retryable reports whether a failure before any output may be retried.
func retryable(err error) bool {
	if keel.IsContextOverflow(err) {
		return false
	}
	if le, ok := errors.AsType[*loom.Error](err); ok {
		switch le.Kind {
		case loom.ErrorRateLimit, loom.ErrorOverloaded, loom.ErrorServer, loom.ErrorTimeout:
			return true
		}
		return false
	}
	if errors.Is(err, loom.ErrMalformed) || errors.As(err, new(permanent)) {
		return false
	}
	// Connection failures, truncated streams and idle timeouts.
	return true
}

// maxEvent bounds one event of a stream, as in loom: an event can hold a
// whole generated image.
const maxEvent = 64 << 20

// once sends one request. started reports whether an event reached emit;
// hint is the server's retry hint.
func (m *Model) once(ctx context.Context, body []byte, emit func(loom.Event) error) (resp *loom.Response, started bool, hint time.Duration, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var idle atomic.Bool
	timeout := m.p.idleTimeout()
	timer := time.AfterFunc(timeout, func() { idle.Store(true); cancel() })
	defer timer.Stop()
	fail := func(err error) error {
		if idle.Load() {
			return ErrIdleTimeout
		}
		return err
	}

	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, m.p.endpoint(m.info.Name), bytes.NewReader(body))
	if err != nil {
		return nil, false, 0, permanent{fmt.Errorf("keel/model: %w", err)}
	}
	hreq.Header = m.p.header()
	hres, err := m.p.client().Do(hreq)
	if err != nil {
		return nil, false, 0, fail(fmt.Errorf("keel/model: %w", unwrapURL(err)))
	}
	defer hres.Body.Close()
	if hres.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(hres.Body, 1<<20))
		return nil, false, retryAfter(hres.Header, time.Now()), m.p.Dialect.DecodeError(hres.StatusCode, data)
	}

	acc := newAssembler()
	var held []loom.Event // start and usage events held until output begins
	var streamErr error
	forward := func(e loom.Event) error {
		acc.add(e)
		if e.Kind == loom.EventError {
			if e.Err != nil {
				streamErr = e.Err
			}
			return nil
		}
		if !started && (e.Kind == loom.EventStart || e.Kind == loom.EventUsage) {
			held = append(held, e)
			return nil
		}
		for _, h := range held {
			if err := emit(h); err != nil {
				return err
			}
		}
		held = nil
		started = true
		return emit(e)
	}
	reader := sse.NewReader(hres.Body)
	reader.MaxEventSize = maxEvent
	dec := m.p.Dialect.NewStreamDecoder()
	for {
		ev, err := reader.Next()
		timer.Reset(timeout)
		if err == io.EOF {
			break
		}
		if err != nil {
			return acc.response(), started, 0, fail(fmt.Errorf("keel/model: read stream: %w", err))
		}
		if err := dec.Decode(ev, forward); err != nil {
			return acc.response(), started, 0, fail(err)
		}
		if streamErr != nil {
			return acc.response(), started, 0, streamErr
		}
	}
	if err := dec.Close(forward); err != nil {
		return acc.response(), started, 0, fail(err)
	}
	if streamErr != nil {
		return acc.response(), started, 0, streamErr
	}
	for _, h := range held {
		if err := emit(h); err != nil {
			return acc.response(), started, 0, err
		}
	}
	return acc.response(), started, 0, nil
}

// permanent marks an error that a retry cannot fix.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

// unwrapURL drops the *url.Error wrapper's method and URL, keeping the
// cause, so that messages do not repeat the endpoint.
func unwrapURL(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}

// assembler builds a response from stream events.
type assembler struct {
	mu    sync.Mutex
	resp  loom.Response
	index map[int]int // event part index -> position in resp.Parts
	args  map[int]*bytes.Buffer
	texts map[int]*strings.Builder // text so far of each part, built without copying
}

func newAssembler() *assembler {
	return &assembler{index: map[int]int{}, args: map[int]*bytes.Buffer{}, texts: map[int]*strings.Builder{}}
}

func (a *assembler) part(i int) *loom.Part {
	pos, ok := a.index[i]
	if !ok {
		a.resp.Parts = append(a.resp.Parts, loom.Part{Kind: loom.PartText})
		pos = len(a.resp.Parts) - 1
		a.index[i] = pos
	}
	return &a.resp.Parts[pos]
}

func (a *assembler) add(e loom.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch e.Kind {
	case loom.EventStart:
		a.resp.ID, a.resp.Model, a.resp.Created = e.ID, e.Model, e.Created
	case loom.EventPartStart:
		p := a.part(e.Index)
		p.Kind, p.Media = e.Part, e.Media
		if !e.Signature.IsZero() {
			p.Signature = e.Signature
		}
		if e.Part == loom.PartToolCall {
			p.ToolCall = &loom.ToolCall{ID: e.ID, Name: e.Name}
			a.args[e.Index] = &bytes.Buffer{}
		}
	case loom.EventText, loom.EventThinking:
		p := a.part(e.Index)
		b := a.texts[e.Index]
		if b == nil {
			b = &strings.Builder{}
			b.WriteString(p.Text)
			a.texts[e.Index] = b
		}
		b.WriteString(e.Text)
		p.Text = b.String()
	case loom.EventSignature:
		a.part(e.Index).Signature = e.Signature
	case loom.EventArgs:
		if b := a.args[e.Index]; b != nil {
			b.WriteString(e.Text)
		}
	case loom.EventPartStop:
		p := a.part(e.Index)
		if b := a.args[e.Index]; b != nil && p.ToolCall != nil {
			p.ToolCall.Args = bytes.Clone(b.Bytes())
		}
	case loom.EventUsage:
		a.resp.Usage = e.Usage
	case loom.EventStop:
		a.resp.Stop, a.resp.StopSequence, a.resp.RawStop = e.Stop, e.StopSequence, e.RawStop
	}
}

// response returns the response so far; tool calls whose part did not stop
// get the arguments received.
func (a *assembler) response() *loom.Response {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.resp
	r.Parts = append([]loom.Part(nil), a.resp.Parts...)
	for i, pos := range a.index {
		p := &r.Parts[pos]
		if b := a.args[i]; b != nil && p.ToolCall != nil && p.ToolCall.Args == nil {
			c := *p.ToolCall
			c.Args = bytes.Clone(b.Bytes())
			p.ToolCall = &c
		}
	}
	return &r
}
