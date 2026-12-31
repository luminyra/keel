package tools

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
)

const webPage = `<!DOCTYPE html>
<html><head><title>Ignored</title><style>body{color:red}</style>
<script>var x = "<p>not text</p>";</script></head>
<body>
<nav><a href="/home">Home</a><nav>inner</nav> menu</nav>
<!-- a comment -->
<h1>Main   Title</h1>
<p>Hello, <b>world</b> &amp; friends.<br>Second line with <a href="/docs?a=1&amp;b=2">the docs</a> and <a href="#top">top</a>.</p>
<ul><li>one</li><li>two<ol><li>first</li><li>second</li></ol></li></ul>
<pre>
func main() {
	fmt.Println("&lt;hi&gt;")
}
</pre>
<p>Inline <code>x := 1</code> code and an <img src="a.png" alt="diagram"> image.</p>
<blockquote><p>Quoted</p></blockquote>
<table><tr><th>Name</th><th>Value</th></tr><tr><td>a</td><td>1</td></tr></table>
<hr>
<form><input name=q><button>Go</button></form>
<p>a < b and 3<4</p>
<textarea>raw <b>text</b></textarea>
<h2>End</h2>
</body></html>`

func webText(t *testing.T, doc string, base *url.URL) string {
	t.Helper()
	text, err := webHTMLToText(t.Context(), doc, base)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// The time to convert a page grows with its size, whatever it repeats.
func TestWebHTMLToTextLarge(t *testing.T) {
	for _, part := range []string{
		"<title></title>", "<script></script>", "<textarea>x</textarea>", "<li>", "<li>x", "<ul><li>x", "<ol>", "<a href=/x>y</a>", "<a href=/x>y ", "<a>",
		"<blockquote>x</blockquote>", "<blockquote>x", "<h1>", "<td>", "<br> ", "<pre> x", "</", "<", "<!---->", "<svg>", "<p>x ", "&amp;",
	} {
		doc := strings.Repeat(part, 512<<10/len(part))
		start := time.Now()
		text := webText(t, doc, nil)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%q took %v", part, d)
		}
		if len(text) > 24*len(doc) {
			t.Errorf("%q became %d times as long", part, len(text)/len(doc))
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := webHTMLToText(ctx, "<p>x", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

func TestWebHTMLToText(t *testing.T) {
	base, _ := url.Parse("https://example.com/guide/")
	got := webText(t, webPage, base)
	for _, want := range []string{
		"# Main Title",
		"Hello, world & friends.\nSecond line with [the docs](https://example.com/docs?a=1&b=2) and top.",
		"- one\n- two\n\n  1. first\n  2. second",
		"```\nfunc main() {\n\tfmt.Println(\"<hi>\")\n}\n```",
		"Inline `x := 1` code and an [image: diagram] image.",
		"> Quoted",
		"Name | Value\na | 1",
		"---",
		"a < b and 3<4",
		"raw <b>text</b>",
		"## End",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, bad := range []string{"Ignored", "color:red", "not text", "Home", "menu", "inner", "comment", "Go", "\n\n\n"} {
		if strings.Contains(got, bad) {
			t.Errorf("unexpected %q in:\n%s", bad, got)
		}
	}
	// Broken markup does not panic and keeps the text.
	for _, doc := range []string{"<p>unclosed <a href='x", "text <!-- open", "<!doctype", "<script>never closed", "<a href=javascript:x>js</a>", "<a href=':bad'>b</a>", "<pre>x</pre></pre>", "</ul></ol></blockquote><li>x"} {
		_ = webText(t, doc, nil)
	}
	if got := webText(t, `<a href="http://x">http://x</a>`, nil); got != "http://x" {
		t.Errorf("self link = %q", got)
	}
	for doc, want := range map[string]string{
		"<TITLE>a</tITLe>b": "b", "<textarea>a</b></textarea>c": "a</b>c",
		"<a href=http://x>a <a href=http://y>b</a> c</a>":       "[a](http://x) [b](http://y) c",
		"<pre>x    <a href=http://y><br></a></pre>":             "```\nx\n```",
		"<blockquote>a<blockquote>b</blockquote></blockquote>c": "> a\n>\n> > b\n\nc",
	} {
		if got := webText(t, doc, nil); got != want {
			t.Errorf("%s = %q, want %q", doc, got, want)
		}
	}
	if got := webText(t, `<p>a<code>b</code></p>`, nil); got != "a`b`" {
		t.Errorf("code = %q", got)
	}
}

// local allows the servers of the tests.
var local = []string{"127.0.0.1"}

func webServer(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("no user agent")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(webPage))
	})
	mux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"a":1}`))
	})
	mux.HandleFunc("/sniff", func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil
		w.Write([]byte("plain words"))
	})
	mux.HandleFunc("/long", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(strings.Repeat("é", 250)))
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write(make([]byte, 2000))
	})
	mux.HandleFunc("/binary", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte{0x89, 'P', 'N', 'G'})
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(404)
		w.Write([]byte("<h1>Not here</h1>"))
	})
	mux.HandleFunc("/hop", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/json", http.StatusFound) })
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop", http.StatusFound) })
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/x", http.StatusMovedPermanently)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func webFetch(t *testing.T, tool keel.Tool, args shArgs) (keel.Result, string, error) {
	t.Helper()
	c, _ := shCall(t, "", nil, args)
	res, err := tool.Run(t.Context(), c)
	var b strings.Builder
	for _, p := range res.Content {
		b.WriteString(p.Text)
	}
	return res, b.String(), err
}

func TestWebFetch(t *testing.T) {
	srv := webServer(t)
	tool := WebFetch(WebOptions{AllowInternal: local, MaxBytes: 100, MaxChars: 100})
	res, text, err := webFetch(t, tool, shArgs{"url": srv.URL + "/page"})
	if err == nil {
		t.Fatalf("page over MaxBytes fetched: %s", text)
	}
	tool = WebFetch(WebOptions{AllowInternal: local, MaxChars: 100, UserAgent: "test"})
	res, text, err = webFetch(t, tool, shArgs{"url": srv.URL + "/page"})
	if err != nil || !strings.Contains(text, "# Main Title") || !strings.Contains(text, "offset=100") {
		t.Fatalf("page: %v\n%s", err, text)
	}
	if d := res.Details.(WebFetchDetails); d.Status != 200 || d.ContentType != "text/html" || !d.Truncated {
		t.Errorf("details %+v", d)
	}
	_, text, _ = webFetch(t, tool, shArgs{"url": srv.URL + "/long", "offset": 200})
	if !strings.HasSuffix(text, "[Showing characters 200 to 250 of 250.]") || !strings.Contains(text, strings.Repeat("é", 50)) {
		t.Errorf("offset:\n%s", text)
	}
	if _, _, err := webFetch(t, tool, shArgs{"url": srv.URL + "/long", "offset": 251}); err == nil {
		t.Error("offset past the end accepted")
	}
	_, text, _ = webFetch(t, tool, shArgs{"url": srv.URL + "/hop"})
	if !strings.Contains(text, `{"a":1}`) || !strings.Contains(text, "/json") {
		t.Errorf("same-host redirect:\n%s", text)
	}
	_, text, _ = webFetch(t, tool, shArgs{"url": srv.URL + "/sniff"})
	if !strings.Contains(text, "plain words") || !strings.Contains(text, "text/plain") {
		t.Errorf("sniffed:\n%s", text)
	}
	_, text, err = webFetch(t, tool, shArgs{"url": srv.URL + "/away"})
	if err != nil || !strings.Contains(text, "https://elsewhere.example/x") {
		t.Errorf("cross-host redirect: %v %s", err, text)
	}
	if _, _, err := webFetch(t, tool, shArgs{"url": srv.URL + "/loop"}); err == nil || !strings.Contains(err.Error(), "redirects") {
		t.Errorf("redirect loop: %v", err)
	}
	if _, _, err := webFetch(t, tool, shArgs{"url": srv.URL + "/binary"}); err == nil || !strings.Contains(err.Error(), "image/png") {
		t.Errorf("binary: %v", err)
	}
	res, text, err = webFetch(t, tool, shArgs{"url": srv.URL + "/missing"})
	if err != nil || !res.IsError || !strings.Contains(text, "HTTP 404") || !strings.Contains(text, "# Not here") {
		t.Errorf("404: %v %s", err, text)
	}
	if _, _, err := webFetch(t, WebFetch(WebOptions{AllowInternal: local}), shArgs{"url": "http://127.0.0.1:1/x"}); err == nil {
		t.Error("unreachable host fetched")
	}
}

func TestWebFetchSummarize(t *testing.T) {
	srv := webServer(t)
	var gotPrompt string
	tool := WebFetch(WebOptions{AllowInternal: local, Client: &http.Client{}, Summarize: func(_ context.Context, text, prompt string) (string, error) {
		gotPrompt = prompt
		if strings.Contains(text, "Main Title") {
			return "The title is Main Title.", nil
		}
		return "", errors.New("no title")
	}})
	_, text, err := webFetch(t, tool, shArgs{"url": srv.URL + "/page", "prompt": "What is the title?"})
	if err != nil || gotPrompt != "What is the title?" || !strings.Contains(text, "The title is Main Title.") {
		t.Errorf("summary: %v %s", err, text)
	}
	if _, _, err := webFetch(t, tool, shArgs{"url": srv.URL + "/json", "prompt": "x"}); err == nil {
		t.Error("summarizer error ignored")
	}
	// Without a prompt the page itself is returned.
	if _, text, _ := webFetch(t, tool, shArgs{"url": srv.URL + "/json"}); !strings.Contains(text, `{"a":1}`) {
		t.Errorf("no prompt: %s", text)
	}
}

func TestWebFetchArgsAndScope(t *testing.T) {
	tool := WebFetch(WebOptions{})
	for _, args := range []shArgs{
		{"url": "ftp://example.com/x"},
		{"url": "https:///nohost"},
		{"url": "::bad"},
		{"url": "https://example.com", "offset": -1},
		{"url": "https://example.com", "extra": 1},
	} {
		if _, _, err := webFetch(t, tool, args); err == nil {
			t.Errorf("%v accepted", args)
		}
		c, _ := shCall(t, "", nil, args)
		if _, err := tool.(keel.Scoper).Scope(c); err == nil {
			t.Errorf("scope of %v accepted", args)
		}
	}
	c, _ := shCall(t, "", nil, shArgs{"url": "https://Docs.Example.com:8443/a"})
	sc, err := tool.(keel.Scoper).Scope(c)
	if err != nil || len(sc.Domains) != 1 || sc.Domains[0] != "docs.example.com" {
		t.Errorf("scope = %+v, %v", sc, err)
	}
	if s := tool.Spec(); s.Name != "WebFetch" || !s.ReadOnly {
		t.Errorf("spec %+v", s)
	}
	if clipRunes("abcdef", 3) != "abc…" || clipRunes("ab", 3) != "ab" {
		t.Error("clipRunes")
	}
	if (&webRedirect{to: "x"}).Error() != "redirect to x" {
		t.Error("redirect error")
	}
	// A request that cannot be built.
	if _, _, err := webFetch(t, tool, shArgs{"url": "http://exa mple.com/"}); err == nil {
		t.Error("bad host accepted")
	}
}

// A server cannot make the text much longer than its pages by the length of
// the URLs to which it redirects.
func TestWebFetchLongURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch n := len(r.URL.Path); {
		case n > 100:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<a href="next">more</a>`)
		case r.URL.Path == "/far":
			http.Redirect(w, r, "http://x.example/"+strings.Repeat("a", 9000), http.StatusFound)
		case r.URL.Path == "/long":
			http.Redirect(w, r, "/"+strings.Repeat("a", 9000)+"/", http.StatusFound)
		default:
			http.Redirect(w, r, "/"+strings.Repeat("a", 200)+"/", http.StatusFound)
		}
	}))
	defer srv.Close()
	tool := WebFetch(WebOptions{AllowInternal: local})
	for _, path := range []string{"/long", "/far"} {
		if _, text, err := webFetch(t, tool, shArgs{"url": srv.URL + path}); err == nil || !strings.Contains(err.Error(), "a redirect to a URL of more than") || len(err.Error()) > 1000 {
			t.Errorf("%s: %.200q %.200v", path, text, err)
		}
	}
	if _, text, err := webFetch(t, tool, shArgs{"url": srv.URL + "/short"}); err != nil || !strings.Contains(text, "a/next)") {
		t.Errorf("short: %q %v", text, err)
	}
	base, _ := url.Parse("https://x.example/" + strings.Repeat("a", 8000) + "/")
	const links = 200_000
	text, err := webHTMLToText(t.Context(), strings.Repeat("<a href=b>c</a> ", links), base)
	if err != nil || len(text) > webMaxGrowth+20*links || !strings.Contains(text, "aaa/b) [c]") || !strings.HasSuffix(text, "[c](b)") {
		t.Errorf("%d bytes, %v", len(text), err)
	}
}
