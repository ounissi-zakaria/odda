// See ADR-0012, ADR-0013.
package proxy

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

var connectionHeaders = []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade"}

func hasToken(h httpx.Headers, name, token string) bool {
	for _, v := range h.GetAll(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func connectionTokens(h httpx.Headers) []string {
	var out []string
	for _, v := range h.GetAll("Connection") {
		for _, part := range strings.Split(v, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func connectionClose(version string, h httpx.Headers) bool {
	if version == "HTTP/1.0" || version == "HTTP/0.9" {
		return !hasToken(h, "Connection", "keep-alive")
	}
	return hasToken(h, "Connection", "close")
}

func isConnectionHeader(name string) bool {
	for _, c := range connectionHeaders {
		if strings.EqualFold(name, c) {
			return true
		}
	}
	return false
}

func stripConnectionSpecific(h httpx.Headers) httpx.Headers {
	listed := connectionTokens(h)
	out := make(httpx.Headers, 0, len(h))
	for _, f := range h {
		if isConnectionHeader(f.Name) {
			continue
		}
		drop := false
		for _, name := range listed {
			if strings.EqualFold(f.Name, name) {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, f)
		}
	}
	return out
}

func isWebSocketUpgrade(req *httpx.Request) bool {
	return hasToken(req.Headers, "Connection", "Upgrade") && hasToken(req.Headers, "Upgrade", "websocket")
}

func isUpgrade(req *httpx.Request) bool {
	return hasToken(req.Headers, "Connection", "Upgrade")
}

func responseBodyAllowed(status int, method string) bool {
	if method == "HEAD" {
		return false
	}
	if status >= 100 && status < 200 || status == 204 || status == 304 {
		return false
	}
	return true
}

func toHTTPHeader(h httpx.Headers) http.Header {
	out := http.Header{}
	for _, f := range h {
		out.Add(f.Name, f.Value)
	}
	return out
}

func fromHTTPHeader(h http.Header) httpx.Headers {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out httpx.Headers
	for _, k := range keys {
		for _, v := range h[k] {
			out = append(out, httpx.Header{Name: k, Value: v})
		}
	}
	return out
}

func reasonOf(status string) string {
	_, reason, ok := strings.Cut(status, " ")
	if !ok {
		return ""
	}
	return reason
}

func badGateway(msg string) *httpx.Response {
	return &httpx.Response{
		Version:    "HTTP/1.1",
		StatusCode: 502,
		Reason:     "Bad Gateway",
		Headers: httpx.Headers{
			{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
			{Name: "Content-Length", Value: strconv.Itoa(len(msg))},
		},
		Body: []byte(msg),
	}
}

func wireHead(firstLine string, headers httpx.Headers) []byte {
	var b bytes.Buffer
	b.WriteString(firstLine)
	b.WriteString("\r\n")
	for _, f := range headers {
		b.WriteString(f.Name)
		b.WriteString(": ")
		b.WriteString(f.Value)
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n")
	return b.Bytes()
}

func wireResponse(version string, resp *httpx.Response) []byte {
	return append(wireHead(fmt.Sprintf("%s %d %s", version, resp.StatusCode, resp.Reason), resp.Headers), resp.Body...)
}

func plainResponse(version string, code int, body string) *httpx.Response {
	return &httpx.Response{
		Version:    version,
		StatusCode: code,
		Reason:     http.StatusText(code),
		Headers: httpx.Headers{
			{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
			{Name: "Content-Length", Value: strconv.Itoa(len(body))},
			{Name: "Connection", Value: "close"},
		},
		Body: []byte(body),
	}
}

func authorityOf(req *httpx.Request) string {
	if host, ok := req.Headers.Get("Host"); ok && host != "" {
		return host
	}
	return net.JoinHostPort(req.Host, strconv.Itoa(req.Port))
}

func wireVersion(v string) string {
	if strings.HasPrefix(v, "HTTP/1.") {
		return v
	}
	return "HTTP/1.1"
}
