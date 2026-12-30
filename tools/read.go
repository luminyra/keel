package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/internal/lines"
	"github.com/luminyra/loom"
)

// Read limits.
const (
	defaultReadLines = 2000
	maxImageBytes    = 5 << 20
)

var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp",
}

var binaryExts = map[string]bool{
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".o": true, ".a": true,
	".zip": true, ".gz": true, ".tgz": true, ".bz2": true, ".xz": true, ".zst": true, ".7z": true, ".rar": true, ".tar": true,
	".class": true, ".jar": true, ".wasm": true, ".pyc": true, ".bin": true,
	".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
	".mp3": true, ".mp4": true, ".mov": true, ".avi": true, ".wav": true, ".flac": true, ".ogg": true,
	".ico": true, ".bmp": true, ".tiff": true, ".psd": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true,
	".sqlite": true, ".db": true,
}

const readDescription = `Reads a file from the local file system.

- file_path may be absolute or relative to the working directory.
- By default it reads up to 2000 lines from the start. For long files, pass offset (the 1-based line to start at) and limit (the number of lines).
- Lines longer than 2000 characters are cut. The output is numbered like cat -n: line number, a tab, then the line. The numbers and the tab are not part of the file.
- It reads PNG, JPEG, GIF and WebP images and shows them to you.
- It cannot read directories; use Glob or a shell command for that.
- Read a file before editing or overwriting it with Edit or Write.`

type readArgs struct {
	FilePath string `json:"file_path"`
	Offset   int    `json:"offset,omitzero"`
	Limit    int    `json:"limit,omitzero"`
}

func (a readArgs) Validate() error {
	switch {
	case a.FilePath == "":
		return errors.New("file_path is required")
	case a.Offset < 0:
		return errors.New("offset must not be negative")
	case a.Limit < 0:
		return errors.New("limit must not be negative")
	}
	return nil
}

// ReadDetails is the Details of a Read result.
type ReadDetails struct {
	Path string `json:"path"`
	// Start and End are the 1-based lines shown; Total is the line count.
	Start int `json:"start,omitzero"`
	End   int `json:"end,omitzero"`
	Total int `json:"total"`
	// Image is the media type of an image file.
	Image string `json:"image,omitzero"`
}

type readTool struct{ o Options }

// Read returns the Read tool, which returns a file's lines with line
// numbers, or an image.
func Read(o Options) keel.Tool { return &readTool{o} }

func (t *readTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name:        "Read",
		Description: readDescription,
		Schema: []byte(`{"type":"object","properties":{` +
			`"file_path":{"type":"string","description":"The path of the file to read"},` +
			`"offset":{"type":"integer","minimum":1,"description":"The line number to start reading from"},` +
			`"limit":{"type":"integer","minimum":1,"description":"The number of lines to read"}},` +
			`"required":["file_path"],"additionalProperties":false}`),
		ReadOnly:   true,
		Idempotent: true,
	}
}

func (t *readTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a readArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	return scopeOf(t.o, call, a.FilePath)
}

