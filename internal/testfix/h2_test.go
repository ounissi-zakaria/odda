package testfix

import (
	"crypto/tls"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/net/http2/hpack"
)

func requestFields(path, authority string) []hpack.HeaderField {
	return []hpack.HeaderField{
		{Name: ":method", Value: "GET"},
		{Name: ":path", Value: path},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: authority},
	}
}

func TestEchoPathH2Server(t *testing.T) {
	cert, key := SelfSignedCert(t)
	echo := EchoPathH2Server(t, cert, key)
	authority := net.JoinHostPort(loopback, strconv.Itoa(echo.Port))
	c := dialH2(t, echo.Port)

	hdrs, body := c.exchange(t, requestFields("/foo\r\nX-Evil:yes", authority))
	if got := headerValues(hdrs, ":status"); len(got) != 1 || got[0] != "200" {
		t.Errorf(":status = %q", got)
	}
	if string(body) != "/foo\r\nX-Evil:yes" {
		t.Errorf("body = %q, want the raw :path echoed", body)
	}
	if got := headerValues(hdrs, "content-length"); len(got) != 1 || got[0] != "16" {
		t.Errorf("content-length = %q", got)
	}
	if got := headerValues(hdrs, "content-type"); len(got) != 1 || got[0] != "text/plain; charset=utf-8" {
		t.Errorf("content-type = %q", got)
	}

	_, body = c.exchange(t, requestFields("/bar?x=1&y=%202", authority))
	if string(body) != "/bar?x=1&y=%202" {
		t.Errorf("second request on the connection: body = %q", body)
	}

	long := "/" + strings.Repeat("p", 40000)
	hdrs, body = c.exchange(t, requestFields(long, authority))
	if string(body) != long {
		t.Errorf("long path: body length = %d, want %d", len(body), len(long))
	}
	if got := headerValues(hdrs, "content-length"); got[0] != strconv.Itoa(len(long)) {
		t.Errorf("long path content-length = %q", got)
	}
}

func TestWSHeaderH2Server(t *testing.T) {
	cert, key := SelfSignedCert(t)
	srv := WSHeaderH2Server(t, cert, key)
	c := dialH2(t, srv.Port)

	hdrs, body := c.exchange(t, requestFields("/?marker=ws-header", net.JoinHostPort(loopback, strconv.Itoa(srv.Port))))
	if got := headerValues(hdrs, "x-bad-header"); len(got) != 1 || got[0] != " IE=Edge" {
		t.Errorf("x-bad-header = %q, want %q with its leading whitespace", got, " IE=Edge")
	}
	if got := headerValues(hdrs, ":status"); got[0] != "200" {
		t.Errorf(":status = %q", got)
	}
	if got := headerValues(hdrs, "content-length"); len(got) != 1 || got[0] != "18" {
		t.Errorf("content-length = %q", got)
	}
	if string(body) != "ws-header-fix-test" {
		t.Errorf("body = %q", body)
	}
	if len(hdrs) != 4 {
		t.Errorf("headers = %v, want exactly four fields", hdrs)
	}
}

func TestH2CookieClientThroughProxy(t *testing.T) {
	fp := ForwardProxy(t, filepath.Join(t.TempDir(), "upstream.jsonl"), "")
	dyn := DynServer(t)
	H2CookieClient(t, fp.Base(), "127.0.0.1", dyn.Port, "/?marker=h2-cookie-join")
}

func TestH2CookieClientSendsTwoCookieFragments(t *testing.T) {
	var mu sync.Mutex
	var seen [][]hpack.HeaderField
	rec := listenH2(t, sharedCert().pem, sharedCert().key, func(_ uint32, hdrs []hpack.HeaderField) ([]hpack.HeaderField, []byte) {
		mu.Lock()
		seen = append(seen, hdrs)
		mu.Unlock()
		return []hpack.HeaderField{{Name: ":status", Value: "200"}}, nil
	})
	fp := ForwardProxy(t, filepath.Join(t.TempDir(), "upstream.jsonl"), "")
	H2CookieClient(t, fp.Base(), "127.0.0.1", rec.Port, "/?marker=frag")

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 {
		t.Fatalf("requests seen = %d, want 1", len(seen))
	}
	want := append(requestFields("/?marker=frag", net.JoinHostPort(loopback, strconv.Itoa(rec.Port))),
		hpack.HeaderField{Name: "user-agent", Value: "odda-h2-cookie-test"},
		hpack.HeaderField{Name: "cookie", Value: "session=abc"},
		hpack.HeaderField{Name: "cookie", Value: "_lab=val"},
	)
	got := seen[0]
	if len(got) != len(want) {
		t.Fatalf("headers = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("header %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if c := headerValues(got, "cookie"); len(c) != 2 || c[0] != "session=abc" || c[1] != "_lab=val" {
		t.Errorf("cookie fragments = %q", c)
	}
}

func TestH2CookieClientFailures(t *testing.T) {
	closed := listenRaw(t, func(c net.Conn) { readUntilHeadEnd(c) })
	if err := h2CookieClient(closed.Base(), "127.0.0.1", 1, "/"); err == nil || err.Error() != "proxy-closed" {
		t.Errorf("closed proxy: err = %v", err)
	}
	forbidden := listenRaw(t, func(c net.Conn) {
		readUntilHeadEnd(c)
		io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
	})
	err := h2CookieClient(forbidden.Base(), "127.0.0.1", 1, "/")
	if err == nil || err.Error() != `connect-failed: "HTTP/1.1 403 Forbidden"` {
		t.Errorf("refused CONNECT: err = %v", err)
	}
	noH2 := listenRaw(t, func(c net.Conn) {
		readUntilHeadEnd(c)
		io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{sharedCert().cert}})
		if tc.Handshake() == nil {
			io.Copy(io.Discard, tc)
		}
	})
	err = h2CookieClient(noH2.Base(), "127.0.0.1", 1, "/")
	if err == nil || err.Error() != `no-h2: ""` {
		t.Errorf("no h2 alpn: err = %v", err)
	}
}
