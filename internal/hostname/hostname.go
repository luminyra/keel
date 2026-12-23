// Package hostname gives the many spellings of a host name one form, so
// that what is checked is what a connection is made to.
package hostname

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"unicode/utf8"
)

// ASCII returns the form in which net/http looks up host or passes it to a
// proxy, in lower case: 127.0.0.1 for one in full-width digits, and
// xn--bcher-kva.example for bücher.example. It fails for a host that has
// none.
func ASCII(host string) (string, error) {
	ascii := true
	for i := range len(host) {
		ascii = ascii && host[i] < utf8.RuneSelf
	}
	if ascii {
		return strings.ToLower(host), nil
	}
	// net/http converts names on its own, with tables it does not export.
	// Asking it what it would connect to cannot give another answer than
	// the connection made later.
	var addr string
	t := &http.Transport{DisableKeepAlives: true, DialContext: func(_ context.Context, _, a string) (net.Conn, error) {
		addr = a
		return nil, errors.New("only asking")
	}}
	resp, err := t.RoundTrip(&http.Request{Method: http.MethodGet, Header: http.Header{}, URL: &url.URL{Scheme: "http", Host: host}})
	if err == nil {
		resp.Body.Close()
	}
	name, _, err := net.SplitHostPort(addr)
	if err != nil || !valid(name) {
		return "", fmt.Errorf("%q is not a valid host name", host)
	}
	return strings.ToLower(name), nil
}

func valid(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_') {
			return false
		}
	}
	return s != ""
}

// Same returns the form in which hosts are compared: for an IP address,
// however it is written, the usual one, and for names that of [ASCII]
// without a trailing dot, or host in lower case if there is none.
func Same(host string) string {
	name, err := ASCII(host)
	if err != nil {
		name = strings.ToLower(host)
	}
	name = strings.TrimSuffix(name, ".")
	if ip, ok := IP(name); ok {
		return ip.String()
	}
	return name
}

// IP returns the address that host is, if it is one: in brackets or not,
// without its zone, and as IPv4 when it is an IPv4 address mapped to IPv6.
func IP(host string) (ip netip.Addr, ok bool) {
	if h, ok := strings.CutPrefix(host, "["); ok {
		host = strings.TrimSuffix(h, "]")
	}
	ip, err := netip.ParseAddr(host)
	return ip.WithZone("").Unmap(), err == nil
}

// Check reports what is wrong with a host name that a user wrote, in the
// form that [ASCII] returned.
func Check(name string) error {
	labels := strings.Split(strings.TrimSuffix(name, "."), ".")
	for _, l := range labels {
		switch {
		case l == "" || len(l) > 63 || len(name) > 254:
			return errors.New("a part between dots is empty or too long")
		case !valid(l) || l[0] == '-' || l[len(l)-1] == '-':
			return errors.New("it has characters that host names do not have")
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return errors.New("it looks like an incomplete IP address")
	}
	return nil
}
