package tools

import (
	"bytes"
	"context"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// webSkip are elements whose content is left out.
var webSkip = map[string]bool{
	"script": true, "style": true, "noscript": true, "nav": true, "svg": true,
	"template": true, "head": true, "iframe": true, "canvas": true, "form": true,
	"button": true, "select": true,
}

// webRaw are elements whose content is raw text up to their end tag.
var webRaw = map[string]bool{"script": true, "style": true, "textarea": true, "title": true}

// webBlock are elements that start on a line of their own.
var webBlock = map[string]bool{
	"p": true, "div": true, "section": true, "article": true, "header": true, "footer": true,
	"main": true, "aside": true, "blockquote": true, "figure": true, "figcaption": true,
	"table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true, "dl": true, "dt": true, "dd": true,
	"ul": true, "ol": true, "details": true, "summary": true, "address": true, "hgroup": true,
}

// webVoid are elements without an end tag.
var webVoid = map[string]bool{
	"br": true, "hr": true, "img": true, "input": true, "meta": true, "link": true,
	"area": true, "base": true, "col": true, "embed": true, "source": true, "track": true, "wbr": true,
}

// webTag is a parsed start or end tag.
type webTag struct {
	name  string
	end   bool
	self  bool
	attrs map[string]string
}

var webAttr = regexp.MustCompile(`([^\s"'>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+)))?`)

func webParseTag(s string) webTag {
	t := webTag{attrs: map[string]string{}}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "/") {
		t.end, s = true, s[1:]
	}
	if before, ok := strings.CutSuffix(s, "/"); ok {
		t.self, s = true, before
	}
	i := strings.IndexAny(s, " \t\r\n/")
	if i < 0 {
		i = len(s)
	}
	t.name = strings.ToLower(s[:i])
	for _, m := range webAttr.FindAllStringSubmatch(s[i:], -1) {
		t.attrs[strings.ToLower(m[1])] = html.UnescapeString(m[2] + m[3] + m[4])
	}
	return t
}

// webList is an open ul or ol.
type webList struct {
	ordered bool
	n       int
}

// webRenderer turns HTML into Markdown-like text.
type webRenderer struct {
	b      []byte
	base   *url.URL
	skip   []string // open skipped elements
	pre    int
	lists  []webList
	link   *webLink // the open link
	space  bool     // a space is due before the next text
	cells  int      // cells written in the current table row
	quotes []int    // offsets in b where open blockquotes start
	deeper int      // open blockquotes beyond webMaxDepth
	grown  int      // what resolving links added to them, in bytes
}

// webMaxDepth is how many levels of lists and quotes show, as each adds to
// all lines in it.
const webMaxDepth = 16

// webMaxGrowth is how many bytes resolving links may add to a document. Its
// links after that stay as written.
const webMaxGrowth = 32 << 20

type webLink struct {
	href  string
	start int // offset of the link text in b
}

// webHTMLToText converts an HTML document to readable text: headings as
// #, links as [text](url) resolved against base, lists as - and 1.,
// preformatted text in fences. Scripts, styles, navigation and forms are
// left out. The time it takes grows with the size of the document alone.
func webHTMLToText(ctx context.Context, doc string, base *url.URL) (string, error) {
	r := &webRenderer{base: base}
	for i, n := 0, 0; i < len(doc); n++ {
		if n%1024 == 0 && ctx.Err() != nil {
			return "", ctx.Err()
		}
		lt := strings.IndexByte(doc[i:], '<')
		if lt < 0 {
			r.text(doc[i:])
			break
		}
		r.text(doc[i : i+lt])
		i += lt
		switch {
		case strings.HasPrefix(doc[i:], "<!--"):
			end := strings.Index(doc[i+4:], "-->")
			if end < 0 {
				i = len(doc)
			} else {
				i += 4 + end + 3
			}
			continue
		case strings.HasPrefix(doc[i:], "<!"), strings.HasPrefix(doc[i:], "<?"):
			end := strings.IndexByte(doc[i:], '>')
			if end < 0 {
				i = len(doc)
			} else {
				i += end + 1
			}
			continue
		}
		if i+1 >= len(doc) || !(webLetter(doc[i+1]) || doc[i+1] == '/' && i+2 < len(doc) && webLetter(doc[i+2])) {
			r.text("<")
			i++
			continue
		}
		end := webTagEnd(doc, i+1)
		if end < 0 {
			r.text(doc[i:])
			break
		}
		t := webParseTag(doc[i+1 : end])
		i = end + 1
		if !t.end && webRaw[t.name] {
			// Raw text runs to the matching end tag.
			close := webEndTag(doc[i:], t.name)
			raw := doc[i:]
			if close >= 0 {
				raw = doc[i : i+close]
				i += close
			} else {
				i = len(doc)
			}
			if t.name == "textarea" {
				r.text(raw)
			}
			// The end tag that follows closes nothing.
			continue
		}
		r.tag(t)
	}
	return webTidy(string(r.b)), nil
}

// webEndTag returns the index of the first end tag of name in s, or -1.
func webEndTag(s, name string) int {
	for i := 0; ; i += 2 {
		n := strings.Index(s[i:], "</")
		if n < 0 {
			return -1
		}
		i += n
		if rest := s[i+2:]; len(rest) >= len(name) && strings.EqualFold(rest[:len(name)], name) {
			return i
		}
	}
}

func (r *webRenderer) write(s string) { r.b = append(r.b, s...) }

func webLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// webTagEnd returns the index of the '>' that ends a tag starting at from,
// skipping quoted attribute values.
func webTagEnd(s string, from int) int {
	var quote byte
	for i := from; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i
		}
	}
	return -1
}

