package request

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/net/http2/hpack"
)

func mustParse(t *testing.T, data, lt []byte) *ParsedRequest {
	t.Helper()
	pr, err := parseRequest(data, lt)
	if err != nil {
		t.Fatalf("parse %q: %v", data, err)
	}
	return pr
}

func headers(pr *ParsedRequest) []string {
	var out []string
	for _, h := range pr.Headers {
		out = append(out, h.Name+"="+h.Value)
	}
	return out
}

func TestParseRequestSplitsHeadAndBody(t *testing.T) {
	pr := mustParse(t, []byte("POST /a?x=1 HTTP/1.1\r\nHost: example.org\r\nX-Empty:\r\nX-Space:  two leading\r\nX-Trail: kept \r\nHost: second\r\nContent-Length: 3\r\n\r\nabc"), crlf)
	if pr.Method != "POST" || pr.Path != "/a?x=1" || pr.Version != "HTTP/1.1" {
		t.Errorf("request line %q %q %q", pr.Method, pr.Path, pr.Version)
	}
	want := []string{"Host=example.org", "X-Empty=", "X-Space= two leading", "X-Trail=kept ", "Host=second", "Content-Length=3"}
	if strings.Join(headers(pr), "|") != strings.Join(want, "|") {
		t.Errorf("headers %v, want %v", headers(pr), want)
	}
	if pr.HostFromHeader != "example.org" || !pr.HasContentLength || pr.HasTransferEncoding || string(pr.Body) != "abc" {
		t.Errorf("host %q cl %v te %v body %q", pr.HostFromHeader, pr.HasContentLength, pr.HasTransferEncoding, pr.Body)
	}
}

func TestParseRequestWithoutBlockTerminator(t *testing.T) {
	pr := mustParse(t, []byte("GET / HTTP/1.1\r\nHost: a"), crlf)
	if len(pr.Body) != 0 || len(pr.Headers) != 1 {
		t.Errorf("body %q headers %v", pr.Body, headers(pr))
	}
	pr = mustParse(t, []byte("GET / HTTP/1.1"), crlf)
	if len(pr.Headers) != 0 {
		t.Errorf("headers %v", headers(pr))
	}
}

func TestParseRequestReplacesNonASCIIBytes(t *testing.T) {
	pr := mustParse(t, []byte("GET /\xff\xfe HTTP/1.1\r\nX-Bin: a\x80b\r\nno-colon-line\r\n\r\n"), crlf)
	if pr.Path != "/\ufffd\ufffd" || len(pr.Headers) != 1 || pr.Headers[0].Value != "a\ufffdb" {
		t.Errorf("path %q headers %v", pr.Path, headers(pr))
	}
}

// See ADR-0021.
func TestParseRequestCustomLineTerminator(t *testing.T) {
	pr := mustParse(t, []byte("GET /foo\r\nX-Evil:yes HTTP/2\x00Host: 127.0.0.1:1\x00\x00"), []byte{0})
	if pr.Path != "/foo\r\nX-Evil:yes" || pr.HostFromHeader != "127.0.0.1:1" || pr.Version != "HTTP/2" || len(pr.Body) != 0 {
		t.Errorf("%q %q %q body %q", pr.Method, pr.Path, pr.Version, pr.Body)
	}
	pr = mustParse(t, []byte("GET / HTTP/2\nHost: a\n\nbody"), []byte("\n"))
	if string(pr.Body) != "body" || len(pr.Headers) != 1 {
		t.Errorf("lf terminator: headers %v body %q", headers(pr), pr.Body)
	}
}

func TestParseRequestErrors(t *testing.T) {
	for data, want := range map[string]string{
		"":                   "Empty request — no request line",
		"\r\nGET / HTTP/1.1": "Empty request — no request line",
		"GET /":              "Invalid request line: 'GET /'",
	} {
		_, err := parseRequest([]byte(data), crlf)
		wantErr(t, err, want)
	}
	_, err := parseRequest([]byte("GET /\xff"), crlf)
	wantErr(t, err, "Invalid request line: 'GET /\ufffd'")
}