func (t *readTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a readArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	p, err := t.o.resolve(call, a.FilePath)
	if err != nil {
		return keel.Result{}, err
	}
	info, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return keel.Result{}, fmt.Errorf("file does not exist: %s", p)
	}
	if err != nil {
		return keel.Result{}, err
	}
	if info.IsDir() {
		return keel.Result{}, fmt.Errorf("%s is a directory; use Glob or list it with a shell command", p)
	}
	if !info.Mode().IsRegular() {
		// A FIFO or device could block forever or never end.
		return keel.Result{}, fmt.Errorf("%s is not a regular file (%s)", p, info.Mode().Type())
	}
	f, info, err := open(call, p)
	if err != nil {
		return keel.Result{}, err
	}
	defer f.Close()
	if !info.Mode().IsRegular() {
		return keel.Result{}, fmt.Errorf("%s is not a regular file (%s)", p, info.Mode().Type())
	}
	ext := strings.ToLower(filepath.Ext(p))
	if mime, ok := imageTypes[ext]; ok {
		return t.image(call, p, f, info, mime)
	}
	if binaryExts[ext] {
		return keel.Result{}, fmt.Errorf("%s is a binary file (%s) and cannot be read as text", p, ext)
	}
	r := bufio.NewReaderSize(f, 64<<10)
	if head, _ := r.Peek(8000); bytes.IndexByte(head, 0) >= 0 {
		return keel.Result{}, fmt.Errorf("%s looks like a binary file and cannot be read as text", p)
	}
	start := max(a.Offset, 1)
	limit := a.Limit
	if limit == 0 {
		limit = defaultReadLines
	}
	var out strings.Builder
	total, shown, end := 0, 0, 0
	full := true
	for {
		if ctx.Err() != nil {
			return keel.Result{}, ctx.Err()
		}
		line, err := readLine(ctx, r, maxLineBytes+len("\uFEFF")+1)
		if err == io.EOF {
			break
		}
		if err != nil {
			return keel.Result{}, err
		}
		total++
		if total < start || shown >= limit {
			continue
		}
		if total == 1 {
			line = strings.TrimPrefix(line, "\uFEFF")
		}
		entry := fmt.Sprintf("%6d\t%s\n", total, lines.Cut(line, maxLineBytes))
		if out.Len()+len(entry) > maxOutputBytes && shown > 0 {
			shown = limit // stop showing, keep counting
			continue
		}
		out.WriteString(entry)
		shown++
		end = total
		if len(line) > maxLineBytes {
			full = false
		}
	}
	details := ReadDetails{Path: p, Total: total}
	switch {
	case total == 0:
		remember(call, p, info, true)
		return keel.Result{Content: []loom.Part{loom.Text("(The file is empty.)")}, Details: details}, nil
	case start > total:
		return keel.Result{}, fmt.Errorf("the file has %d lines; offset %d is past the end", total, start)
	}
	details.Start, details.End = start, end
	if start > 1 || end < total {
		full = false
	}
	if end < total {
		fmt.Fprintf(&out, "\n[Showing lines %d-%d of %d. Use offset=%d to continue.]\n", start, end, total, end+1)
	}
	remember(call, p, info, full)
	return keel.Result{Content: []loom.Part{loom.Text(out.String())}, Details: details}, nil
}

// readLine returns the next line without its end, cut to at most keep bytes. A
// longer line is read to its end but not held. It returns io.EOF after the
// last line.
func readLine(ctx context.Context, r *bufio.Reader, keep int) (string, error) {
	var head []byte
	size, returned := 0, false // of the line so far, and whether it ends in \r
	for {
		part, err := r.ReadSlice('\n')
		if len(part) > 0 {
			ended := err == nil
			if ended {
				part = part[:len(part)-1]
			}
			head = append(head, part[:min(len(part), max(keep-len(head), 0))]...)
			size += len(part)
			if len(part) > 0 {
				returned = part[len(part)-1] == '\r'
			}
			if ended {
				break
			}
		} else if err == io.EOF && size == 0 {
			return "", io.EOF
		}
		if err == io.EOF {
			break // the last line has no end
		}
		if err != bufio.ErrBufferFull {
			return "", err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	if returned {
		size--
	}
	return string(head[:min(len(head), size)]), nil
}

func (t *readTool) image(call *keel.Call, p string, f *os.File, info os.FileInfo, mime string) (keel.Result, error) {
	if info.Size() > maxImageBytes {
		return keel.Result{}, fmt.Errorf("the image %s is %d bytes, more than the %d bytes Read returns", p, info.Size(), maxImageBytes)
	}
	data, err := readUpTo(f, info, maxImageBytes)
	if err != nil {
		return keel.Result{}, err
	}
	remember(call, p, info, true)
	return keel.Result{
		Content: []loom.Part{
			loom.Text(fmt.Sprintf("Image %s (%s, %d bytes):", p, mime, len(data))),
			{Kind: loom.PartImage, Media: &loom.Media{MIMEType: mime, Data: base64.StdEncoding.EncodeToString(data), Filename: filepath.Base(p)}},
		},
		Details: ReadDetails{Path: p, Image: mime},
	}, nil
}
