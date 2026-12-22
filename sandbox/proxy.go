package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// BlockedMessage starts the body of the proxy's answer to a request for a
// host that is not allowed, so that tools can tell a sandbox denial from
// other failures.
const BlockedMessage = "blocked by the keel sandbox"

// proxyPort is the port the proxy listens on inside a Linux sandbox's
// network namespace, where nothing else listens.
const proxyPort = 3128

// AllowsDomain reports whether host, a name or an IP address without a
// port, matches one of the domain patterns: an exact name, or
// "*.example.com" for every name beneath example.com. Names compare
// without case and without a trailing dot.
func AllowsDomain(domains []string, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return false
	}
	for _, d := range domains {
		d = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
		if rest, ok := strings.CutPrefix(d, "*."); ok {
			if rest != "" && strings.HasSuffix(host, "."+rest) {
				return true
			}
		} else if d != "" && d == host {
			return true
		}
	}
	return false
}

// proxy is an HTTP proxy that forwards requests and CONNECT tunnels to the
// allowed domains only. It listens on loopback TCP and, for Linux
// sandboxes, on a Unix socket that a bridge inside the sandbox reaches.
type proxy struct {
	domains []string
	tcp     net.Listener
	unix    net.Listener
	sock    string
	srv     *http.Server
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	// forward carries the plain HTTP requests, over connections it keeps.
	forward *http.Transport
}

var (
	proxiesMu sync.Mutex
	proxies   = map[string]*proxy{}
)

// proxyFor returns the running proxy for a set of domains, starting it on
// first use. Proxies live as long as the process.
func proxyFor(domains []string) (*proxy, error) {
	key := slices.Clone(domains)
	slices.Sort(key)
	k := strings.Join(key, ",")
	proxiesMu.Lock()
	defer proxiesMu.Unlock()
	if p, ok := proxies[k]; ok {
		return p, nil
	}
	p, err := startProxy(key)
	if err != nil {
		return nil, err
	}
	proxies[k] = p
	return p, nil
}

func startProxy(domains []string) (*proxy, error) {
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	p := &proxy{domains: domains, dial: d.DialContext}
	p.forward = &http.Transport{
		DialContext:     func(ctx context.Context, network, addr string) (net.Conn, error) { return p.dial(ctx, network, addr) },
		IdleConnTimeout: 90 * time.Second,
	}
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("sandbox: start network proxy: %w", err)
	}
	p.tcp = tcp
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = p.srv.Serve(tcp) }()
	if goos == "linux" {
		dir, err := os.MkdirTemp("", "keel-proxy-")
		if err != nil {
			p.close()
			return nil, fmt.Errorf("sandbox: start network proxy: %w", err)
		}
		p.sock = filepath.Join(dir, "proxy.sock")
		unix, err := net.Listen("unix", p.sock)
		if err != nil {
			p.close()
			return nil, fmt.Errorf("sandbox: start network proxy: %w", err)
		}
		p.unix = unix
		go func() { _ = p.srv.Serve(unix) }()
	}
	return p, nil
}

// close stops the proxy and drops the connections it keeps to hosts.
func (p *proxy) close() {
	_ = p.srv.Close()
	p.forward.CloseIdleConnections()
}

// port returns the loopback TCP port of the proxy.
func (p *proxy) port() int { return p.tcp.Addr().(*net.TCPAddr).Port }

// env returns the variables that point HTTP clients at the proxy listening
// on port.
func proxyEnv(port int) []string {
	u := fmt.Sprintf("http://127.0.0.1:%d", port)
	var env []string
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		env = append(env, k+"="+u, strings.ToLower(k)+"="+u)
	}
	return append(env, "NO_PROXY=", "no_proxy=")
}

func (p *proxy) blocked(w http.ResponseWriter, host string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Keel-Sandbox", "blocked")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, "%s: network access to %s is not allowed\n", BlockedMessage, host)
}

// hopHeaders are removed when forwarding a request or a response.
var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Host == "" {
		http.Error(w, "keel sandbox proxy: only proxy requests are served", http.StatusBadRequest)
		return
	}
	if !AllowsDomain(p.domains, r.URL.Hostname()) {
		p.blocked(w, r.URL.Hostname())
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	resp, err := p.forward.RoundTrip(out)
	if err != nil {
		http.Error(w, "keel sandbox proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, h := range hopHeaders {
		resp.Header.Del(h)
	}
	maps.Copy(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "keel sandbox proxy: CONNECT needs host:port", http.StatusBadRequest)
		return
	}
	if !AllowsDomain(p.domains, host) {
		p.blocked(w, host)
		return
	}
	upstream, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, "keel sandbox proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "keel sandbox proxy: cannot tunnel", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		_ = client.Close()
		_ = upstream.Close()
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		// Bytes the client sent after the CONNECT request are buffered.
		if n := buf.Reader.Buffered(); n > 0 {
			b, _ := buf.Reader.Peek(n)
			_, _ = upstream.Write(b)
		}
		_, _ = io.Copy(upstream, client)
		closeWrite(upstream)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
	_ = client.Close()
	_ = upstream.Close()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// errNoBridge is returned on Linux when socat, which carries the
// sandbox's proxy traffic out of its network namespace, is missing.
var errNoBridge = errors.New("sandbox: limiting the network to domains on Linux needs socat on PATH")
