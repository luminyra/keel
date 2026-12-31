package tools

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/hostname"
)

// WebOptions configure the WebFetch tool.
type WebOptions struct {
	// Client sends the requests. Nil uses a client with Timeout. Its
	// CheckRedirect is replaced, and its Transport wrapped to refuse
	// internal addresses; see AllowInternal.
	Client *http.Client
	// AllowInternal lists the internal hosts that may be fetched: host
	// names, "*.example.com" for the names beneath example.com, IP
	// addresses, or networks such as "10.0.0.0/8". Without an entry,
	// WebFetch refuses loopback, private, link-local (which has the
	// metadata services of clouds), carrier-grade NAT, multicast,
	// unspecified and reserved addresses, IPv4 and IPv6. A name entry
	// allows whatever the name resolves to.
	//
	// The address is checked when the connection is made, so a name that
	// resolves to an internal address is refused, too. With a proxy, as
	// HTTP_PROXY and HTTPS_PROXY set it, or a Client whose Transport dials
	// by itself, keel does not make that connection: it checks what the
	// name resolves to here, and leaves names that do not resolve to the
	// proxy, which must have a policy of its own to rule out the rest.
	AllowInternal []string
	// Timeout limits one fetch. Zero is 30 seconds.
	Timeout time.Duration
	// MaxBytes caps the response body. Zero is 10 MB.
	MaxBytes int64
	// MaxChars caps the text returned at once. Zero is 100000.
	MaxChars int
	// UserAgent is sent with each request. Empty uses "keel".
	UserAgent string
	// Summarize, when not nil, answers the call's prompt about the page's
	// text, typically with a small model, so the page itself stays out of
	// the agent's context. Without it the prompt is ignored and the text
	// is returned.
	Summarize func(ctx context.Context, text, prompt string) (string, error)
}

// Validate reports an entry of AllowInternal that is not a host, address or
// network. [WebFetch] fails every call with the same error.
func (o WebOptions) Validate() error {
	_, _, err := parseInternal(o.AllowInternal)
	return err
}

const (
	webMaxRedirects = 5
	// webMaxURL is how long a URL to which a server redirects may be.
	webMaxURL = 8 << 10
)

const webFetchDescription = `Fetches a web page or file over HTTP(S) and returns its content as text; HTML is converted to Markdown-like text.

- Use it for documentation, issues and other pages you have a URL for.
- Redirects to another host are not followed; the result names the new URL so you can fetch it.
- Internal addresses, such as localhost and private networks, are refused unless the user allowed them.
- Long pages come in pieces: call again with the offset the result gives.
- prompt says what you are looking for; when the runtime can, it answers it instead of returning the whole page.`

type webArgs struct {
	URL    string `json:"url"`
	Prompt string `json:"prompt,omitzero"`
	Offset int    `json:"offset,omitzero"`
}

func (a webArgs) Validate() error {
	if a.Offset < 0 {
		return errors.New("offset must not be negative")
	}
	_, err := webParse(a.URL)
	return err
}

func webParse(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("url: only http and https are supported, not %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("url: no host")
	}
	return u, nil
}

var webSchema = jsontext.Value(`{
  "type": "object",
  "properties": {
    "url": {"type": "string", "description": "The http or https URL to fetch."},
    "prompt": {"type": "string", "description": "What to look for in the page."},
    "offset": {"type": "integer", "minimum": 0, "description": "Character offset to continue a long page from."}
  },
  "required": ["url"],
  "additionalProperties": false
}`)

// WebFetchDetails are the details of a WebFetch result.
type WebFetchDetails struct {
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type,omitzero"`
	Bytes       int    `json:"bytes"`
	// Chars is the length of the converted text, in characters.
	Chars     int  `json:"chars"`
	Truncated bool `json:"truncated,omitzero"`
}

type webTool struct {
	o         WebOptions
	transport *webTransport
	err       error // of the options
}

// WebFetch returns the WebFetch tool. Its scope names the URL's host for
// rules such as WebFetch(domain:go.dev).
// It refuses internal addresses that [WebOptions].AllowInternal does not
// list.
func WebFetch(o WebOptions) keel.Tool {
	t := &webTool{o: o}
	var base http.RoundTripper
	if o.Client != nil {
		base = o.Client.Transport
	}
	t.transport, t.err = newWebTransport(base, o.AllowInternal)
	return t
}

func (t *webTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{Name: "WebFetch", Description: webFetchDescription, Schema: webSchema, ReadOnly: true, Idempotent: true}
}

func (t *webTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a webArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	u, _ := webParse(a.URL)
	if _, err := hostname.ASCII(u.Hostname()); err != nil {
		return keel.Scope{}, err
	}
	return keel.Scope{Domains: []string{hostname.Same(u.Hostname())}}, nil
}

// webRedirect reports a redirect to another host.
type webRedirect struct{ to string }

