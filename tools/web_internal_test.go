package tools

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
)

// intranet is a server on loopback that counts the requests it gets.
func intranet(t *testing.T, h http.HandlerFunc) (port string, hits *int) {
	t.Helper()
	hits = new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		if h != nil {
			h(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "INTERNAL")
	}))
	t.Cleanup(srv.Close)
	_, port, _ = net.SplitHostPort(srv.Listener.Addr().String())
	return port, hits
}

func TestWebFetchInternal(t *testing.T) {
	port, hits := intranet(t, nil)
	for _, host := range []string{
		"127.0.0.1", "localhost", "LOCALHOST.", "127.1", "2130706433", "0x7f000001", "127.0.0.1.", "0.0.0.0", "[::]", "[::1]", "[::ffff:127.0.0.1]", "[::ffff:7f00:1]",
		"\uff11\uff12\uff17.\uff10.\uff10.\uff11", "127\u30020\u30020\u30021", "\uff4cocalhost",
	} {
		_, text, err := webFetch(t, WebFetch(WebOptions{}), shArgs{"url": "http://" + host + ":" + port + "/"})
		if err == nil || strings.Contains(text, "INTERNAL") {
			t.Errorf("%s was fetched: %q", host, text)
		} else if !strings.Contains(err.Error(), "internal address") && !strings.Contains(err.Error(), "not a valid IP address") {
			t.Errorf("%s: %v", host, err)
		}
	}
	if *hits != 0 {
		t.Errorf("the server got %d requests", *hits)
	}
}

// Nothing listens at these addresses; what counts is that nobody dials.
func TestWebFetchInternalRanges(t *testing.T) {
	for _, host := range []string{
		"10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.100.100.200", "224.0.0.1", "255.255.255.255", "198.18.0.1",
		"[fd00::1]", "[fd00:ec2::254]", "[fe80::1]", "[ff02::1]", "[::ffff:10.0.0.1]", "[::ffff:169.254.169.254]", "[64:ff9b::a9fe:a9fe]", "[::ffff:0:127.0.0.1]", "[2002:7f00:1::]",
	} {
		_, _, err := webFetch(t, WebFetch(WebOptions{}), shArgs{"url": "http://" + host + "/"})
		if err == nil || !strings.Contains(err.Error(), "internal address") {
			t.Errorf("%s: %v", host, err)
		}
	}
}

func TestWebFetchAllowInternal(t *testing.T) {
	port, _ := intranet(t, nil)
	for _, tc := range []struct {
		allow, host string
		ok          bool
	}{
		{"localhost", "localhost", true}, {"LocalHost", "LOCALHOST", true}, {"localhost", "127.0.0.1", false},
		{"127.0.0.1", "127.0.0.1", true}, {"127.0.0.1", "localhost", true}, {"127.0.0.0/8", "127.0.0.1", true}, {"[::1]", "127.0.0.1", false},
		{"10.0.0.0/8", "127.0.0.1", false}, {"*.internal", "localhost", false},
		{"localhost.", "localhost", true}, {"\uff4cocalhost", "localhost", true}, {"localhost", "\uff4cocalhost", true}, {"127.0.0.1", "\uff11\uff12\uff17.0.0.1", true},
	} {
		_, text, err := webFetch(t, WebFetch(WebOptions{AllowInternal: []string{tc.allow}}), shArgs{"url": "http://" + tc.host + ":" + port + "/"})
		if ok := err == nil && strings.Contains(text, "INTERNAL"); ok != tc.ok {
			t.Errorf("%s with %s allowed: %v %v", tc.host, tc.allow, ok, err)
		}
	}
	_, _, err := webFetch(t, WebFetch(WebOptions{}), shArgs{"url": "http://localhost:" + port + "/"})
	for _, want := range []string{"is loopback", `add "localhost" to allow_internal under [web]`, "--allow-internal localhost", "WebOptions.AllowInternal"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in: %v", want, err)
		}
	}
	for _, bad := range []string{"", "http://localhost", "localhost:3000", "*", "a.*.b", "10.0.0.0/99",
		"127.1", "10.0.0", "[::1", "::1]", "[10.0.0.1]", "localhost,foo", ".", "*.", "-x", "a\uff0fb", "127.0.0.1/8", "fd00::1/8"} {
		o := WebOptions{AllowInternal: []string{bad}}
		if o.Validate() == nil {
			t.Errorf("%q accepted", bad)
		}
		if _, _, err := webFetch(t, WebFetch(o), shArgs{"url": "https://example.com/"}); err == nil || !strings.Contains(err.Error(), "allowed internal host") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// fakeDNS makes every name resolve to the given addresses, one per lookup
// of an IPv4 address; the last one stays.
func fakeDNS(t *testing.T, answers ...string) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			// The question ends after the root label, type and class.
			end := 12 + strings.IndexByte(string(buf[12:n]), 0) + 5
			reply := append([]byte{buf[0], buf[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, buf[12:end]...)
			if buf[end-3] == 1 { // an A record
				reply[7] = 1
				reply = append(reply, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4)
				reply = append(reply, net.ParseIP(answers[0]).To4()...)
				if len(answers) > 1 {
					answers = answers[1:]
				}
			}
			_, _ = pc.WriteTo(reply, from)
		}
	}()
	old := net.DefaultResolver
	t.Cleanup(func() { net.DefaultResolver = old })
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
}

