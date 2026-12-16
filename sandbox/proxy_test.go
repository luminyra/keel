package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAllowsDomain(t *testing.T) {
	domains := []string{"go.dev", "*.github.com", " Example.ORG. ", "", "*."}
	for host, want := range map[string]bool{
		"go.dev":              true,
		"GO.DEV.":             true,
		"pkg.go.dev":          false,
		"api.github.com":      true,
		"a.b.github.com":      true,
		"github.com":          false,
		"evilgithub.com":      false,
		"example.org":         true,
		"":                    false,
		"127.0.0.1":           false,
		"go.dev.attacker.com": false,
	} {
		if got := AllowsDomain(domains, host); got != want {
			t.Errorf("AllowsDomain(%q) = %v", host, got)
		}
	}
}

func TestProxyEnv(t *testing.T) {
	env := proxyEnv(4242)
	for _, want := range []string{"HTTP_PROXY=http://127.0.0.1:4242", "https_proxy=http://127.0.0.1:4242", "ALL_PROXY=http://127.0.0.1:4242", "NO_PROXY="} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %q: %q", want, env)
		}
	}
}

// testProxy starts a proxy for domains whose dialer sends every
// connection to target, so tests need no DNS.
func testProxy(t *testing.T, target string, domains ...string) *url.URL {
	t.Helper()
	p, err := startProxy(domains)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.srv.Close() })
	d := &net.Dialer{}
	p.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, target)
	}
	return &url.URL{Scheme: "http", Host: p.tcp.Addr().String()}
}

func TestProxyForwardsAllowedHosts(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Host", r.Host)
		fmt.Fprint(w, "hello from ", r.URL.Path)
	}))
	defer backend.Close()
	pu := testProxy(t, backend.Listener.Addr().String(), "allowed.test")
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}

	resp, err := client.Get("http://allowed.test/x")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "hello from /x" || resp.Header.Get("X-Seen-Host") != "allowed.test" {
		t.Fatalf("allowed: %d %q %v", resp.StatusCode, body, resp.Header)
	}

	resp, err = client.Get("http://denied.test/x")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.HasPrefix(string(body), BlockedMessage) || resp.Header.Get("X-Keel-Sandbox") != "blocked" {
		t.Fatalf("denied: %d %q", resp.StatusCode, body)
	}

	// Not a proxy request.
	resp, err = http.Get(pu.String() + "/direct")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("direct: %d", resp.StatusCode)
	}
}

func TestProxyUpstreamFailure(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close() // nothing listens there now
	pu := testProxy(t, addr, "allowed.test")
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	resp, err := client.Get("http://allowed.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
	conn, err := net.Dial("tcp", pu.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "CONNECT allowed.test:443 HTTP/1.1\r\nHost: allowed.test:443\r\n\r\n")
	r, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || r.StatusCode != http.StatusBadGateway {
		t.Fatalf("connect: %v %v", r, err)
	}
}

func TestProxyTunnels(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(c, c)
				c.Close()
			}()
		}
	}()
	pu := testProxy(t, echo.Addr().String(), "*.allowed.test")

	connect := func(target, early string) (*bufio.Reader, net.Conn, *http.Response) {
		conn, err := net.Dial("tcp", pu.Host)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n%s", target, target, early)
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatal(err)
		}
		return br, conn, resp
	}

	br, conn, resp := connect("api.allowed.test:443", "early ")
	if resp.StatusCode != 200 {
		t.Fatalf("tunnel status %d", resp.StatusCode)
	}
	fmt.Fprint(conn, "ping")
	conn.(*net.TCPConn).CloseWrite()
	got, _ := io.ReadAll(br)
	conn.Close()
	if string(got) != "early ping" {
		t.Fatalf("echoed %q", got)
	}

	_, conn, resp = connect("allowed.test:443", "")
	conn.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bare domain status %d", resp.StatusCode)
	}
	_, conn, resp = connect("no-port.allowed.test", "")
	conn.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("no port status %d", resp.StatusCode)
	}
}

func TestProxyForIsShared(t *testing.T) {
	a, err := proxyFor([]string{"b.test", "a.test"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := proxyFor([]string{"a.test", "b.test"})
	if err != nil || a != b || a.port() == 0 {
		t.Fatalf("proxies %p %p %v", a, b, err)
	}
}

func TestCommandDomainsDarwin(t *testing.T) {
	exe, _ := os.Executable()
	stub(t, "darwin", noBwrap, exe)
	cmd, err := Command(context.Background(), Policy{Mode: WorkspaceWrite, Domains: []string{"darwin.test"}}, t.TempDir(), []string{"true"})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := proxyFor([]string{"darwin.test"})
	profile := cmd.Args[2]
	want := fmt.Sprintf(`(allow network-outbound (remote ip "localhost:%d"))`, p.port())
	if !strings.Contains(profile, want) || strings.Contains(profile, "(allow network-outbound)\n") {
		t.Errorf("profile lacks the proxy rule:\n%s", profile)
	}
	if !slices.Contains(cmd.Env, fmt.Sprintf("HTTPS_PROXY=http://127.0.0.1:%d", p.port())) {
		t.Errorf("env lacks the proxy: %q", cmd.Env)
	}
	// With the network allowed, there is no proxy.
	cmd, err = Command(context.Background(), Policy{Mode: WorkspaceWrite, Network: true, Domains: []string{"darwin.test"}}, t.TempDir(), []string{"true"})
	if err != nil || cmd.Env != nil {
		t.Fatalf("network: env %q, %v", cmd.Env, err)
	}
}

func TestCommandDomainsLinux(t *testing.T) {
	socat := ""
	stub(t, "linux", func(name string) (string, error) {
		if name == "socat" && socat == "" {
			return "", os.ErrNotExist
		}
		return "/usr/bin/" + name, nil
	}, "")
	dir := t.TempDir()
	pol := Policy{Mode: WorkspaceWrite, Domains: []string{"linux.test"}}
	if _, err := Command(context.Background(), pol, dir, []string{"curl", "x"}); err != errNoBridge {
		t.Fatalf("without socat: %v", err)
	}
	socat = "yes"
	cmd, err := Command(context.Background(), pol, dir, []string{"curl", "x"})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := proxyFor(pol.Domains)
	args := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--unshare-net", "--unshare-pid", "--bind " + p.sock + " " + p.sock,
		"/bin/sh -c ", "keel-sandbox /usr/bin/socat " + p.sock + " curl x", "TCP-LISTEN:3128"} {
		if !strings.Contains(args, want) {
			t.Errorf("argv lacks %q:\n%s", want, args)
		}
	}
	if !slices.Contains(cmd.Env, "HTTP_PROXY=http://127.0.0.1:3128") {
		t.Errorf("env %q", cmd.Env)
	}
	if filepath.Base(p.sock) != "proxy.sock" {
		t.Errorf("socket %s", p.sock)
	}
}
