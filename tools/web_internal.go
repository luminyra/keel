package tools

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/luminyra/keel/internal/hostname"
	"github.com/luminyra/keel/sandbox"
	"github.com/luminyra/trans/client"
)

// webTransport keeps WebFetch away from internal addresses, as the model
// chooses the URLs. Every request passes it, redirects included.
type webTransport struct {
	guard *client.Guard
	hosts []string // internal hosts that are allowed by name
	// base sends requests as configured.
	base http.RoundTripper
	// guarded sends them over connections whose address the guard checked.
	// It is nil when base is not a transport that keel can dial for.
	guarded *http.Transport
	proxy   func(*http.Request) (*url.URL, error)
}

// newWebTransport returns a transport over base, nil meaning the default
// one, that reaches internal addresses only when allow lists them.
func newWebTransport(base http.RoundTripper, allow []string) (*webTransport, error) {
	hosts, prefixes, err := parseInternal(allow)
	if err != nil {
		return nil, err
	}
	guard, err := client.NewGuard(client.GuardConfig{Allow: prefixes})
	if err != nil {
		return nil, err
	}
	if base == nil {
		base = http.DefaultTransport
	}
	t := &webTransport{guard: guard, hosts: hosts, base: base}
	//lint:ignore SA1019 a transport with one of the deprecated hooks dials by itself, too
	if ht, ok := base.(*http.Transport); ok && (base == http.DefaultTransport || ht.DialContext == nil && ht.DialTLSContext == nil && ht.Dial == nil && ht.DialTLS == nil) {
		t.guarded, t.proxy = guard.Transport(ht), ht.Proxy
	}
	return t, nil
}

// parseInternal splits the entries of [WebOptions].AllowInternal into host
// names and addresses.
func parseInternal(allow []string) (hosts []string, prefixes []netip.Prefix, err error) {
	for _, entry := range allow {
		bad := func(format string, args ...any) error {
			return fmt.Errorf("allowed internal host %q: "+format+". Write a host name, an IP address or a network, such as \"localhost\", \"10.0.0.5\" or \"10.0.0.0/8\", without a scheme or port, each as an entry of its own",
				append([]any{entry}, args...)...)
		}
		e := strings.TrimSpace(entry)
		if p, err := netip.ParsePrefix(e); err == nil {
			if p != p.Masked() {
				return nil, nil, bad("the address goes on after the first %d bits; write %q for the network or %q for the address", p.Bits(), p.Masked(), p.Addr())
			}
			prefixes = append(prefixes, p)
			continue
		}
		addr := e
		if in, ok := strings.CutPrefix(e, "["); ok && strings.HasSuffix(in, "]") && strings.Contains(in, ":") {
			addr = in[:len(in)-1]
		}
		if ip, err := netip.ParseAddr(addr); err == nil {
			ip = ip.WithZone("")
			prefixes = append(prefixes, netip.PrefixFrom(ip, ip.BitLen()))
			continue
		}
		if strings.ContainsAny(e, "/:@") {
			return nil, nil, bad("it is not a network, and neither a scheme, a port nor a path belongs here")
		}
		name, below := strings.CutPrefix(e, "*.")
		name, err := hostname.ASCII(name)
		if err == nil {
			err = hostname.Check(name)
		}
		if err != nil {
			return nil, nil, bad("%w", err)
		}
		if below {
			name = "*." + name
		}
		hosts = append(hosts, name)
	}
	return hosts, prefixes, nil
}

// withHost returns req for the ASCII form of its host. A proxy gets that
// form, whatever the URL says, so it is the one to check.
func withHost(req *http.Request) (*http.Request, error) {
	old := req.URL.Hostname()
	host, err := hostname.ASCII(old)
	if err != nil || host == old {
		return req, err
	}
	out := req.Clone(req.Context())
	if req.Host == req.URL.Host {
		out.Host = ""
	}
	out.URL.Host = host
	if strings.Contains(host, ":") {
		out.URL.Host = "[" + host + "]"
	}
	if port := req.URL.Port(); port != "" {
		out.URL.Host += ":" + port
	}
	return out, nil
}

func (t *webTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req, err := withHost(req)
	if err != nil {
		return nil, err
	}
	host := req.URL.Hostname()
	if sandbox.AllowsDomain(t.hosts, host) {
		return t.base.RoundTrip(req)
	}
	if err := t.guard.CheckURL(req.URL); err != nil {
		return nil, err
	}
	if oddIPv4(host) {
		return nil, fmt.Errorf("%q is not a valid IP address", host)
	}
	if t.guarded != nil {
		if t.proxy == nil {
			return t.guarded.RoundTrip(req)
		}
		via, err := t.proxy(req)
		if err != nil {
			return nil, err
		}
		if via == nil {
			return t.guarded.RoundTrip(req)
		}
	}
	// A proxy, or a transport that dials by itself, makes the connection.
	// All that keel can do is to look the name up as well.
	if err := t.checkHost(req.Context(), host); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(req)
}

// lookupTimeout is how long checkHost waits for an answer. Where only the
// proxy reaches a DNS server, there may never be one.
const lookupTimeout = 2 * time.Second

// checkHost refuses a host name that leads to an internal address. A name
// that cannot be looked up, or not in time, passes: behind a proxy, often
// only the proxy can. The answer is not kept, as a name may lead elsewhere
// at the next request.
func (t *webTransport) checkHost(ctx context.Context, host string) error {
	lookup, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(lookup, "ip", host)
	if err != nil {
		return ctx.Err()
	}
	for _, ip := range ips {
		if err := t.guard.CheckAddr(netip.AddrPortFrom(ip, 80)); err != nil {
			return err
		}
	}
	return nil
}

// oddIPv4 reports whether host is an IPv4 address in one of the forms that
// only some programs read as one, such as 127.1, 0x7f000001 or 2130706433.
// No host name ends in a number.
func oddIPv4(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	last := host[strings.LastIndexByte(host, '.')+1:]
	if hex, ok := strings.CutPrefix(last, "0x"); ok {
		return strings.Trim(hex, "0123456789abcdef") == ""
	}
	return last != "" && strings.Trim(last, "0123456789") == ""
}

// internalError explains a refusal of the guard to the model and, through
// it, to the user.
func internalError(u *url.URL, err error) error {
	if !errors.Is(err, client.ErrBlocked) {
		return err
	}
	for next := err; next != nil; next = errors.Unwrap(next) {
		err = next
	}
	_, reason, _ := strings.Cut(err.Error(), " blocked: ")
	host := hostname.Same(u.Hostname())
	return fmt.Errorf("WebFetch does not connect to internal addresses: %s. If this is intended, the user can allow it: "+
		"add %q to allow_internal under [web] in keel's config.toml, pass --allow-internal %s, or, in a program, set WebOptions.AllowInternal", reason, host, host)
}
