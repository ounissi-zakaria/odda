package e2e

// See ADR-0013.

import (
	"bytes"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func proxyCountHeaderLines(raw []byte, name string) int {
	n := 0
	lower := bytes.ToLower(raw)
	prefix := append([]byte(name), ':')
	for _, line := range bytes.Split(lower, []byte("\r\n")) {
		if bytes.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func TestDuplicateCookieHeadersStaySplit(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	proxy := h.ProxyURL()

	e2efix.H2CookieClient(t, proxy, "127.0.0.1", dyn.Port, "/?marker=h2-cookie-join")

	rec := h.WaitFlow("h2-cookie-join")
	raw := flowFile(t, h, asStr(rec["id"]), "request")
	if proxyCountHeaderLines(raw, "cookie") != 2 {
		t.Fatalf("cookie fragments folded: %q", raw)
	}
	if bytes.Contains(raw, []byte("session=abc, _lab")) || bytes.Contains(raw, []byte("session=abc; _lab")) {
		t.Fatalf("cookie fragments joined: %q", raw)
	}
}

func TestDuplicateSetCookieHeadersStaySplit(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	proxy := h.ProxyURL()

	url := dyn.TLSBase() + "/?marker=h2-setcookie-split&header=set-cookie:a%3D1%3B%20Path%3D/&header=set-cookie:b%3D2%3B%20Path%3D/"
	r := e2efix.Curl(t, url, proxy, "--http2", "-o", "/dev/null", "-w", "curl_status=%{http_code}")
	if !strings.HasSuffix(strings.TrimSpace(r.Stdout), "curl_status=200") {
		t.Fatalf("curl through proxy failed: %q %q", r.Stdout, r.Stderr)
	}

	rec := h.WaitFlow("h2-setcookie-split")
	raw := flowFile(t, h, asStr(rec["id"]), "response_headers")
	if proxyCountHeaderLines(raw, "set-cookie") != 2 {
		t.Fatalf("set-cookie folded: %q", raw)
	}
	if bytes.Contains(raw, []byte("a=1; Path=/, b=2")) {
		t.Fatalf("set-cookie joined: %q", raw)
	}
}