func TestFixContentLengthBytes(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"replaces", "POST / HTTP/1.1\r\nContent-Length: 999\r\nX: y\r\n\r\n12345", "POST / HTTP/1.1\r\nContent-Length: 5\r\nX: y\r\n\r\n12345"},
		{"case-insensitive", "POST / HTTP/1.1\r\ncontent-length: 1\r\n\r\nab", "POST / HTTP/1.1\r\ncontent-length: 2\r\n\r\nab"},
		{"keeps-spacing", "POST / HTTP/1.1\r\nContent-Length:   1\r\n\r\nab", "POST / HTTP/1.1\r\nContent-Length:   2\r\n\r\nab"},
		{"all-occurrences", "POST / HTTP/1.1\r\nContent-Length: 1\r\nContent-Length: 2\r\n\r\nab", "POST / HTTP/1.1\r\nContent-Length: 2\r\nContent-Length: 2\r\n\r\nab"},
		{"adds-when-missing", "POST / HTTP/1.1\r\nX: y\r\n\r\nabc", "POST / HTTP/1.1\r\nX: y\r\nContent-Length: 3\r\n\r\nabc"},
		{"no-body-no-header", "GET / HTTP/1.1\r\nX: y\r\n\r\n", "GET / HTTP/1.1\r\nX: y\r\n\r\n"},
		{"no-terminator-no-body", "GET / HTTP/1.1\r\nX: y", "GET / HTTP/1.1\r\nX: y"},
		{"value-like-header", "GET / HTTP/1.1\r\nX-Content-Length: 9\r\n\r\n", "GET / HTTP/1.1\r\nX-Content-Length: 9\r\n\r\n"},
		{"mid-line-ignored", "GET / HTTP/1.1\r\nX: Content-Length: 9\r\n\r\nab", "GET / HTTP/1.1\r\nX: Content-Length: 9\r\nContent-Length: 2\r\n\r\nab"},
	}
	for _, tc := range cases {
		if got := fixContentLengthBytes([]byte(tc.in), crlf); string(got) != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	// ^ only matches after a newline, so a non-CRLF terminator never
	// matches the existing header and a second one is appended (Python too).
	if got := fixContentLengthBytes([]byte("POST / HTTP/2\x00Content-Length: 9\x00\x00abc"), []byte{0}); string(got) != "POST / HTTP/2\x00Content-Length: 9\x00Content-Length: 3\x00\x00abc" {
		t.Errorf("custom terminator: %q", got)
	}
}

func TestLooksLikeH2(t *testing.T) {
	yes := []string{"GET / HTTP/2\r\n", "GET / HTTP/2.0\r\n", "HTTP/2", strings.Repeat("a", 4000) + " HTTP/2\r\n"}
	no := []string{"GET / HTTP/1.1\r\n", "HTTP/1.1 200 OK", strings.Repeat("a", 4096) + " HTTP/2\r\n", "GET / HTTP/1.1\r\nX: HTTP2\r\n"}
	for _, s := range yes {
		if !looksLikeH2([]byte(s)) {
			t.Errorf("%q should look like H2", s)
		}
	}
	for _, s := range no {
		if looksLikeH2([]byte(s)) {
			t.Errorf("%q should not look like H2", s)
		}
	}
}

func TestPyRepr(t *testing.T) {
	cases := map[string]string{
		"ftp":      "'ftp'",
		"it's":     `"it's"`,
		`a'b"c`:    `'a\'b"c'`,
		"a\\b":     `'a\\b'`,
		"a\nb":     `'a\nb'`,
		"a\tb":     `'a\tb'`,
		"\x00\x1f": `'\x00\x1f'`,
		"\u00e9":   "'é'",
		"\ufffd":   "'\ufffd'",
		"\u2028":   `'\u2028'`,
		"":         "''",
		"http/1.1": "'http/1.1'",
	}
	for in, want := range cases {
		if got := pyRepr(in); got != want {
			t.Errorf("pyRepr(%q) = %s, want %s", in, got, want)
		}
	}
	if pyReprOrNone("") != "None" {
		t.Error("empty negotiatied protocol must render as None")
	}
}

