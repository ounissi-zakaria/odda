package request

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"strconv"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/net/http2/hpack"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

func parseResponseHead(data []byte) responseHead {
	text := asciiReplace(data)
	lines := strings.Split(text, "\r\n")
	var h responseHead
	parts := strings.SplitN(lines[0], " ", 3)
	if len(parts) >= 2 {
		if code, ok := pyInt(parts[1], 10); ok {
			h.status = int(code)
		}
	}
	for _, line := range lines[1:] {
		if line == "" {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon == -1 {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(line[:colon]))
		value := strings.TrimSpace(line[colon+1:])
		switch name {
		case "content-type":
			h.contentType = value
		case "content-length":
			if n, ok := pyInt(value, 10); ok {
				h.contentLength = n
				h.hasContentLength = true
			}
		case "transfer-encoding":
			h.transferEncoding = strings.ToLower(value)
		case "content-encoding":
			h.contentEncoding = strings.ToLower(value)
		}
	}
	return h
}

func decodeContentEncoding(data []byte, encoding string) []byte {
	if encoding == "" || len(data) == 0 {
		return data
	}
	switch encoding {
	case "gzip":
		if out, ok := readAll(gzip.NewReader(bytes.NewReader(data))); ok {
			return out
		}
	case "deflate":
		if out, ok := readAll(zlib.NewReader(bytes.NewReader(data))); ok {
			return out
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
			out, rerr := io.ReadAll(r.IOReadCloser())
			r.Close()
			if rerr == nil {
				return out
			}
		}
	}
	return data
}

func readAll(r io.ReadCloser, err error) ([]byte, bool) {
	if err != nil {
		return nil, false
	}
	out, err := io.ReadAll(r)
	r.Close()
	return out, err == nil
}

var statusPhrases = map[int]string{
	100: "Continue", 101: "Switching Protocols", 102: "Processing", 103: "Early Hints",
	200: "OK", 201: "Created", 202: "Accepted", 203: "Non-Authoritative Information",
	204: "No Content", 205: "Reset Content", 206: "Partial Content", 207: "Multi-Status",
	208: "Already Reported", 226: "IM Used",
	300: "Multiple Choices", 301: "Moved Permanently", 302: "Found", 303: "See Other",
	304: "Not Modified", 305: "Use Proxy", 307: "Temporary Redirect", 308: "Permanent Redirect",
	400: "Bad Request", 401: "Unauthorized", 402: "Payment Required", 403: "Forbidden",
	404: "Not Found", 405: "Method Not Allowed", 406: "Not Acceptable",
	407: "Proxy Authentication Required", 408: "Request Timeout", 409: "Conflict",
	410: "Gone", 411: "Length Required", 412: "Precondition Failed", 413: "Content Too Large",
	414: "URI Too Long", 415: "Unsupported Media Type", 416: "Range Not Satisfiable",
	417: "Expectation Failed", 418: "I'm a Teapot", 421: "Misdirected Request",
	422: "Unprocessable Content", 423: "Locked", 424: "Failed Dependency", 425: "Too Early",
	426: "Upgrade Required", 428: "Precondition Required", 429: "Too Many Requests",
	431: "Request Header Fields Too Large", 451: "Unavailable For Legal Reasons",
	500: "Internal Server Error", 501: "Not Implemented", 502: "Bad Gateway",
	503: "Service Unavailable", 504: "Gateway Timeout", 505: "HTTP Version Not Supported",
	506: "Variant Also Negotiates", 507: "Insufficient Storage", 508: "Loop Detected",
	510: "Not Extended", 511: "Network Authentication Required",
}

func statusReason(code int) string { return statusPhrases[code] }

func buildH2Response(status int, headers []hpack.HeaderField, body []byte) *RawResponse {
	lines := make([]string, 0, len(headers)+3)
	lines = append(lines, strings.TrimSpace("HTTP/2 "+strconv.Itoa(status)+" "+statusReason(status)))
	raw := &RawResponse{StatusCode: status, BodyBytes: body}
	for _, h := range headers {
		if h.Name == ":status" {
			continue
		}
		switch strings.ToLower(h.Name) {
		case "content-type":
			raw.ContentType = h.Value
		case "content-encoding":
			raw.ContentEncoding = h.Value
		}
		if !strings.HasPrefix(h.Name, ":") {
			lines = append(lines, h.Name+": "+h.Value)
		}
	}
	lines = append(lines, "", "")
	raw.HeadersBytes = []byte(httpx.ASCIIReplace(strings.Join(lines, "\r\n")))
	return raw
}