func (e *webRedirect) Error() string { return "redirect to " + e.to }

var errLongRedirect = fmt.Errorf("a redirect to a URL of more than %d bytes", webMaxURL)

func (t *webTool) client() *http.Client {
	c := &http.Client{}
	if t.o.Client != nil {
		*c = *t.o.Client
	}
	c.Transport = t.transport
	if c.Timeout == 0 {
		c.Timeout = t.o.Timeout
		if c.Timeout == 0 {
			c.Timeout = 30 * time.Second
		}
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > webMaxRedirects {
			return fmt.Errorf("more than %d redirects", webMaxRedirects)
		}
		if len(req.URL.String()) > webMaxURL {
			return errLongRedirect
		}
		if !strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) {
			return &webRedirect{to: req.URL.String()}
		}
		return nil
	}
	return c
}

func (t *webTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	if t.err != nil {
		return keel.Result{}, t.err
	}
	var a webArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	u, _ := webParse(a.URL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return keel.Result{}, err
	}
	ua := t.o.UserAgent
	if ua == "" {
		ua = "keel"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "text/html, text/markdown, text/plain, application/json;q=0.9, */*;q=0.5")
	resp, err := t.client().Do(req)
	if err != nil {
		if r, ok := errors.AsType[*webRedirect](err); ok {
			return keel.Text(fmt.Sprintf("%s redirects to another host: %s\nFetch that URL to follow the redirect.", u, r.to)), nil
		}
		if errors.Is(err, errLongRedirect) {
			err = errLongRedirect // without the URL, which the other has
		}
		return keel.Result{}, fmt.Errorf("fetch %s: %w", u, internalError(u, err))
	}
	defer resp.Body.Close()
	limit := t.o.MaxBytes
	if limit <= 0 {
		limit = 10 << 20
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return keel.Result{}, fmt.Errorf("read %s: %w", u, err)
	}
	if int64(len(body)) > limit {
		return keel.Result{}, fmt.Errorf("the response of %s is larger than %d bytes", u, limit)
	}
	ctype := resp.Header.Get("Content-Type")
	media, _, _ := mime.ParseMediaType(ctype)
	if media == "" {
		media = http.DetectContentType(body)
		media, _, _ = mime.ParseMediaType(media)
	}
	d := WebFetchDetails{URL: resp.Request.URL.String(), Status: resp.StatusCode, ContentType: media, Bytes: len(body)}
	var text string
	switch {
	case media == "text/html" || media == "application/xhtml+xml":
		if text, err = webHTMLToText(ctx, string(body), resp.Request.URL); err != nil {
			return keel.Result{}, err
		}
	case strings.HasPrefix(media, "text/") || media == "application/json" || strings.HasSuffix(media, "+json") ||
		media == "application/xml" || strings.HasSuffix(media, "+xml") || media == "application/javascript":
		text = string(body)
	default:
		return keel.Result{}, fmt.Errorf("%s returned %s content, which WebFetch cannot show as text", u, media)
	}
	text = strings.ToValidUTF8(text, "�")
	if resp.StatusCode >= 400 {
		return keel.Result{Content: keel.Text(fmt.Sprintf("%s returned HTTP %d.\n\n%s", u, resp.StatusCode, clipRunes(text, 2000))).Content,
			IsError: true, Details: d}, nil
	}
	d.Chars = utf8.RuneCountInString(text)
	if a.Prompt != "" && t.o.Summarize != nil {
		answer, err := t.o.Summarize(ctx, text, a.Prompt)
		if err != nil {
			return keel.Result{}, fmt.Errorf("summarize %s: %w", u, err)
		}
		return keel.Result{Content: keel.Text(fmt.Sprintf("URL: %s\n\n%s", d.URL, answer)).Content, Details: d}, nil
	}
	maxChars := t.o.MaxChars
	if maxChars <= 0 {
		maxChars = 100000
	}
	runes := []rune(text)
	if a.Offset > len(runes) {
		return keel.Result{}, fmt.Errorf("offset %d is past the end of the text (%d characters)", a.Offset, len(runes))
	}
	end := min(a.Offset+maxChars, len(runes))
	var b strings.Builder
	fmt.Fprintf(&b, "URL: %s\nContent-Type: %s\n\n", d.URL, media)
	b.WriteString(string(runes[a.Offset:end]))
	if a.Offset > 0 || end < len(runes) {
		d.Truncated = end < len(runes)
		fmt.Fprintf(&b, "\n\n[Showing characters %d to %d of %d.", a.Offset, end, len(runes))
		if end < len(runes) {
			fmt.Fprintf(&b, " Call WebFetch again with offset=%d to continue.", end)
		}
		b.WriteString("]")
	}
	return keel.Result{Content: keel.Text(b.String()).Content, Details: d}, nil
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