// The address a name resolves to counts when the connection is made.
func TestWebFetchResolvedName(t *testing.T) {
	port, hits := intranet(t, nil)
	fakeDNS(t, "127.0.0.1")
	_, _, err := webFetch(t, WebFetch(WebOptions{}), shArgs{"url": "http://public.test:" + port + "/"})
	if err == nil || !strings.Contains(err.Error(), "internal address") || !strings.Contains(err.Error(), `"public.test"`) || *hits != 0 {
		t.Errorf("%d requests, %v", *hits, err)
	}
	if _, text, err := webFetch(t, WebFetch(WebOptions{AllowInternal: []string{"*.test"}}), shArgs{"url": "http://public.test:" + port + "/"}); err != nil || !strings.Contains(text, "INTERNAL") {
		t.Errorf("allowed by name: %v", err)
	}
}

// Behind a proxy, and with a transport that dials by itself, names are
// looked up before each request, redirects included.
func TestWebFetchProxy(t *testing.T) {
	port, hits := intranet(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, "/next", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "VIA PROXY")
	})
	proxy := &url.URL{Scheme: "http", Host: "127.0.0.1:" + port}
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, proxy.Host)
	}
	for name, tr := range map[string]http.RoundTripper{
		"proxy": &http.Transport{Proxy: http.ProxyURL(proxy)}, "dialer": &http.Transport{DialContext: dial},
	} {
		fetch := func(u string, dns ...string) (string, error) {
			fakeDNS(t, dns...)
			*hits = 0
			_, text, err := webFetch(t, WebFetch(WebOptions{Client: &http.Client{Transport: tr}}), shArgs{"url": u})
			return text, err
		}
		if text, err := fetch("http://site.test/", "93.184.215.14"); err != nil || !strings.Contains(text, "VIA PROXY") {
			t.Errorf("%s: a public name: %v", name, err)
		}
		if _, err := fetch("http://site.test/", "169.254.169.254"); err == nil || !strings.Contains(err.Error(), "link-local") || *hits != 0 {
			t.Errorf("%s: an internal name: %d requests, %v", name, *hits, err)
		}
		if _, err := fetch("http://site.test/hop", "93.184.215.14", "10.0.0.1"); err == nil || !strings.Contains(err.Error(), "private") || *hits != 1 {
			t.Errorf("%s: a redirect to a name that moved: %d requests, %v", name, *hits, err)
		}
		for _, u := range []string{"http://127.0.0.1/", "http://[::1]/", "http://2130706433/", "http://0x7f.1/"} {
			if _, err := fetch(u, "93.184.215.14"); err == nil || *hits != 0 {
				t.Errorf("%s: %s: %d requests, %v", name, u, *hits, err)
			}
		}
	}
	// A direct connection goes past the proxy function when it says so.
	direct := &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return nil, nil }}
	if _, _, err := webFetch(t, WebFetch(WebOptions{Client: &http.Client{Transport: direct}}), shArgs{"url": "http://localhost:" + port + "/"}); err == nil {
		t.Error("a direct connection was not checked")
	}
}

// connectProxy is a proxy that only notes what it is asked to connect to.
func connectProxy(t *testing.T) (*url.URL, *[]string) {
	t.Helper()
	asked := new([]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked = append(*asked, r.Host)
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "PAGE")
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u, asked
}

// A proxy gets host names in ASCII, so that is what must be checked.
func TestWebFetchProxyUnicode(t *testing.T) {
	proxy, asked := connectProxy(t)
	o := WebOptions{Client: &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}}
	for _, scheme := range []string{"http", "https"} {
		for _, host := range []string{
			"\uff11\uff12\uff17.\uff10.\uff10.\uff11", "\uff11\uff16\uff19\u3002\uff12\uff15\uff14\u3002\uff11\uff16\uff19\u3002\uff12\uff15\uff14", "127\u30020\u30020\u30021", "\uff4cocalhost", "\uff11\uff12\uff17.1", "a\uff0fb.test",
		} {
			if _, _, err := webFetch(t, WebFetch(o), shArgs{"url": scheme + "://" + host + "/"}); err == nil || len(*asked) > 0 {
				t.Errorf("%s://%s: %v, the proxy was asked for %q", scheme, host, err, *asked)
			}
			*asked = nil
		}
	}
	fakeDNS(t, "93.184.216.34")
	if _, _, err := webFetch(t, WebFetch(o), shArgs{"url": "http://b\u00fccher.example/"}); err != nil || len(*asked) != 1 || (*asked)[0] != "xn--bcher-kva.example" {
		t.Errorf("%v, the proxy was asked for %q", err, *asked)
	}
}

// Without an answer from the local DNS, the proxy decides, and soon.
func TestWebFetchProxyDeadDNS(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0") // never answers
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	old := net.DefaultResolver
	defer func() { net.DefaultResolver = old }()
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	proxy, _ := connectProxy(t)
	o := WebOptions{Client: &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}}
	start := time.Now()
	_, text, err := webFetch(t, WebFetch(o), shArgs{"url": "http://go.dev/"})
	if took := time.Since(start); err != nil || !strings.Contains(text, "PAGE") || took > 10*time.Second {
		t.Errorf("after %v: %q %v", took, text, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := WebFetch(o).Run(ctx, &keel.Call{Args: []byte(`{"url":"http://go.dev/"}`)}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a call that is over: %v", err)
	}
}

// Rules hold for every spelling of a host.
func TestWebFetchScopeHost(t *testing.T) {
	for in, want := range map[string]string{"GO.dev": "go.dev", "\uff47o.dev": "go.dev", "go.dev.": "go.dev", "b\u00fccher.example": "xn--bcher-kva.example", "a\uff0fb": ""} {
		sc, err := WebFetch(WebOptions{}).(keel.Scoper).Scope(&keel.Call{Args: []byte(`{"url":"http://` + in + `/"}`)})
		if want == "" && err == nil || want != "" && (err != nil || len(sc.Domains) != 1 || sc.Domains[0] != want) {
			t.Errorf("scope of %q = %q, %v", in, sc.Domains, err)
		}
	}
}
