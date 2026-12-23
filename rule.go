package keel

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/luminyra/keel/internal/hostname"
)

// fileTools are the tools whose rules have path patterns.
var fileTools = map[string]bool{"Read": true, "Write": true, "Edit": true, "apply_patch": true, "Glob": true, "Grep": true}

// check reports a pattern that is not what its author meant, as it matches
// nothing, and what to write instead. What the patterns of other tools mean
// is not known.
func (r Rule) check() error {
	domain, isDomain := strings.CutPrefix(r.Pattern, "domain:")
	switch {
	case r.Pattern == "":
		return nil
	case r.Tool == "WebFetch" && isDomain:
		return r.checkDomain(domain)
	case r.Tool == "WebFetch" && strings.Trim(r.Pattern, "*") == "":
		return errAllHosts
	case r.Tool == "WebFetch":
		host := r.Pattern
		if u, err := url.Parse(host); err == nil && u.Host != "" {
			host = u.Hostname()
		}
		return fmt.Errorf("its pattern names a host: write %s", r.advice("domain:"+host, "WebFetch(domain:go.dev), with the name of the host"))
	case !fileTools[r.Tool]:
		return nil
	case isDomain:
		return errors.New("domain: is for WebFetch; this tool takes a path pattern")
	}
	p := r.Pattern
	if t := strings.TrimSpace(p); t != p && !strings.HasSuffix(p, `\ `) {
		return fmt.Errorf(`it starts or ends with a space: write %s, or "\ " if the name has the space`, r.advice(t, "it without"))
	}
	if n := len(p) - 1; n > 0 && p[0] == p[n] && strings.ContainsRune("\"'`", rune(p[0])) {
		return fmt.Errorf(`quotes are part of the name: write %s, or \%c if the name has them`, r.advice(p[1:n], "it without"), p[0])
	}
	if p[0] == '!' {
		return fmt.Errorf(`patterns have no exceptions with "!"; an allow rule does not lift a deny or ask rule. Write \! if the name starts with it`)
	}
	if t, ok := strings.CutSuffix(p, ":*"); ok {
		return fmt.Errorf(`":*" is for Bash: write %s for the file or directory`, r.advice(t, "a pattern without it"))
	}
	if parts, ok := alternatives(p); ok {
		return r.oneEach(parts)
	}
	for seg := range strings.SplitSeq(p, "/") {
		if _, err := path.Match(seg, "x"); err != nil {
			return fmt.Errorf(`%q is not a valid pattern: "[" needs a "]" after at least one character, and "\" a character after it. Write \[ or \\ if the name has them`, seg)
		}
	}
	return nil
}

// advice returns the rule to write instead of r, with the pattern p, or
// other if that is no good either, or would cover every call of the tool.
func (r Rule) advice(p, other string) string {
	better := Rule{Tool: r.Tool, Pattern: p}
	if _, more := alternatives(p); p == "" || more && r.Tool != "WebFetch" || better.check() != nil {
		return other
	}
	return better.String()
}

// oneEach reports a pattern with commas or braces, which stands for parts or
// is a name that has these characters.
func (r Rule) oneEach(parts []string) error {
	var each []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p == "" {
			continue // from a comma at the end
		}
		one := r.advice(p, "")
		if one == "" {
			each = nil // the braces are not in pairs, so they may be the name's
			break
		}
		if !slices.Contains(each, one) {
			each = append(each, one)
		}
	}
	name := r.advice(escapeAlternatives(r.Pattern), `"\" before each comma and brace`) + " if the name has these characters"
	switch len(each) {
	case 0:
		return errors.New("commas and braces have no meaning in a pattern: write " + name)
	case 1:
		return fmt.Errorf("commas and braces have no meaning in a pattern: write %s, or %s", each[0], name)
	}
	return fmt.Errorf("a pattern is one path: write a rule for each, %s, or %s", strings.Join(each, ", "), name)
}

var errAllHosts = errors.New("write WebFetch, without a pattern, for all hosts")

func (r Rule) checkDomain(domain string) error {
	if u, err := url.Parse(domain); err == nil && u.Host != "" {
		return fmt.Errorf("a domain has no scheme or path: write %s", r.advice("domain:"+u.Hostname(), "WebFetch(domain:go.dev), with the name of the host"))
	}
	if domain == "*" {
		return errAllHosts
	}
	if _, ok := hostname.IP(domain); ok {
		return nil
	}
	name, err := hostname.ASCII(strings.TrimPrefix(domain, "*."))
	if err == nil {
		err = hostname.Check(name)
	}
	if err != nil {
		return fmt.Errorf("domain: needs one host name such as go.dev or *.go.dev, or an IP address: %w", err)
	}
	return nil
}

// escapeAlternatives puts a "\\" before the commas and braces of a pattern
// that have none, so that they stand for themselves.
func escapeAlternatives(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '{', '}', ',':
			b.WriteByte('\\')
		case '\\':
			if i+1 < len(p) {
				b.WriteByte(p[i])
				i++
			}
		}
		b.WriteByte(p[i])
	}
	return b.String()
}

// alternatives splits a pattern with commas or braces, which patterns do
// not have, into what its author meant. ok is false when it has neither.
func alternatives(p string) (parts []string, ok bool) {
	depth, open, start := 0, -1, 0
	var commas []int
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '\\':
			i++
		case '{':
			if ok = true; depth == 0 && open < 0 {
				open = i
			}
			depth++
		case '}':
			if ok = true; depth > 0 {
				depth--
			}
			if depth == 0 && open >= 0 && start >= 0 {
				for from, c := open+1, 0; c <= len(commas); c++ {
					to := i
					if c < len(commas) {
						to = commas[c]
					}
					rest, _ := alternatives(p[:open] + p[from:to] + p[i+1:])
					parts, from = append(parts, rest...), to+1
				}
				return parts, true
			}
		case ',':
			if ok = true; depth == 1 {
				commas = append(commas, i)
			}
			if depth == 0 {
				parts, start = append(parts, p[start:i]), i+1
			}
		}
	}
	return append(parts, p[start:]), ok
}
