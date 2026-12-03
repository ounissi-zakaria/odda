package httpx

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func TestFormatRequestHeadMatchesCaptureBytes(t *testing.T) {
	head := FormatRequestHead("POST", "/api?x=1", "HTTP/1.1", Headers{{Name: "Host", Value: "h.test"}, {Name: "Cookie", Value: "a=1"}, {Name: "Cookie", Value: "b=2"}}, []byte("abc"))
	want := "POST /api?x=1 HTTP/1.1\r\nHost: h.test\r\nCookie: a=1\r\nCookie: b=2\r\n\r\nabc"
	if string(head) != want {
		t.Fatalf("got %q want %q", head, want)
	}
	resp := FormatResponseHead("HTTP/1.1", 200, "OK", Headers{{Name: "Set-Cookie", Value: "a=1"}, {Name: "Set-Cookie", Value: "b=2"}})
	if string(resp) != "HTTP/1.1 200 OK\r\nSet-Cookie: a=1\r\nSet-Cookie: b=2\r\n\r\n" {
		t.Fatalf("response head %q", resp)
	}
	if string(FormatRequestHead("GET", "/", "HTTP/1.1", nil, nil)) != "GET / HTTP/1.1\r\n\r\n" {
		t.Fatal("headerless head")
	}
}

func TestParseHeadIsLenientAndKeepsOrder(t *testing.T) {
	req, err := ParseRequestHead([]byte("GET /p?a=1 HTTP/1.1\nHost: h\nX-Weird:  lead-and-trail  \nno-colon-line\nX-Dup: 1\nx-dup: 2\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "GET" || req.Target != "/p?a=1" || req.Version != "HTTP/1.1" || req.Path() != "/p?a=1" || req.Host != "h" {
		t.Fatalf("%+v", req)
	}
	if len(req.Headers) != 4 || req.Headers[1].Value != "lead-and-trail" {
		t.Fatalf("headers %+v", req.Headers)
	}
	if got := req.Headers.GetAll("x-dup"); len(got) != 2 || got[0] != "1" {
		t.Fatalf("dup %v", got)
	}
	abs, err := ParseRequestHead([]byte("GET http://example.com:8080/x HTTP/1.1\r\nHost: other\r\n\r\n"))
	if err != nil || abs.Scheme != "http" || abs.Host != "example.com" || abs.Port != 8080 || abs.Path() != "/x" {
		t.Fatalf("absolute-form %+v %v", abs, err)
	}
	if _, err := ParseRequestHead([]byte("GARBAGE\r\n\r\n")); err == nil {
		t.Fatal("bad start line accepted")
	}
}

func TestReadHeadAndBodyFraming(t *testing.T) {
	br := bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello"))
	head, err := ReadHead(br, 1<<20)
	if err != nil || !bytes.HasSuffix(head, []byte("\r\n\r\n")) {
		t.Fatalf("head %q %v", head, err)
	}
	resp, err := ParseResponseHead(head)
	if err != nil || resp.StatusCode != 200 || resp.Reason != "OK" {
		t.Fatalf("%+v %v", resp, err)
	}
	body, err := ReadBody(br, resp.Headers, false)
	if err != nil || string(body) != "hello" {
		t.Fatalf("body %q %v", body, err)
	}
	chunked := bufio.NewReader(strings.NewReader("POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\nX-Trailer: t\r\n\r\n"))
	head, _ = ReadHead(chunked, 1<<20)
	req, _ := ParseRequestHead(head)
	body, err = ReadBody(chunked, req.Headers, false)
	if err != nil || string(body) != "abcde" {
		t.Fatalf("chunked %q %v", body, err)
	}
	_, err = ReadHead(bufio.NewReader(strings.NewReader("GET /\r\n")), 1<<20)
	if err == nil {
		t.Fatal("truncated head accepted")
	}
}

func TestHeadersSetRemoveAndDecode(t *testing.T) {
	h := Headers{{Name: "A", Value: "1"}, {Name: "a", Value: "2"}, {Name: "B", Value: "3"}}
	h.Set("a", "9")
	if len(h) != 2 || h[0].Value != "9" || h[0].Name != "A" {
		t.Fatalf("set: %+v", h)
	}
	h.Set("C", "4")
	h.Remove("b")
	if len(h) != 2 || h[1].Value != "4" {
		t.Fatalf("%+v", h)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.Write([]byte("plain"))
	gz.Close()
	if string(DecodeContentEncoding(buf.Bytes(), "gzip")) != "plain" {
		t.Fatal("gzip")
	}
	if string(DecodeContentEncoding([]byte("not compressed"), "br")) != "not compressed" {
		t.Fatal("undecodable must return raw")
	}
	if string(DecodeContentEncoding([]byte("x"), "")) != "x" {
		t.Fatal("no encoding")
	}
	if ASCIIReplace("aé") != "a?" {
		t.Fatal("ascii replace")
	}
	if host, port := SplitHostPort("[::1]:8443", 443); host != "::1" || port != 8443 {
		t.Fatalf("%s %d", host, port)
	}
	if host, port := SplitHostPort("example.com", 443); host != "example.com" || port != 443 {
		t.Fatalf("%s %d", host, port)
	}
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
		"gzip-alias":   {gz.Bytes(), "x-gzip"},
		"deflate-zlib": {zb.Bytes(), "deflate"},
		"deflate-raw":  {zr.Bytes(), "deflate"},
		"br":           {br.Bytes(), "br"},
		"zstd":         {zs, "zstd"},
	} {
		if got := DecodeContentEncoding(tc.data, tc.enc); !bytes.Equal(got, payload) {
			t.Errorf("%s: decoded %q", name, got)
		}
	}
	for name, tc := range map[string]struct {
		data []byte
		enc  string
	}{
		"unknown-encoding": {gz.Bytes(), "x-compress"},
		"empty-encoding":   {gz.Bytes(), ""},
		"garbage-gzip":     {[]byte("not gzip"), "gzip"},
		"garbage-deflate":  {[]byte{0xff, 0xff, 0xff}, "deflate"},
		"garbage-br":       {[]byte{0xff, 0xff}, "br"},
		"garbage-zstd":     {[]byte{0xff, 0xff}, "zstd"},
		"empty-data":       {nil, "gzip"},
	} {
		if got := DecodeContentEncoding(tc.data, tc.enc); !bytes.Equal(got, tc.data) {
			t.Errorf("%s: undecodable content must come back as sent, got %q", name, got)
		}
	}
}
