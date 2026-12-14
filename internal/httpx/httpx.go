package httpx

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

type Header struct {
	Name  string
	Value string
}

type Headers []Header

func (h Headers) Get(name string) (string, bool) {
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			return f.Value, true
		}
	}
	return "", false
}

func (h Headers) GetAll(name string) []string {
	var out []string
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			out = append(out, f.Value)
		}
	}
	return out
}

func (h Headers) Has(name string) bool {
	_, ok := h.Get(name)
	return ok
}

func (h *Headers) Set(name, value string) {
	replaced := false
	kept := (*h)[:0]
	for _, f := range *h {
		if strings.EqualFold(f.Name, name) {
			if !replaced {
				kept = append(kept, Header{Name: f.Name, Value: value})
				replaced = true
			}
			continue
		}
		kept = append(kept, f)
	}
	*h = kept
	if !replaced {
		*h = append(*h, Header{Name: name, Value: value})
	}
}

func (h *Headers) Add(name, value string) {
	*h = append(*h, Header{Name: name, Value: value})
}

func (h *Headers) Remove(name string) {
	kept := (*h)[:0]
	for _, f := range *h {
		if !strings.EqualFold(f.Name, name) {
			kept = append(kept, f)
		}
	}
	*h = kept
}

func (h Headers) Clone() Headers {
	return append(Headers(nil), h...)
}

func (h Headers) ContentType() string {
	v, _ := h.Get("Content-Type")
	return v
}

func (h Headers) ContentEncoding() string {
	v, _ := h.Get("Content-Encoding")
	return strings.ToLower(strings.TrimSpace(v))
}