func TestPyBytesRepr(t *testing.T) {
	cases := map[string]string{
		"chunked":    "b'chunked'",
		"te'st":      `b"te'st"`,
		"a\x00b\r\n": `b'a\x00b\r\n'`,
		"a\x80":      `b'a\x80'`,
		"a\\b":       `b'a\\b'`,
		"a\tb\x7f":   `b'a\tb\x7f'`,
		"":           "b''",
		"h:1234":     "b'h:1234'",
	}
	for in, want := range cases {
		if got := pyBytesRepr([]byte(in)); got != want {
			t.Errorf("pyBytesRepr(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestPyInt(t *testing.T) {
	if n, ok := pyInt("1a", 16); !ok || n != 26 {
		t.Errorf("1a -> %d %v", n, ok)
	}
	if n, ok := pyInt("0x1A", 16); !ok || n != 26 {
		t.Errorf("0x1A -> %d %v", n, ok)
	}
	if n, ok := pyInt("1_0", 16); !ok || n != 16 {
		t.Errorf("1_0 -> %d %v", n, ok)
	}
	if n, ok := pyInt("+5", 16); !ok || n != 5 {
		t.Errorf("+5 -> %d %v", n, ok)
	}
	if n, ok := pyInt("-2", 10); !ok || n != -2 {
		t.Errorf("-2 -> %d %v", n, ok)
	}
	if n, ok := pyInt(" 12 ", 10); !ok || n != 12 {
		t.Errorf("spaces -> %d %v", n, ok)
	}
	for _, bad := range []string{"", "xyz", "1__0", "_1", "1_", "0x", "12 3"} {
		if _, ok := pyInt(bad, 16); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func TestStatusReason(t *testing.T) {
	for code, want := range map[int]string{200: "OK", 418: "I'm a Teapot", 413: "Content Too Large", 422: "Unprocessable Content", 599: "", 0: ""} {
		if got := statusReason(code); got != want {
			t.Errorf("%d -> %q, want %q", code, got, want)
		}
	}
}

func TestBuildH2ResponseHead(t *testing.T) {
	raw := buildH2Response(200, nil, nil)
	if string(raw.HeadersBytes) != "HTTP/2 200 OK\r\n\r\n" {
		t.Errorf("bare head %q", raw.HeadersBytes)
	}
	raw = buildH2Response(599, nil, nil)
	if !strings.HasPrefix(string(raw.HeadersBytes), "HTTP/2 599\r\n") {
		t.Errorf("unknown reason %q", raw.HeadersBytes)
	}
	raw = buildH2Response(200, hpackFields(":status", "200", "content-type", "application/json; charset=utf-8", ":status", "200", "content-encoding", "GZip", "x-a", "b", "content-type", "text/plain"), []byte("body"))
	if string(raw.HeadersBytes) != "HTTP/2 200 OK\r\ncontent-type: application/json; charset=utf-8\r\ncontent-encoding: GZip\r\nx-a: b\r\ncontent-type: text/plain\r\n\r\n" {
		t.Errorf("head %q", raw.HeadersBytes)
	}
	if raw.ContentType != "text/plain" || raw.ContentEncoding != "GZip" {
		t.Errorf("type %q encoding %q (last wins, encoding not lowercased)", raw.ContentType, raw.ContentEncoding)
	}
}

func hpackFields(kv ...string) []hpack.HeaderField {
	var out []hpack.HeaderField
	for i := 0; i < len(kv); i += 2 {
		out = append(out, hpack.HeaderField{Name: kv[i], Value: kv[i+1]})
	}
	return out
}

func TestDecodeContentEncoding(t *testing.T) {
	payload := []byte("hello hello hello hello hello")
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(payload)
	zw.Close()
	var zb bytes.Buffer
	w := zlib.NewWriter(&zb)
	w.Write(payload)
	w.Close()
	var zr bytes.Buffer
	fw, _ := flate.NewWriter(&zr, flate.DefaultCompression)
	fw.Write(payload)
	fw.Close()
	var br bytes.Buffer
	bw := brotli.NewWriter(&br)
	bw.Write(payload)
	bw.Close()
	zw2, _ := zstd.NewWriter(nil)
	zs := zw2.EncodeAll(payload, nil)
	zw2.Close()
	for name, tc := range map[string]struct {
		data []byte
		enc  string
	}{
		"gzip":         {gz.Bytes(), "gzip"},
		"deflate-zlib": {zb.Bytes(), "deflate"},
		"deflate-raw":  {zr.Bytes(), "deflate"},
		"br":           {br.Bytes(), "br"},
		"zstd":         {zs, "zstd"},
	} {
		if got := decodeContentEncoding(tc.data, tc.enc); !bytes.Equal(got, payload) {
			t.Errorf("%s: decoded %q", name, got)
		}
	}
	for name, tc := range map[string]struct {
		data []byte
		enc  string
	}{
		"unknown-encoding": {gz.Bytes(), "x-gzip"},
		"empty-encoding":   {gz.Bytes(), ""},
		"garbage-gzip":     {[]byte("not gzip"), "gzip"},
		"garbage-deflate":  {[]byte{0xff, 0xff, 0xff}, "deflate"},
		"garbage-br":       {[]byte{0xff, 0xff}, "br"},
		"garbage-zstd":     {[]byte{0xff, 0xff}, "zstd"},
		"empty-data":       {nil, "gzip"},
	} {
		if got := decodeContentEncoding(tc.data, tc.enc); !bytes.Equal(got, tc.data) {
			t.Errorf("%s: undecodable content must come back as sent, got %q", name, got)
		}
	}
}

func TestParseResponseHead(t *testing.T) {
	h := parseResponseHead([]byte("HTTP/1.1 404 Not Found\r\nContent-Type: text/html\r\nContent-Length: 12\r\nTransfer-Encoding: chunked\r\nContent-Encoding: GZIP\r\nX: y\r\n\r\n"))
	if h.status != 404 || h.contentType != "text/html" || h.contentLength != 12 || !h.hasContentLength || h.transferEncoding != "chunked" || h.contentEncoding != "gzip" {
		t.Errorf("%+v", h)
	}
	h = parseResponseHead([]byte("HTTP/1.1\r\nContent-Length: abc\r\nContent-Length: 7\r\nContent-Length: x\r\n"))
	if h.status != 0 || !h.hasContentLength || h.contentLength != 7 {
		t.Errorf("a later unparsable length keeps the last good one: %+v", h)
	}
	h = parseResponseHead([]byte("HTTP/1.1  200 OK\r\n"))
	if h.status != 0 {
		t.Errorf("empty status field must stay 0: %+v", h)
	}
	h = parseResponseHead([]byte("HTTP/1.1 200\r\nTransfer-Encoding: gzip, Chunked\r\n"))
	if !strings.Contains(h.transferEncoding, "chunked") {
		t.Errorf("transfer-encoding must be lowercased: %+v", h)
	}
}

func TestReadUntilStopsAtSeparator(t *testing.T) {
	br := bufio.NewReader(bytes.NewReader([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\noknext")))
	head, err := readUntil(br, []byte("\r\n\r\n"))
	if err != nil || string(head) != "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n" {
		t.Fatalf("head %q err %v", head, err)
	}
	rest, _ := io.ReadAll(br)
	if string(rest) != "oknext" {
		t.Fatalf("bytes past the head were consumed: %q", rest)
	}
	line, err := readUntil(bufio.NewReader(strings.NewReader("5;ext=1\r\nrest")), crlf)
	if err != nil || string(line) != "5;ext=1\r\n" {
		t.Fatalf("line %q err %v", line, err)
	}
}

func TestReadUntilErrors(t *testing.T) {
	partial, err := readUntil(bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\n")), []byte("\r\n\r\n"))
	if !errors.Is(err, io.EOF) || string(partial) != "HTTP/1.1 200 OK\r\n" {
		t.Fatalf("eof: partial %q err %v", partial, err)
	}
	big := bytes.Repeat([]byte("x"), maxHeaderBytes+1)
	if _, err := readUntil(bufio.NewReader(bytes.NewReader(big)), []byte("\r\n\r\n")); !errors.Is(err, errLimitOverrun) {
		t.Fatalf("limit: %v", err)
	}
	if headerReadError(big, errLimitOverrun) != errHeadersTooLarge {
		t.Fatal("overrun maps to response headers too large")
	}
}

func TestReadChunkedBodyLenient(t *testing.T) {
	decode := func(in string) ([]byte, bool) {
		body, complete, err := readChunkedBody(bufio.NewReader(strings.NewReader(in)))
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		return body, complete
	}
	if body, complete := decode("5\r\nhello\r\n6\r\n world\r\n0\r\n\r\n"); string(body) != "hello world" || !complete {
		t.Errorf("basic: %q %v", body, complete)
	}
	if body, complete := decode("4;ext=1\r\nabcd\r\n0\r\nX-Trailer: v\r\n\r\n"); string(body) != "abcd" || !complete {
		t.Errorf("extensions and trailers: %q %v", body, complete)
	}
	if body, complete := decode("0x3\r\nabc\r\n0\r\n\r\n"); string(body) != "abc" || !complete {
		t.Errorf("0x prefix: %q %v", body, complete)
	}
	if body, complete := decode("5\r\nhel"); string(body) != "" || complete {
		t.Errorf("a truncated chunk is dropped whole: %q %v", body, complete)
	}
	if body, complete := decode("5\r\nhello"); string(body) != "hello" || complete {
		t.Errorf("missing crlf after chunk: %q %v", body, complete)
	}
	if body, complete := decode("5\r\nhello\r\nzz\r\n"); string(body) != "hello" || complete {
		t.Errorf("bad size stops decoding: %q %v", body, complete)
	}
	if body, complete := decode("5\r\nhello\r\n"); string(body) != "hello" || complete {
		t.Errorf("eof at size line: %q %v", body, complete)
	}
	if body, complete := decode("0\r\n"); string(body) != "" || complete {
		t.Errorf("eof in trailers: %q %v", body, complete)
	}
	if _, _, err := readChunkedBody(bufio.NewReader(strings.NewReader("-1\r\n"))); !errors.Is(err, errNegativeReadExactly) {
		t.Errorf("negative size: %v", err)
	}
}

func TestBodyReadErrorMessages(t *testing.T) {
	partial, err := readExactly(bufio.NewReader(strings.NewReader("abc")), 10)
	if string(partial) != "abc" || !errors.Is(err, io.EOF) {
		t.Fatalf("readExactly: %q %v", partial, err)
	}
	if got := bodyReadError(partial, err, 10).Error(); got != "3 bytes read on a total of 10 expected bytes" {
		t.Fatalf("IncompleteReadError text %q", got)
	}
	if got := bodyReadError(nil, osDeadline(), 10); got != errBareTimeout {
		t.Fatalf("timeout maps to bare TimeoutError, got %v", got)
	}
	partial, err = readUntil(bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nCon")), []byte("\r\n\r\n"))
	if got := headerReadError(partial, err).Error(); got != "connection closed before response headers ended (got 20 partial bytes)" {
		t.Fatalf("partial head text %q", got)
	}
	if headerReadError(nil, io.EOF) != errClosedBeforeHeaders {
		t.Fatal("clean close before the head")
	}
	if headerReadError(nil, osDeadline()) != errBareTimeout {
		t.Fatal("head timeout is a bare TimeoutError")
	}
	if headerReadError(nil, errors.New("boom")) != errClosedBeforeHeaders {
		t.Fatal("transport errors read as a close before the head")
	}
}

type deadlineErr struct{}

func (deadlineErr) Error() string   { return "i/o timeout" }
func (deadlineErr) Timeout() bool   { return true }
func (deadlineErr) Temporary() bool { return true }

func osDeadline() error { return deadlineErr{} }

func TestReadToEndStopsAtEOFOreDeadline(t *testing.T) {
	body, err := readToEnd(bufio.NewReader(strings.NewReader("abc")))
	if err != nil || string(body) != "abc" {
		t.Fatalf("eof: %q %v", body, err)
	}
	pr, pw := io.Pipe()
	go pw.Write([]byte("partial"))
	go func() { time.Sleep(50 * time.Millisecond); pw.CloseWithError(deadlineErr{}) }()
	body, err = readToEnd(bufio.NewReader(pr))
	if err != nil || string(body) != "partial" {
		t.Fatalf("timeout: %q %v", body, err)
	}
}

func TestPyErrFormatsOSFailures(t *testing.T) {
	if got := pyErr(&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}); got != "[Errno 111] Connection refused" {
		t.Errorf("refused: %q", got)
	}
	if got := pyErr(&net.DNSError{Err: "no such host", IsNotFound: true}); got != "[Errno -2] Name or service not known" {
		t.Errorf("dns: %q", got)
	}
	if got := pyErr(&net.DNSError{Err: "temporary", IsTemporary: true}); got != "[Errno -3] Temporary failure in name resolution" {
		t.Errorf("dns temporary: %q", got)
	}
	if got := pyErr(errors.New("plain")); got != "plain" {
		t.Errorf("plain: %q", got)
	}
	if pyErr(nil) != "" || pyErr(errBareTimeout) != "TimeoutError" {
		t.Error("nil / sentinel")
	}
}

func TestReadExactlyMatchesLargeBodies(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 3*readChunk/16+1)
	got, err := readExactly(bufio.NewReader(bytes.NewReader(payload)), int64(len(payload)))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("large body: %v", err)
	}
}

func TestIsTimeout(t *testing.T) {
	if !isTimeout(osDeadline()) || !isTimeout(errBareTimeout) || isTimeout(io.EOF) {
		t.Fatal("timeout classification")
	}
	if readOutcomeOf(errClosedBeforeHeaders) != readFailed || readOutcomeOf(io.ErrUnexpectedEOF) != readClosed {
		t.Fatal("outcome classification")
	}
}