func (r *webRenderer) text(s string) {
	if len(r.skip) > 0 || s == "" {
		return
	}
	s = html.UnescapeString(s)
	if r.pre > 0 {
		if bytes.HasSuffix(r.b, []byte("```\n")) {
			// A newline right after <pre> is not content.
			s = strings.TrimPrefix(s, "\n")
		}
		r.write(s)
		return
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		if s != "" {
			r.space = true
		}
		return
	}
	if s[0] == ' ' || s[0] == '\n' || s[0] == '\t' || s[0] == '\r' {
		r.space = true
	}
	for i, f := range fields {
		if i > 0 || r.space {
			r.sep()
		}
		r.write(f)
		r.space = false
	}
	last := s[len(s)-1]
	r.space = last == ' ' || last == '\n' || last == '\t' || last == '\r'
}

// sep writes a space unless the output is at the start of a line.
func (r *webRenderer) sep() {
	if n := len(r.b); n > 0 && r.b[n-1] != '\n' && r.b[n-1] != ' ' {
		r.write(" ")
	}
}

// line ends the current line, if any; blank also leaves an empty line.
func (r *webRenderer) line(blank bool) {
	r.b = bytes.TrimRight(r.b, " ")
	if len(r.b) > 0 && r.b[len(r.b)-1] != '\n' {
		r.write("\n")
	}
	if blank && len(r.b) > 0 && !bytes.HasSuffix(r.b, []byte("\n\n")) {
		r.write("\n")
	}
	r.space = false
}

func (r *webRenderer) tag(t webTag) {
	if n := len(r.skip); n > 0 {
		switch {
		case t.end && t.name == r.skip[n-1]:
			r.skip = r.skip[:n-1]
		case !t.end && t.name == r.skip[n-1] && !t.self:
			r.skip = append(r.skip, t.name)
		}
		return
	}
	if webSkip[t.name] {
		if !t.end && !t.self && !webVoid[t.name] {
			r.skip = append(r.skip, t.name)
		}
		return
	}
	switch t.name {
	case "h1", "h2", "h3", "h4", "h5", "h6":
		r.line(true)
		if !t.end {
			level, _ := strconv.Atoi(t.name[1:])
			r.write(strings.Repeat("#", level) + " ")
		}
	case "br":
		r.line(false)
	case "hr":
		r.line(true)
		r.write("---")
		r.line(true)
	case "pre":
		r.line(!t.end)
		if t.end {
			if r.pre > 0 {
				r.pre--
			}
			r.write("```")
			r.line(true)
		} else {
			r.pre++
			r.write("```\n")
		}
	case "code", "kbd", "samp":
		if r.pre == 0 {
			if !t.end && r.space {
				r.sep()
				r.space = false
			}
			r.write("`")
			if t.end {
				r.space = false
			}
		}
	case "ul", "ol":
		r.line(true)
		if t.end {
			if n := len(r.lists); n > 0 {
				r.lists = r.lists[:n-1]
			}
		} else {
			r.lists = append(r.lists, webList{ordered: t.name == "ol"})
		}
	case "li":
		r.line(false)
		if !t.end {
			depth := min(max(len(r.lists), 1), webMaxDepth)
			r.write(strings.Repeat("  ", depth-1))
			if n := len(r.lists); n > 0 && r.lists[n-1].ordered {
				r.lists[n-1].n++
				r.write(strconv.Itoa(r.lists[n-1].n) + ". ")
			} else {
				r.write("- ")
			}
		}
	case "blockquote":
		r.line(true)
		if !t.end {
			if len(r.quotes) == webMaxDepth {
				r.deeper++
				return
			}
			r.quotes = append(r.quotes, len(r.b))
			return
		}
		if r.deeper > 0 {
			r.deeper--
			return
		}
		if n := len(r.quotes); n > 0 {
			start := r.quotes[n-1]
			r.quotes = r.quotes[:n-1]
			lines := strings.Split(strings.TrimSpace(string(r.b[start:])), "\n")
			for i, l := range lines {
				lines[i] = strings.TrimRight("> "+l, " ")
			}
			r.b = r.b[:start]
			r.write(strings.Join(lines, "\n"))
			r.line(true)
		}
	case "tr":
		r.line(false)
		r.cells = 0
	case "td", "th":
		if !t.end {
			if r.cells > 0 {
				r.write(" | ")
			}
			r.cells++
			r.space = false
		}
	case "a":
		// Links do not nest: a start tag ends the one before.
		if l := r.link; l != nil {
			r.link = nil
			// A line that ended may have dropped spaces before the start.
			l.start = min(l.start, len(r.b))
			text := string(bytes.TrimSpace(r.b[l.start:]))
			if l.href != "" && text != "" && text != l.href {
				r.b = r.b[:l.start]
				r.write("[" + text + "](" + l.href + ")")
			}
		}
		if !t.end {
			if r.space {
				r.sep()
				r.space = false
			}
			r.link = &webLink{href: r.href(t.attrs["href"]), start: len(r.b)}
		}
	case "img":
		if alt := strings.TrimSpace(t.attrs["alt"]); alt != "" {
			if r.space {
				r.sep()
			}
			r.write("[image: " + alt + "]")
		}
	default:
		if webBlock[t.name] {
			r.line(true)
		}
	}
}

// href resolves a link, dropping fragments and script links.
func (r *webRenderer) href(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(strings.ToLower(raw), "javascript:") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if r.base == nil || r.grown > webMaxGrowth {
		return u.String()
	}
	s := r.base.ResolveReference(u).String()
	r.grown += max(len(s)-len(raw), 0)
	return s
}

var webBlankLines = regexp.MustCompile(`\n(?:[ \t]*\n){2,}`)

// webTidy trims trailing spaces and collapses runs of blank lines.
func webTidy(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	s = strings.Join(lines, "\n")
	s = webBlankLines.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}