func (h Headers) ContentLength() int64 {
	v, ok := h.Get("Content-Length")
	if !ok {
		return -1
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

func (h Headers) IsChunked() bool {
	v, ok := h.Get("Transfer-Encoding")
	if !ok {
		return false
	}
	for _, part := range strings.Split(v, ",") {
		if strings.EqualFold(strings.TrimSpace(part), "chunked") {
			return true
		}
	}
	return false
}

type Request struct {
	Method  string
	Version string
	Target  string
	Scheme  string
	Host    string
	Port    int
	Headers Headers
	Body    []byte
	RawHead []byte
}

func (r *Request) Path() string {
	if strings.HasPrefix(r.Target, "/") {
		return r.Target
	}
	if u, err := url.Parse(r.Target); err == nil && u.Host != "" {
		p := u.EscapedPath()
		if p == "" {
			p = "/"
		}
		if u.RawQuery != "" {
			p += "?" + u.RawQuery
		}
		return p
	}
	return r.Target
}

func (r *Request) ContentLength() int64 { return r.Headers.ContentLength() }
func (r *Request) IsChunked() bool      { return r.Headers.IsChunked() }

func (r *Request) DecodeBody() []byte {
	return DecodeContentEncoding(r.Body, r.Headers.ContentEncoding())
}

func (r *Request) Text() string { return string(r.DecodeBody()) }

func (r *Request) SetText(s string) {
	r.Body = []byte(s)
	r.Headers.Set("Content-Length", strconv.Itoa(len(r.Body)))
	r.Headers.Remove("Transfer-Encoding")
}

type Response struct {
	Version    string
	StatusCode int
	Reason     string
	Headers    Headers
	Body       []byte
	RawHead    []byte
}

func (r *Response) ContentLength() int64 { return r.Headers.ContentLength() }
func (r *Response) IsChunked() bool      { return r.Headers.IsChunked() }
func (r *Response) ContentType() string  { return r.Headers.ContentType() }

func (r *Response) DecodeBody() []byte {
	return DecodeContentEncoding(r.Body, r.Headers.ContentEncoding())
}

func (r *Response) Text() string { return string(r.DecodeBody()) }

func (r *Response) SetText(s string) {
	r.Body = []byte(s)
	r.Headers.Set("Content-Length", strconv.Itoa(len(r.Body)))
	r.Headers.Remove("Transfer-Encoding")
	r.Headers.Remove("Content-Encoding")
}

var (
	ErrHeaderTooLarge = errors.New("header section exceeds 1 MiB")
	ErrBadStartLine   = errors.New("malformed start line")
)

func ReadHead(br *bufio.Reader, max int) ([]byte, error) {
	var buf []byte
	for {
		line, err := br.ReadBytes('\n')
		buf = append(buf, line...)
		if len(buf) > max {
			return nil, ErrHeaderTooLarge
		}
		if err != nil {
			if len(buf) == 0 {
				return nil, err
			}
			return nil, fmt.Errorf("truncated head: %w", err)
		}
		if isBlankLine(line) {
			return buf, nil
		}
	}
}

func isBlankLine(line []byte) bool {
	return len(line) == 1 && line[0] == '\n' || len(line) == 2 && line[0] == '\r' && line[1] == '\n'
}

func ParseHead(head []byte) (first string, headers Headers, err error) {
	lines := SplitLines(head)
	if len(lines) == 0 {
		return "", nil, errors.New("empty head")
	}
	first = ASCIIReplace(string(bytes.TrimRight(lines[0], "\r")))
	for _, raw := range lines[1:] {
		if len(raw) == 0 {
			continue
		}
		line := strings.TrimRight(string(raw), "\r")
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		name := ASCIIReplace(strings.TrimRight(line[:colon], " \t"))
		value := strings.Trim(line[colon+1:], " \t")
		headers = append(headers, Header{Name: name, Value: value})
	}
	return first, headers, nil
}

func SplitLines(head []byte) [][]byte {
	head = bytes.TrimSuffix(head, []byte("\n"))
	head = bytes.TrimSuffix(head, []byte("\r"))
	if len(head) == 0 {
		return nil
	}
	return bytes.Split(head, []byte("\n"))
}

func ASCIIReplace(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r >= 0x80 }) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x80 {
			b.WriteRune(r)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

func ParseRequestHead(head []byte) (*Request, error) {
	first, headers, err := ParseHead(head)
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(first, " ", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf("%w: %q", ErrBadStartLine, first)
	}
	req := &Request{Method: parts[0], Target: parts[1], Version: parts[2], Headers: headers, RawHead: append([]byte(nil), head...)}
	if req.Method != "CONNECT" && strings.HasPrefix(req.Target, "/") {
		if host, ok := headers.Get("Host"); ok {
			req.Host, req.Port = SplitHostPort(host, 80)
		}
	} else if u, err := url.Parse(req.Target); err == nil && u.Host != "" {
		req.Scheme = u.Scheme
		req.Host, req.Port = SplitHostPort(u.Host, 80)
	}
	return req, nil
}

func ParseResponseHead(head []byte) (*Response, error) {
	first, headers, err := ParseHead(head)
	if err != nil {
		return nil, err
	}
	resp := &Response{Headers: headers, RawHead: append([]byte(nil), head...)}
	parts := strings.SplitN(first, " ", 3)
	if len(parts) >= 1 {
		resp.Version = parts[0]
	}
	if len(parts) >= 2 {
		code, cerr := strconv.Atoi(parts[1])
		if cerr != nil {
			return nil, fmt.Errorf("%w: %q", ErrBadStartLine, first)
		}
		resp.StatusCode = code
	}
	if len(parts) == 3 {
		resp.Reason = parts[2]
	}
	return resp, nil
}

func SplitHostPort(hostport string, defaultPort int) (string, int) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		if pn, err := strconv.Atoi(p); err == nil {
			return h, pn
		}
	}
	return strings.Trim(hostport, "[]"), defaultPort
}

func JoinHostPort(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func ReadBody(br *bufio.Reader, headers Headers, allowEOF bool) ([]byte, error) {
	if headers.IsChunked() {
		return readChunked(br)
	}
	if n := headers.ContentLength(); n >= 0 {
		body := make([]byte, n)
		if _, err := io.ReadFull(br, body); err != nil {
			return body, err
		}
		return body, nil
	}
	if allowEOF {
		return io.ReadAll(br)
	}
	return nil, nil
}

type ChunkFraming struct {
	Line      func() (string, error)
	ParseSize func(text string) (int64, bool)
	Data      func(n int64) ([]byte, error)
	AfterData func() error
}

type ChunkSizeError struct {
	Line     string
	Negative bool
}

func (e *ChunkSizeError) Error() string { return fmt.Sprintf("bad chunk size %q", e.Line) }

func ReadChunks(f ChunkFraming) ([]byte, error) {
	var body []byte
	for {
		line, err := f.Line()
		if err != nil {
			return body, err
		}
		before, _, _ := strings.Cut(line, ";")
		size, ok := f.ParseSize(strings.TrimSpace(before))
		if !ok || size < 0 {
			return body, &ChunkSizeError{Line: line, Negative: size < 0}
		}
		if size == 0 {
			for {
				if line, err = f.Line(); err != nil {
					return body, err
				}
				if line == "\n" || line == "\r\n" {
					return body, nil
				}
			}
		}
		chunk, err := f.Data(size)
		if err != nil {
			return body, err
		}
		body = append(body, chunk...)
		if err := f.AfterData(); err != nil {
			return body, err
		}
	}
}

func readChunked(br *bufio.Reader) ([]byte, error) {
	one := make([]byte, 1)
	return ReadChunks(ChunkFraming{
		Line:      func() (string, error) { return br.ReadString('\n') },
		ParseSize: func(text string) (int64, bool) { n, err := strconv.ParseInt(text, 16, 64); return n, err == nil },
		Data: func(n int64) ([]byte, error) {
			chunk := make([]byte, n)
			_, err := io.ReadFull(br, chunk)
			return chunk, err
		},
		AfterData: func() error {
			if _, err := io.ReadFull(br, one); err != nil {
				return err
			}
			if one[0] == '\r' {
				_, err := io.ReadFull(br, one)
				return err
			}
			return nil
		},
	})
}

func FormatRequestHead(method, target, version string, headers Headers, body []byte) []byte {
	var b bytes.Buffer
	b.WriteString(ASCIIReplace(method))
	b.WriteByte(' ')
	b.WriteString(ASCIIReplace(target))
	b.WriteByte(' ')
	b.WriteString(ASCIIReplace(version))
	b.WriteString("\r\n")
	writeHeaders(&b, headers)
	if len(body) > 0 {
		b.Write(body)
	}
	return b.Bytes()
}

func FormatResponseHead(version string, code int, reason string, headers Headers) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %d %s\r\n", ASCIIReplace(version), code, ASCIIReplace(reason))
	writeHeaders(&b, headers)
	return b.Bytes()
}

func writeHeaders(b *bytes.Buffer, headers Headers) {
	for _, f := range headers {
		b.WriteString(ASCIIReplace(f.Name))
		b.WriteString(": ")
		b.WriteString(ASCIIReplace(f.Value))
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n")
}

func DecodeContentEncoding(data []byte, encoding string) []byte {
	encoding = strings.ToLower(strings.TrimSpace(encoding))
	if encoding == "" || len(data) == 0 {
		return data
	}
	switch encoding {
	case "gzip", "x-gzip":
		if r, err := gzip.NewReader(bytes.NewReader(data)); err == nil {
			if out, err := io.ReadAll(r); err == nil {
				return out
			}
		}
	case "deflate":
		if r, err := zlib.NewReader(bytes.NewReader(data)); err == nil {
			if out, err := io.ReadAll(r); err == nil {
				return out
			}
		}
		if out, err := io.ReadAll(flate.NewReader(bytes.NewReader(data))); err == nil {
			return out
		}
	case "br":
		if out, err := io.ReadAll(brotli.NewReader(bytes.NewReader(data))); err == nil {
			return out
		}
	case "zstd":
		if r, err := zstd.NewReader(bytes.NewReader(data)); err == nil {
			out, err := io.ReadAll(r.IOReadCloser())
			r.Close()
			if err == nil {
				return out
			}
		}
	}
	return data
}
