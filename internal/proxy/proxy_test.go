// See ADR-0012, ADR-0013, ADR-0018, ADR-0050, ADR-0041, ADR-0062, ADR-0063.
package proxy

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/http2"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/exchange"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/proxyscript"
	"github.com/ounissi-zakaria/odda/internal/testfix"
	"github.com/ounissi-zakaria/odda/internal/ws"
)

func addrOf(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func rawRequest(t *testing.T, proxyURL, raw string) string {
	t.Helper()
	c := rawDial(t, addrOf(t, proxyURL))
	if _, err := io.WriteString(c, raw); err != nil {
		t.Fatalf("write request: %v", err)
	}
	b, _ := io.ReadAll(c)
	return string(b)
}

func recordByPath(recs []flowstore.Record, path string) flowstore.Record {
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Path == path {
			return recs[i]
		}
	}
	return flowstore.Record{}
}

func TestPlainHTTPRoundTrip(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), false)
	resp, body := get(t, c, srv.URL+"/path?x=1&y=2")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := decodeEcho(t, body)["proto"]; got != "HTTP/1.1" {
		t.Fatalf("origin saw proto %v", got)
	}
	rec := rig.lastRecord()
	if rec.Method != "GET" || rec.Scheme != "http" || rec.Host != "127.0.0.1" || rec.Port != srv.Listener.Addr().(*net.TCPAddr).Port {
		t.Fatalf("bad record %+v", rec)
	}
	if rec.Path != "/path?x=1&y=2" || rec.BrowserID != nil || rec.WS || *rec.StatusCode != 200 {
		t.Fatalf("bad record %+v", rec)
	}
	if req := rig.readFile(rec.ID, "request"); !strings.HasPrefix(req, "GET /path?x=1&y=2 HTTP/1.1\r\n") || !strings.Contains(req, "\r\nHost: 127.0.0.1:") {
		t.Fatalf("bad captured request %q", req)
	}
	if rh := rig.readFile(rec.ID, "response_headers"); !strings.HasPrefix(rh, "HTTP/1.1 200 OK\r\n") || headerLines(rh, "set-cookie") != 2 || strings.Contains(rh, "a=1; Path=/, b=2") {
		t.Fatalf("bad captured response headers %q", rh)
	}
	if rb := rig.readFile(rec.ID, "response_body.json"); rb != body {
		t.Fatalf("captured body %q != %q", rb, body)
	}
}

func startScriptedOrigin(t *testing.T, respond func(n int, c net.Conn)) (string, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	conns := &atomic.Int32{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				for n := 1; ; n++ {
					if _, err := readHeadBytes(br); err != nil {
						return
					}
					respond(n, c)
				}
			}()
		}
	}()
	return ln.Addr().String(), conns
}

func getOK(t *testing.T, c net.Conn, br *bufio.Reader, addr string) {
	t.Helper()
	if _, err := io.WriteString(c, "GET http://"+addr+"/ HTTP/1.1\r\nHost: "+addr+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	head, err := readHeadBytes(br)
	if err != nil || !strings.Contains(string(head), "200 OK") {
		t.Fatalf("response %q %v", head, err)
	}
	body := make([]byte, 2)
	if _, err := io.ReadFull(br, body); err != nil || string(body) != "OK" {
		t.Fatalf("body %q %v", body, err)
	}
}

func TestStalePooledOriginConnIsReplaced(t *testing.T) {
	addr, _ := startScriptedOrigin(t, func(n int, c net.Conn) {
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nOK")
		c.Close()
	})
	rig := newRig(t, nil)
	c := rawDial(t, addrOf(t, rig.p.URL()))
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(c)
	for i := 0; i < 3; i++ {
		getOK(t, c, br, addr)
		time.Sleep(50 * time.Millisecond)
	}
}

func TestIdempotentRequestRetriedOnceOnDeadReusedConn(t *testing.T) {
	addr, conns := startScriptedOrigin(t, func(n int, c net.Conn) {
		if n == 1 {
			io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nOK")
			return
		}
		c.Close()
	})
	rig := newRig(t, nil)
	c := rawDial(t, addrOf(t, rig.p.URL()))
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(c)
	getOK(t, c, br, addr)
	getOK(t, c, br, addr)
	if got := conns.Load(); got != 2 {
		t.Fatalf("origin saw %d connections, want 2", got)
	}
	if _, err := io.WriteString(c, "POST http://"+addr+"/ HTTP/1.1\r\nHost: "+addr+"\r\nContent-Length: 5\r\n\r\nhello"); err != nil {
		t.Fatal(err)
	}
	head, err := readHeadBytes(br)
	if err != nil || !strings.Contains(string(head), "502") {
		t.Fatalf("POST %q %v", head, err)
	}
	if got := conns.Load(); got != 2 {
		t.Fatalf("POST was retried: origin saw %d connections", got)
	}
}

func TestProxyAuthorizationStrippedBeforeHooksAndCapture(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, nil)
	raw := "GET " + srv.URL + "/?marker=auth-strip HTTP/1.1\r\nHost: " + addrOf(t, srv.URL) + "\r\nProxy-Authorization: Basic dXNlcjpwYXNz\r\nProxy-Connection: keep-alive\r\nConnection: close\r\n\r\n"
	resp := rawRequest(t, rig.p.URL(), raw)
	if !strings.Contains(resp, "200 OK") {
		t.Fatalf("proxy answered %q", resp)
	}
	rec := rig.lastRecord()
	if req := rig.readFile(rec.ID, "request"); strings.Contains(strings.ToLower(req), "proxy-authorization") {
		t.Fatalf("Proxy-Authorization captured: %q", req)
	}
	body := resp[strings.Index(resp, "{"):]
	if hdrs := decodeEcho(t, body)["headers"].(map[string]any); hdrs["proxy-authorization"] != nil {
		t.Fatalf("Proxy-Authorization reached the origin: %v", hdrs)
	}
}

func TestConnectToH1Origin(t *testing.T) {
	srv := startTLSH1Server(t, echoHandler{})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), false)
	resp, body := get(t, c, srv.URL+"/a?b=c")
	if resp.Proto != "HTTP/1.1" || resp.StatusCode != 200 {
		t.Fatalf("%s %d", resp.Proto, resp.StatusCode)
	}
	if decodeEcho(t, body)["proto"] != "HTTP/1.1" {
		t.Fatalf("origin leg must be HTTP/1.1: %s", body)
	}
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	rec := rig.lastRecord()
	if rec.Scheme != "https" || rec.Port != port || rec.Host != "127.0.0.1" || *rec.StatusCode != 200 {
		t.Fatalf("bad record %+v", rec)
	}
	if req := rig.readFile(rec.ID, "request"); !strings.HasPrefix(req, "GET /a?b=c HTTP/1.1\r\n") {
		t.Fatalf("bad captured request %q", req)
	}
	if meta := rig.readFile(rec.ID, "meta.json"); meta != fmt.Sprintf("{\"scheme\": \"https\", \"host\": \"127.0.0.1\", \"port\": %d}", port) {
		t.Fatalf("bad meta.json %q", meta)
	}
	for _, r := range rig.records() {
		if r.Method == "CONNECT" {
			t.Fatalf("successful CONNECT leaked a flow: %+v", r)
		}
	}
}

func TestH2RoundTripBothLegs(t *testing.T) {
	dyn := testfix.DynServer(t)
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), true)
	resp, body := get(t, c, dyn.TLSBase()+"/a?body=h2-body")
	if resp.Proto != "HTTP/2.0" || resp.StatusCode != 200 || body != "h2-body" {
		t.Fatalf("%s %d %q", resp.Proto, resp.StatusCode, body)
	}
	rec := rig.lastRecord()
	if *rec.StatusCode != 200 || rec.Scheme != "https" {
		t.Fatalf("bad record %+v", rec)
	}
	if req := rig.readFile(rec.ID, "request"); !strings.HasPrefix(req, "GET /a?body=h2-body HTTP/2.0\r\n") {
		t.Fatalf("bad captured request %q", req)
	}
	if rh := rig.readFile(rec.ID, "response_headers"); !strings.HasPrefix(rh, "HTTP/2.0 200 \r\n") {
		t.Fatalf("bad captured response head %q", rh)
	}
	if rb := rig.readFile(rec.ID, "response_body.txt"); rb != "h2-body" {
		t.Fatalf("captured body %q", rb)
	}
}

func TestH1ClientLegH2Origin(t *testing.T) {
	dyn := testfix.DynServer(t)
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), false)
	resp, body := get(t, c, dyn.TLSBase()+"/a?body=h1-to-h2")
	if resp.Proto != "HTTP/1.1" || body != "h1-to-h2" {
		t.Fatalf("%s %q", resp.Proto, body)
	}
	if rh := rig.readFile(rig.lastRecord().ID, "response_headers"); !strings.HasPrefix(rh, "HTTP/2.0 200 \r\n") {
		t.Fatalf("bad captured response head %q", rh)
	}
}

func TestH2NonConformantHeaderValuePasses(t *testing.T) {
	cert, key := testfix.SelfSignedCert(t)
	srv := testfix.WSHeaderH2Server(t, cert, key)
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), true)
	resp, body := get(t, c, srv.TLSBase()+"/?marker=ws-header")
	if resp.StatusCode != 200 || body != "ws-header-fix-test" {
		t.Fatalf("status %d body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("X-Bad-Header"); got != " IE=Edge" {
		t.Fatalf("header value %q, want %q", got, " IE=Edge")
	}
	rec := rig.lastRecord()
	if *rec.StatusCode != 200 || rec.HasError() {
		t.Fatalf("bad record %+v", rec)
	}
	if rh := rig.readFile(rec.ID, "response_headers"); !strings.Contains(rh, "x-bad-header:  IE=Edge\r\n") {
		t.Fatalf("capture lost the padded value: %q", rh)
	}
	out := testfix.Curl(t, srv.TLSBase()+"/?marker=ws-header-curl", rig.p.URL(), "--http2", "-o", "/dev/null", "-w", "curl_status=%{http_code}")
	if !strings.HasSuffix(strings.TrimSpace(out.Stdout), "curl_status=200") {
		t.Fatalf("curl through proxy: %q %q", out.Stdout, out.Stderr)
	}
}

func TestH2DuplicateCookieFragmentsStaySplit(t *testing.T) {
	dyn := testfix.DynServer(t)
	rig := newRig(t, nil)
	testfix.H2CookieClient(t, rig.p.URL(), "127.0.0.1", dyn.Port, "/?marker=h2-cookie-join")
	rec := rig.lastRecord()
	raw := rig.readFile(rec.ID, "request")
	if headerLines(raw, "cookie") != 2 || strings.Contains(raw, "session=abc, _lab") {
		t.Fatalf("cookie fragments folded: %q", raw)
	}
}

func TestDuplicateSetCookieHeadersStaySplit(t *testing.T) {
	dyn := testfix.DynServer(t)
	rig := newRig(t, nil)
	target := dyn.TLSBase() + "/?marker=h2-setcookie-split&header=set-cookie:a%3D1%3B%20Path%3D/&header=set-cookie:b%3D2%3B%20Path%3D/"
	c := proxyClient(t, rig.p.URL(), true)
	resp, _ := get(t, c, target)
	if got := resp.Header.Values("Set-Cookie"); len(got) != 2 || got[0] != "a=1; Path=/" || got[1] != "b=2; Path=/" {
		t.Fatalf("client saw %v", got)
	}
	rec := rig.lastRecord()
	if rh := rig.readFile(rec.ID, "response_headers"); headerLines(rh, "set-cookie") != 2 || strings.Contains(rh, "a=1; Path=/, b=2") {
		t.Fatalf("set-cookie folded: %q", rh)
	}
	h1 := proxyClient(t, rig.p.URL(), false)
	resp, _ = get(t, h1, dyn.TLSBase()+"/?marker=h1-setcookie-split&header=set-cookie:a%3D1%3B%20Path%3D/&header=set-cookie:b%3D2%3B%20Path%3D/")
	if got := resp.Header.Values("Set-Cookie"); len(got) != 2 {
		t.Fatalf("h1 client saw %v", got)
	}
	rec = rig.lastRecord()
	if rh := rig.readFile(rec.ID, "response_headers"); headerLines(rh, "set-cookie") != 2 || strings.Contains(rh, "a=1; Path=/, b=2") {
		t.Fatalf("set-cookie folded for the h1 client: %q", rh)
	}
}

func TestConnectRefusedErrorFlow(t *testing.T) {
	rig := newRig(t, nil)
	browserURL, err := rig.p.Listen("refused")
	if err != nil {
		t.Fatal(err)
	}
	resp := rawRequest(t, browserURL, "CONNECT 127.0.0.1:1 HTTP/1.1\r\nHost: 127.0.0.1:1\r\nProxy-Authorization: Basic dXNlcjpwYXNz\r\n\r\n")
	if !strings.Contains(resp, "502 Bad Gateway") || !strings.Contains(resp, "Connect call failed") {
		t.Fatalf("proxy answered %q", resp)
	}
	rec := rig.lastRecord()
	bid := "refused"
	if rec.Method != "CONNECT" || rec.Scheme != "https" || rec.Host != "127.0.0.1" || rec.Port != 1 || rec.StatusCode != nil || rec.Path != "127.0.0.1:1" {
		t.Fatalf("bad record %+v", rec)
	}
	if rec.BrowserID == nil || *rec.BrowserID != bid {
		t.Fatalf("CONNECT error flow not attributed: %+v", rec)
	}
	if msg := *rec.Error; !strings.Contains(msg, "Connect call failed") || strings.Contains(msg, "Name or service not known") {
		t.Fatalf("bad error %q", msg)
	}
	if req := rig.readFile(rec.ID, "request"); !strings.HasPrefix(req, "CONNECT 127.0.0.1:1 HTTP/1.1\r\n") || strings.Contains(strings.ToLower(req), "proxy-authorization") {
		t.Fatalf("bad captured request %q", req)
	}
	if meta := rig.readFile(rec.ID, "meta.json"); meta != "{\"scheme\": \"https\", \"host\": \"127.0.0.1\", \"port\": 1}" {
		t.Fatalf("bad meta %q", meta)
	}
	if e := rig.readFile(rec.ID, "error"); !strings.Contains(e, "Connect call failed") {
		t.Fatalf("bad error file %q", e)
	}
}

func TestDNSFailureErrorFlows(t *testing.T) {
	rig := newRig(t, nil)
	rawRequest(t, rig.p.URL(), "CONNECT t34-https-dead.invalid:443 HTTP/1.1\r\nHost: t34-https-dead.invalid:443\r\n\r\n")
	rec := rig.lastRecord()
	if rec.Method != "CONNECT" || rec.Port != 443 || rec.Host != "t34-https-dead.invalid" || *rec.Error != "[Errno -2] Name or service not known" {
		t.Fatalf("bad record %+v", rec)
	}
	rawRequest(t, rig.p.URL(), "GET http://t34-plain-dead.invalid/a.js?marker=t34-plain HTTP/1.1\r\nHost: t34-plain-dead.invalid\r\nConnection: close\r\n\r\n")
	rec = rig.lastRecord()
	if rec.Method != "GET" || rec.Scheme != "http" || rec.StatusCode != nil || !strings.Contains(*rec.Error, "[Errno -2] Name or service not known") {
		t.Fatalf("bad record %+v", rec)
	}
}

func startDeafServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				io.Copy(io.Discard, c)
				c.Close()
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

func TestConnectCancelledByClientWritesNoFlow(t *testing.T) {
	rig := newRig(t, nil)
	if _, _, err := rig.p.ApplyNetworkConfig(true, startDeafServer(t)); err != nil {
		t.Fatal(err)
	}
	c := rawDial(t, addrOf(t, rig.p.URL()))
	io.WriteString(c, "CONNECT 10.255.255.1:443 HTTP/1.1\r\nHost: 10.255.255.1:443\r\n\r\n")
	time.Sleep(300 * time.Millisecond)
	c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if recs := rig.records(); len(recs) != 0 {
		t.Fatalf("cancelled CONNECT wrote flows: %+v", recs)
	}
}

func withCreds(base, userinfo string) string {
	return strings.Replace(base, "://", "://"+userinfo+"@", 1)
}

func TestVerifyOriginTLSByDefaultAndFlip(t *testing.T) {
	dyn := testfix.DynServer(t)
	rig := newRigWithOptions(t, Options{})
	if rig.p.Insecure() {
		t.Fatal("proxy defaulted to insecure")
	}
	c := proxyClient(t, rig.p.URL(), true)
	if _, err := c.Get(dyn.TLSBase() + "/?body=strict-fail"); err == nil {
		t.Fatal("self-signed origin succeeded with default verify mode")
	}
	rec := rig.lastRecord()
	if !rec.HasError() || !strings.Contains(*rec.Error, "TLS handshake") {
		t.Fatalf("expected TLS error flow, got %+v", rec)
	}
	if closed, drained, err := rig.p.ApplyNetworkConfig(false, ""); err != nil || drained || closed != 0 {
		t.Fatalf("no-op ApplyNetworkConfig = %d %v %v", closed, drained, err)
	}
	if _, drained, err := rig.p.ApplyNetworkConfig(true, ""); err != nil || !drained {
		t.Fatalf("enable insecure = %v %v", drained, err)
	}
	resp, body := get(t, c, dyn.TLSBase()+"/?body=insecure-ok")
	if resp.StatusCode != 200 || body != "insecure-ok" {
		t.Fatalf("insecure status %d body %q", resp.StatusCode, body)
	}
	closed, drained, err := rig.p.ApplyNetworkConfig(false, "")
	if err != nil || !drained || closed < 1 {
		t.Fatalf("restore verify = %d %v %v", closed, drained, err)
	}
	if resp, err := c.Get(dyn.TLSBase() + "/?body=strict-again"); err == nil {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 502 {
			t.Fatalf("self-signed origin returned %d (%q) after restoring verify mode", resp.StatusCode, body)
		}
	}
}

func TestHTTPSUpstreamTLSFollowsInsecure(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	certPath, keyPath := testfix.SelfSignedCert(t)
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				resp, err := http.DefaultTransport.RoundTrip(&http.Request{
					Method: req.Method,
					URL:    req.URL,
					Header: req.Header,
				})
				if err != nil {
					return
				}
				defer resp.Body.Close()
				_ = resp.Write(conn)
			}(c)
		}
	}()
	httpsUpstream := "https://" + ln.Addr().String()
	rig := newRigWithOptions(t, Options{Insecure: false, Upstream: httpsUpstream})
	c := proxyClient(t, rig.p.URL(), false)
	resp, body := get(t, c, srv.URL+"/?marker=https-up-strict")
	if resp.StatusCode != 502 {
		t.Fatalf("strict https upstream status = %d body %q", resp.StatusCode, body)
	}
	rec := rig.lastRecord()
	if !rec.HasError() || !strings.Contains(*rec.Error, "certificate") {
		t.Fatalf("strict https upstream expected x509 error (not missing ServerName), got %+v", rec)
	}
	if _, drained, err := rig.p.ApplyNetworkConfig(true, httpsUpstream); err != nil || !drained {
		t.Fatalf("flip insecure for https upstream: %v %v", drained, err)
	}
	resp, _ = get(t, c, srv.URL+"/?marker=https-up-insecure")
	if resp.StatusCode != 200 {
		t.Fatalf("insecure https upstream status = %d", resp.StatusCode)
	}
}

func TestUpstreamValidationMessages(t *testing.T) {
	rig := newRig(t, nil)
	cases := []struct{ rawURL, want string }{
		{"socks4://127.0.0.1:1080", "unsupported upstream proxy scheme 'socks4': supported schemes are http://, https://, socks5://, and socks5h://"},
		{"socks5://127.0.0.1", "SOCKS5 upstream URL 'socks5://127.0.0.1' must include an explicit port"},
		{"127.0.0.1:3128", "upstream URL '127.0.0.1:3128' must include a scheme: supported schemes are http://, https://, socks5://, and socks5h://"},
		{"http://127.0.0.1:abc", "invalid upstream proxy URL 'http://127.0.0.1:abc'"},
		{"http://", "invalid upstream proxy URL 'http://'"},
	}
	for _, tc := range cases {
		_, _, err := rig.p.ApplyNetworkConfig(true, tc.rawURL)
		if err == nil || !errs.IsAnticipated(err) || !strings.HasPrefix(err.Error(), tc.want) {
			t.Fatalf("ApplyNetworkConfig(%q) = %v, want prefix %q", tc.rawURL, err, tc.want)
		}
	}
	if got := rig.p.Upstream(); got != "" {
		t.Fatalf("failed validation changed state: %q", got)
	}
	if _, _, err := rig.p.ApplyNetworkConfig(true, "http://user@127.0.0.1:3128"); err != nil {
		t.Fatalf("username-only upstream rejected: %v", err)
	}
}

func TestUpstreamChainPlainHTTPTraffic(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := testfix.ForwardProxy(t, logPath, "")
	rig := newRig(t, nil)
	closed, drained, err := rig.p.ApplyNetworkConfig(true, fp.Base())
	if err != nil {
		t.Fatal(err)
	}
	if !drained || closed != 0 {
		t.Fatalf("bad flip result closed=%d drained=%v", closed, drained)
	}
	c := proxyClient(t, rig.p.URL(), false)
	resp, _ := get(t, c, srv.URL+"/?marker=up-chain-http")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	decoded, _ := base64.StdEncoding.DecodeString(resp.Header.Get("X-Echo-Request"))
	if !strings.HasPrefix(string(decoded), "GET /?marker=up-chain-http ") {
		t.Fatalf("origin saw %q", decoded)
	}
	entries := fpLog(t, logPath)
	if !fpHas(entries, "request", "GET "+srv.URL+"/?marker=up-chain-http") {
		t.Fatalf("upstream did not see the absolute-form request: %v", entries)
	}
	if rec := rig.lastRecord(); rec.StatusCode == nil || *rec.StatusCode != 200 {
		t.Fatalf("bad record %+v", rec)
	}
	if got := rig.p.Upstream(); got != fp.Base() {
		t.Fatalf("Upstream() = %q", got)
	}
}

func TestUpstreamAuthChallengeAndStaleCredentialsDropped(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := testfix.ForwardProxy(t, logPath, "me:secret")
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), false)
	if _, _, err := rig.p.ApplyNetworkConfig(true, fp.Base()); err != nil {
		t.Fatal(err)
	}
	resp, _ := get(t, c, srv.URL+"/?marker=up-auth-missing")
	if resp.StatusCode != 407 {
		t.Fatalf("missing auth: status %d", resp.StatusCode)
	}
	if !fpHas(fpLog(t, logPath), "reject", "up-auth-missing") {
		t.Fatalf("upstream did not log the rejection: %v", fpLog(t, logPath))
	}
	authed := withCreds(fp.Base(), "me:secret")
	if _, drained, err := rig.p.ApplyNetworkConfig(true, authed); err != nil || !drained {
		t.Fatalf("auth flip: %v %v", drained, err)
	}
	if resp, _ = get(t, c, srv.URL+"/?marker=up-auth-ok"); resp.StatusCode != 200 {
		t.Fatalf("with auth: status %d", resp.StatusCode)
	}
	if got := rig.p.Upstream(); got != authed {
		t.Fatalf("Upstream() = %q", got)
	}
	if _, drained, err := rig.p.ApplyNetworkConfig(true, fp.Base()); err != nil || !drained {
		t.Fatalf("reset: %v %v", drained, err)
	}
	if resp, _ = get(t, c, srv.URL+"/?marker=up-auth-drop-stale"); resp.StatusCode != 407 {
		t.Fatalf("stale credentials were reused: status %d", resp.StatusCode)
	}
}

func TestUpstreamConnectTraversal(t *testing.T) {
	dyn := testfix.DynServer(t)
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := testfix.ForwardProxy(t, logPath, "")
	rig := newRig(t, nil)
	if _, _, err := rig.p.ApplyNetworkConfig(true, withCreds(fp.Base(), "me:secret")); err != nil {
		t.Fatal(err)
	}
	c := proxyClient(t, rig.p.URL(), true)
	resp, body := get(t, c, dyn.TLSBase()+"/?body=upstream-connect-ok")
	if resp.StatusCode != 200 || body != "upstream-connect-ok" {
		t.Fatalf("status %d body %q", resp.StatusCode, body)
	}
	if entries := fpLog(t, logPath); !fpHas(entries, "connect", "CONNECT 127.0.0.1:") {
		t.Fatalf("no CONNECT traversed the upstream: %v", entries)
	}
}

func TestClearUpstreamRestoresDirect(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := testfix.ForwardProxy(t, logPath, "")
	rig := newRig(t, nil)
	if _, _, err := rig.p.ApplyNetworkConfig(true, withCreds(fp.Base(), "me:secret")); err != nil {
		t.Fatal(err)
	}
	c := proxyClient(t, rig.p.URL(), false)
	if resp, _ := get(t, c, srv.URL+"/?marker=up-clear-a"); resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if n := len(fpLog(t, logPath)); n != 1 {
		t.Fatalf("upstream log has %d entries", n)
	}
	if _, drained, err := rig.p.ApplyNetworkConfig(true, ""); err != nil || !drained {
		t.Fatalf("clear result %v %v", drained, err)
	}
	if resp, _ := get(t, c, srv.URL+"/?marker=up-clear-b"); resp.StatusCode != 200 {
		t.Fatalf("status after clear %d", resp.StatusCode)
	}
	if n := len(fpLog(t, logPath)); n != 1 {
		t.Fatalf("cleared proxy still used the upstream: %d entries", n)
	}
	if got := rig.p.Upstream(); got != "" {
		t.Fatalf("state after clear %q", got)
	}
}

func TestFlipRetiresPooledOriginsWithoutDroppingActiveConnections(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), false)
	if resp, _ := get(t, c, srv.URL+"/?marker=retire-a"); resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	time.Sleep(100 * time.Millisecond)

	closed, changed, err := rig.p.ApplyNetworkConfig(false, "")
	if err != nil || !changed || closed != 0 {
		t.Fatalf("insecure flip on plain HTTP = %d %v %v, want 0 true nil", closed, changed, err)
	}

	wsSrv := startWSServer(t, false)
	wsConn, _ := wsDial(t, rig.p.URL(), wsSrv.URL+"?marker=ws-survive")
	defer wsConn.CloseNow()
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	if _, _, err := wsConn.Read(wsCtx); err != nil {
		t.Fatalf("ws hello 1: %v", err)
	}
	if _, _, err := wsConn.Read(wsCtx); err != nil {
		t.Fatalf("ws hello 2: %v", err)
	}

	inFlightEntered := make(chan struct{})
	releaseInFlight := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("slow") == "1" {
			close(inFlightEntered)
			<-releaseInFlight
		}
		w.WriteHeader(200)
		io.WriteString(w, "slow-ok")
	}))
	t.Cleanup(slowSrv.Close)

	slowClient := proxyClient(t, rig.p.URL(), false)
	inFlightDone := make(chan error, 1)
	go func() {
		resp, err := slowClient.Get(slowSrv.URL + "/?slow=1")
		if err != nil {
			inFlightDone <- err
			return
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != "slow-ok" {
			inFlightDone <- fmt.Errorf("status=%d body=%q", resp.StatusCode, body)
			return
		}
		inFlightDone <- nil
	}()
	<-inFlightEntered

	closed, changed, err = rig.p.ApplyNetworkConfig(true, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if !changed || closed < 1 {
		t.Fatalf("closed %d idle origins (changed=%v), want >= 1", closed, changed)
	}

	close(releaseInFlight)
	if err := <-inFlightDone; err != nil {
		t.Fatalf("in-flight request aborted across config update: %v", err)
	}

	if err := wsConn.Write(wsCtx, websocket.MessageText, []byte("after-flip")); err != nil {
		t.Fatalf("ws write after flip: %v", err)
	}
	if typ, data, err := wsConn.Read(wsCtx); err != nil || typ != websocket.MessageText || string(data) != "after-flip" {
		t.Fatalf("ws echo after flip: %v %q %v", typ, data, err)
	}

	for name, cl := range map[string]*http.Client{"idle": c, "post-inflight": slowClient} {
		target := srv.URL + "/?marker=retire-b-" + name
		if name == "post-inflight" {
			target = slowSrv.URL + "/?marker=retire-b-" + name
		}
		resp, err := cl.Get(target)
		if err != nil {
			t.Fatalf("%s get: %v", name, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 502 || !strings.Contains(string(body), "Connect call failed") {
			t.Fatalf("%s pooled origin survived flip: %d %q", name, resp.StatusCode, body)
		}
	}

	if _, _, err := rig.p.ApplyNetworkConfig(true, ""); err != nil {
		t.Fatal(err)
	}
	if resp, _ := get(t, c, srv.URL+"/?marker=retire-c"); resp.StatusCode != 200 {
		t.Fatalf("status after clear %d", resp.StatusCode)
	}
}

func TestPerListenerAttribution(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, nil)
	if !strings.HasPrefix(rig.p.URL(), "http://127.0.0.1:") {
		t.Fatalf("ambient URL %q", rig.p.URL())
	}
	get(t, proxyClient(t, rig.p.URL(), false), srv.URL+"/?marker=curl-only")
	browserURL, err := rig.p.Listen("abcde")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := rig.p.Listen("abcde"); err != nil || again != browserURL {
		t.Fatalf("Listen is not idempotent: %q %v", again, err)
	}
	other, err := rig.p.Listen("fghij")
	if err != nil || other == browserURL {
		t.Fatalf("second listener %q %v", other, err)
	}
	get(t, proxyClient(t, browserURL, false), srv.URL+"/?marker=alpha-one")
	get(t, proxyClient(t, other, false), srv.URL+"/?marker=beta-two")
	recs := rig.records()
	if r := recordByPath(recs, "/?marker=curl-only"); r.BrowserID != nil {
		t.Fatalf("ambient flow attributed: %+v", r)
	}
	if r := recordByPath(recs, "/?marker=alpha-one"); r.BrowserID == nil || *r.BrowserID != "abcde" {
		t.Fatalf("browser flow not attributed: %+v", r)
	}
	if r := recordByPath(recs, "/?marker=beta-two"); r.BrowserID == nil || *r.BrowserID != "fghij" {
		t.Fatalf("browser flow not attributed: %+v", r)
	}
	if err := rig.p.Unlisten(browserURL); err != nil {
		t.Fatal(err)
	}
	if err := rig.p.Unlisten(browserURL); !errs.IsAnticipated(err) {
		t.Fatalf("unlistening twice: %v", err)
	}
	if fresh, err := rig.p.Listen("abcde"); err != nil || fresh == browserURL {
		t.Fatalf("re-listen %q %v", fresh, err)
	}
}

func TestWebSocketCaptureBothDirections(t *testing.T) {
	for _, tlsServer := range []bool{true, false} {
		srv := startWSServer(t, tlsServer)
		rig := newRig(t, nil)
		conn, resp := wsDial(t, rig.p.URL(), srv.URL+"?marker=ws-e2e")
		if ext := resp.Header.Get("Sec-WebSocket-Extensions"); !strings.Contains(ext, "permessage-deflate") {
			t.Fatalf("proxy did not negotiate compression with the client: %q", ext)
		}
		if ext, _ := srv.extensions.Load().(string); !strings.Contains(ext, "permessage-deflate") {
			t.Fatalf("proxy did not negotiate compression with the server: %q", ext)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		typ, data, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageText || string(data) != "s2c-hello" {
			t.Fatalf("hello %v %q %v", typ, data, err)
		}
		if typ, data, err = conn.Read(ctx); err != nil || typ != websocket.MessageBinary || string(data) != "\x83\xa4\xff\x00" {
			t.Fatalf("binary hello %v %q %v", typ, data, err)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte("c2s-ping")); err != nil {
			t.Fatal(err)
		}
		if err := conn.Write(ctx, websocket.MessageBinary, []byte{0x00, 0x63, 0xff}); err != nil {
			t.Fatal(err)
		}
		if typ, data, err = conn.Read(ctx); err != nil || string(data) != "c2s-ping" {
			t.Fatalf("text echo %v %q %v", typ, data, err)
		}
		if typ, data, err = conn.Read(ctx); err != nil || typ != websocket.MessageBinary || string(data) != "\x00c\xff" {
			t.Fatalf("binary echo %v %q %v", typ, data, err)
		}
		if err := conn.Close(websocket.StatusNormalClosure, "done"); err != nil {
			t.Fatal(err)
		}
		rec := rig.lastRecord()
		if rec.Path != "/ws?marker=ws-e2e" || *rec.StatusCode != 101 || !rec.WS || rec.HasError() {
			t.Fatalf("bad ws record %+v", rec)
		}
		lines := waitSidecar(t, rig.dataDir, rec.ID)
		var servers, clients [][2]string
		var close map[string]any
		for _, l := range lines {
			switch l["type"] {
			case "close":
				close = l
			default:
				pair := [2]string{l["opcode"].(string), l["content"].(string)}
				if l["from"] == "client" {
					clients = append(clients, pair)
				} else {
					servers = append(servers, pair)
				}
				if l["ts"].(float64) <= 0 {
					t.Fatalf("bad ts %v", l)
				}
			}
		}
		bin := func(b ...byte) string { return flowstore.Latin1Decode(b) }
		wantServers := [][2]string{{"text", "s2c-hello"}, {"binary", bin(0x83, 0xa4, 0xff, 0x00)}, {"text", "c2s-ping"}, {"binary", bin(0x00, 0x63, 0xff)}}
		if fmt.Sprint(servers) != fmt.Sprint(wantServers) {
			t.Fatalf("server messages %q", servers)
		}
		if fmt.Sprint(clients) != fmt.Sprint([][2]string{{"text", "c2s-ping"}, {"binary", bin(0x00, 0x63, 0xff)}}) {
			t.Fatalf("client messages %q", clients)
		}
		if close == nil || close["code"] != float64(1000) || close["reason"] != "done" || close["closed_by_client"] != true {
			t.Fatalf("bad close record %v", close)
		}
		if lines[len(lines)-1]["type"] != "close" {
			t.Fatalf("close record is not last: %v", lines)
		}
	}
}

type observingChain struct {
	mu   sync.Mutex
	seen []exchange.WSMessage
}

func (o *observingChain) Request(*exchange.Exchange) error  { return nil }
func (o *observingChain) Response(*exchange.Exchange) error { return nil }
func (o *observingChain) WSMessage(_ *exchange.Exchange, msg exchange.WSMessage) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seen = append(o.seen, msg)
	return nil
}

func TestWebSocketHookObservesEveryMessage(t *testing.T) {
	srv := startWSServer(t, true)
	chain := &observingChain{}
	rig := newRig(t, chain)
	conn, _ := wsDial(t, rig.p.URL(), srv.URL)
	ctx := context.Background()
	for range 2 {
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte("c2s-ping")); err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte{0x00, 0x63, 0xff}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
	}
	conn.Close(websocket.StatusNormalClosure, "")
	rec := rig.lastRecord()
	lines := waitSidecar(t, rig.dataDir, rec.ID)
	chain.mu.Lock()
	defer chain.mu.Unlock()
	var got []exchange.WSMessage
	for _, m := range chain.seen {
		got = append(got, exchange.WSMessage{From: m.From, Opcode: m.Opcode, Content: m.Content})
	}
	bin := flowstore.Latin1Decode([]byte{0x00, 0x63, 0xff})
	want := []exchange.WSMessage{
		{From: "server", Opcode: "text", Content: "s2c-hello"},
		{From: "server", Opcode: "binary", Content: flowstore.Latin1Decode([]byte{0x83, 0xa4, 0xff, 0x00})},
		{From: "client", Opcode: "text", Content: "c2s-ping"},
		{From: "client", Opcode: "binary", Content: bin},
		{From: "server", Opcode: "text", Content: "c2s-ping"},
		{From: "server", Opcode: "binary", Content: bin},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("hook saw %q", got)
	}
	if len(lines) != 7 {
		t.Fatalf("sidecar has %d lines", len(lines))
	}
}

func TestScriptMutationsLeaveCapturesPristine(t *testing.T) {
	mgr := proxyscript.NewManager()
	script := `
function request(flow) {
  flow.request.headers.add("x-odda-injected", "upstream");
  flow.request.headers.set("x-odda-text", flow.request.text);
  flow.metadata.seen = flow.browserId === null ? "ambient" : flow.browserId;
  flow.request.url.query = {rewritten: "1"};
}
function response(flow) {
  flow.response.headers.set("x-odda-echo", flow.request.headers.get("x-odda-injected"));
  flow.response.headers.set("x-odda-meta", flow.metadata.seen);
  flow.response.text = flow.response.text + "-rewritten";
}
`
	if _, err := mgr.Install(t.TempDir(), "mutate", script, false); err != nil {
		t.Fatal(err)
	}
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, mgr)
	browserURL, _ := rig.p.Listen("mutat")
	c := proxyClient(t, browserURL, false)
	resp, err := c.Post(srv.URL+"/p?orig=1", "text/plain", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	echo := decodeEcho(t, strings.TrimSuffix(string(body), "-rewritten"))
	hdrs := echo["headers"].(map[string]any)
	if fmt.Sprint(hdrs["x-odda-injected"]) != "[upstream]" || fmt.Sprint(hdrs["x-odda-text"]) != "[hello]" || echo["body"] != "hello" {
		t.Fatalf("origin saw %v", echo)
	}
	if got, _ := base64.StdEncoding.DecodeString(resp.Header.Get("X-Echo-Request")); string(got) != "POST /p?rewritten=1 "+addrOf(t, srv.URL) {
		t.Fatalf("origin saw request %q", got)
	}
	if resp.Header.Get("X-Odda-Echo") != "upstream" || resp.Header.Get("X-Odda-Meta") != "mutat" || !strings.HasSuffix(string(body), "-rewritten") {
		t.Fatalf("client saw %q %q %q", resp.Header.Get("X-Odda-Echo"), resp.Header.Get("X-Odda-Meta"), body)
	}
	rec := rig.lastRecord()
	if req := rig.readFile(rec.ID, "request"); strings.Contains(strings.ToLower(req), "x-odda-injected") || !strings.HasPrefix(req, "POST /p?orig=1 HTTP/1.1\r\n") || rec.Path != "/p?orig=1" {
		t.Fatalf("captured request was mutated: %q", req)
	}
	if rh := rig.readFile(rec.ID, "response_headers"); strings.Contains(strings.ToLower(rh), "x-odda-echo") || strings.Contains(strings.ToLower(rh), "x-odda-meta") {
		t.Fatalf("captured response was mutated: %q", rh)
	}
	if stored := decodeEcho(t, rig.readFile(rec.ID, "response_body.json")); stored["body"] != "hello" {
		t.Fatalf("captured body was mutated: %v", stored)
	}
}

func TestScriptRespondAndError(t *testing.T) {
	mgr := proxyscript.NewManager()
	script := `
function request(flow) {
  if (flow.request.url.path == "/block") {
    flow.respond(200, {"content-type": "text/plain", "x-src": "script"}, "answered locally");
  } else if (flow.request.url.path == "/kill") {
    flow.error = "killed by script";
  }
}
`
	mgr.Install(t.TempDir(), "gate", script, false)
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, mgr)
	c := proxyClient(t, rig.p.URL(), false)
	resp, body := get(t, c, srv.URL+"/block")
	if resp.StatusCode != 200 || body != "answered locally" || resp.Header.Get("X-Src") != "script" {
		t.Fatalf("respond: %d %q %q", resp.StatusCode, body, resp.Header.Get("X-Src"))
	}
	resp, body = get(t, c, srv.URL+"/kill")
	if resp.StatusCode != 502 || !strings.Contains(body, "killed by script") {
		t.Fatalf("error: %d %q", resp.StatusCode, body)
	}
	recs := rig.records()
	if r := recordByPath(recs, "/kill"); r.Error == nil || *r.Error != "killed by script" || r.StatusCode != nil {
		t.Fatalf("kill record %+v", r)
	}
	if r := recordByPath(recs, "/block"); r.StatusCode == nil || *r.StatusCode != 200 {
		t.Fatalf("respond record %+v", r)
	}
	if !strings.Contains(rig.readFile(recordByPath(recs, "/block").ID, "response_body.txt"), "answered locally") {
		t.Fatal("synthesized response not captured")
	}
}

func TestHookThrowAndTimeoutAreContained(t *testing.T) {
	mgr := proxyscript.NewManager()
	script := `
function request(flow) {
  if (flow.request.url.path == "/spin") { while (true) {} }
}
function response(flow) {
  if (flow.response.statusCode == 200) { throw new Error("ps-boom"); }
  flow.response.headers.set("x-after", "yes");
}
`
	mgr.Install(t.TempDir(), "raiser", script, false)
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, mgr)
	c := proxyClient(t, rig.p.URL(), false)
	resp, body := get(t, c, srv.URL+"/?marker=ps-boom")
	if resp.StatusCode != 200 || !strings.Contains(body, `"body":""`) || resp.Header.Get("X-After") != "" {
		t.Fatalf("throwing hook changed the exchange: %d %q %q", resp.StatusCode, body, resp.Header.Get("X-After"))
	}
	start := time.Now()
	resp, _ = get(t, c, srv.URL+"/spin")
	if resp.StatusCode != 200 || time.Since(start) < 4*time.Second {
		t.Fatalf("hook timeout: status %d after %s", resp.StatusCode, time.Since(start))
	}
	if !strings.Contains(rig.logs.String(), "ps-boom") || !strings.Contains(rig.logs.String(), "exceeded") {
		t.Fatalf("hook failures not logged: %s", rig.logs.String())
	}
	resp, _ = get(t, c, srv.URL+"/?marker=ps-after")
	if resp.StatusCode != 200 {
		t.Fatalf("proxy did not survive: %d", resp.StatusCode)
	}
}

func TestCARootHoldsGeneratedCA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	dataDir := t.TempDir()
	w := flowstore.NewWriter(dataDir)
	w.Init()
	p, err := New(Options{Capture: flowstore.NewCapture(w), CARoot: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if got, want := p.CACertPath(), filepath.Join(dir, "ca.crt"); got != want {
		t.Fatalf("CACertPath() = %q, want %q", got, want)
	}
	crtPEM, err := os.ReadFile(p.CACertPath())
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(crtPEM)
	cert, err := x509.ParseCertificate(block.Bytes)
	assertP384 := func(label string, pub any) {
		t.Helper()
		ec, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			t.Fatalf("%s key = %T, want ECDSA P-384", label, pub)
		}
		if ec.Curve != elliptic.P384() {
			t.Fatalf("%s curve = %s, want P-384", label, ec.Curve.Params().Name)
		}
	}
	if err != nil || !cert.IsCA {
		t.Fatalf("ca.crt: %v", err)
	}
	assertP384("ca.crt", cert.PublicKey)
	if kb, _ := pem.Decode(keyPEM); kb == nil || kb.Type != "PRIVATE KEY" {
		t.Fatalf("ca.key: %q", keyPEM)
	}
	again, err := New(Options{Capture: flowstore.NewCapture(w), CARoot: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if string(again.ca.ca.Raw) != string(cert.Raw) {
		t.Fatal("second boot regenerated the CA")
	}
	leaf, err := p.ca.leafFor("example.test")
	if err != nil || len(leaf.Certificate) != 2 {
		t.Fatalf("leaf: %v", err)
	}
	assertP384("leaf", leaf.Leaf.PublicKey)
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: x509.NewCertPool()}); err == nil {
		t.Fatal("leaf verified without the CA")
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: pool}); err != nil {
		t.Fatalf("leaf does not chain to the CA: %v", err)
	}
}

func TestProxyScriptHotReloadWhileTrafficFlows(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, proxyscript.NewManager())
	c := proxyClient(t, rig.p.URL(), false)
	if _, err := rig.p.InstallScript(rig.dataDir, "s", "function request(flow) { flow.request.headers.add(\"X-Dump\", \"v0\"); }"); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	var bad atomic.Int64
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				r, err := c.Get(srv.URL + "/hot?marker=hotreload")
				if err != nil {
					bad.Add(1)
					continue
				}
				_, _ = io.Copy(io.Discard, r.Body)
				r.Body.Close()
				if r.StatusCode != http.StatusOK {
					bad.Add(1)
				}
			}
		}()
	}
	halt := func(err error) {
		stop.Store(true)
		wg.Wait()
		t.Fatal(err)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for i := 0; time.Now().Before(deadline); i++ {
		var err error
		if i%3 == 2 {
			_, err = rig.p.RemoveScript(rig.dataDir, "s")
		} else {
			_, err = rig.p.InstallScript(rig.dataDir, "s", fmt.Sprintf("function request(flow) { flow.request.headers.add(\"X-Dump\", \"v%d\"); }", i))
		}
		if err != nil {
			halt(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	if n := bad.Load(); n != 0 {
		t.Fatalf("%d of the requests during the reloads failed", n)
	}
	if r, body := get(t, c, srv.URL+"/after?marker=hotreload-after"); r.StatusCode != http.StatusOK || r.Header.Get("X-Echo-Request") == "" {
		t.Fatalf("after the reloads: %d %q", r.StatusCode, body)
	}
}

func TestProxyScriptDelegation(t *testing.T) {
	bare := newRig(t, nil)
	if _, err := bare.p.InstallScript(t.TempDir(), "x", "function request(flow) {}"); !errs.IsAnticipated(err) {
		t.Fatalf("InstallScript without a manager: %v", err)
	}
	if list := bare.p.ListScripts(t.TempDir()); len(list) != 0 {
		t.Fatalf("ListScripts without a manager: %v", list)
	}
	if _, err := bare.p.RemoveScript(t.TempDir(), "x"); !errs.IsAnticipated(err) {
		t.Fatalf("RemoveScript without a manager: %v", err)
	}
	rig := newRig(t, proxyscript.NewManager())
	dataDir := t.TempDir()
	src := "function response(flow) { flow.response.headers.set('x-delegated', 'yes'); }\n"
	r, err := rig.p.InstallScript(dataDir, "delegated", src)
	if err != nil || r["name"] != "delegated" || r["size"] != len(src) {
		t.Fatalf("InstallScript %v %v", r, err)
	}
	if list := rig.p.ListScripts(dataDir); len(list) != 1 || list[0]["name"] != "delegated" {
		t.Fatalf("ListScripts %v", list)
	}
	srv := startPlainServer(t, echoHandler{})
	resp, _ := get(t, proxyClient(t, rig.p.URL(), false), srv.URL+"/")
	if resp.Header.Get("X-Delegated") != "yes" {
		t.Fatal("installed script is not live")
	}
	if r, err := rig.p.RemoveScript(dataDir, "delegated"); err != nil || r["removed"] != true {
		t.Fatalf("RemoveScript %v %v", r, err)
	}
	resp, _ = get(t, proxyClient(t, rig.p.URL(), false), srv.URL+"/")
	if resp.Header.Get("X-Delegated") != "" {
		t.Fatal("removed script still fires")
	}
}

func TestCloseStopsListeners(t *testing.T) {
	rig := newRig(t, nil)
	browserURL, _ := rig.p.Listen("close")
	if err := rig.p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.p.Listen("later"); !errs.IsAnticipated(err) {
		t.Fatalf("Listen after Close: %v", err)
	}
	for _, u := range []string{rig.p.URL(), browserURL} {
		if _, err := net.Dial("tcp", addrOf(t, u)); err == nil {
			t.Fatalf("listener %s still accepting", u)
		}
	}
}

func TestH2LargeBodiesFlowBothDirections(t *testing.T) {
	srv := startTLSH2Server(t, echoHandler{})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), true)
	payload := strings.Repeat("0123456789abcdef", 24<<10)
	resp, err := c.Post(srv.URL+"/big?x=1", "application/octet-stream", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Proto != "HTTP/2.0" || resp.StatusCode != 200 || decodeEcho(t, string(body))["body"] != payload {
		t.Fatalf("%s %d body %d bytes", resp.Proto, resp.StatusCode, len(body))
	}
	rec := rig.lastRecord()
	if rb := rig.readFile(rec.ID, "response_body.json"); len(rb) != len(body) {
		t.Fatalf("captured %d of %d bytes", len(rb), len(body))
	}
	if req := rig.readFile(rec.ID, "request"); !strings.HasSuffix(req, payload) {
		t.Fatalf("captured request body truncated (%d bytes)", len(req))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := c.Post(srv.URL+"/parallel", "text/plain", strings.NewReader(payload))
			if err != nil {
				errs <- err
				return
			}
			_, err = io.Copy(io.Discard, r.Body)
			r.Body.Close()
			errs <- err
		}()
	}
	r, err := c.Post(srv.URL+"/again", "text/plain", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	recs := waitRecords(t, rig, 6)
	if n := len(recs); n != 6 {
		t.Fatalf("%d records", n)
	}
	for _, rec := range recs {
		if rec.StatusCode == nil || *rec.StatusCode != 200 || rec.HasError() {
			t.Fatalf("record %+v", rec)
		}
	}
}

func TestNonASCIIHeaderValuesCrossTheWireIntact(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), false)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/?note=héllo", nil)
	req.Header.Set("X-Note", "héllo wörld")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := decodeEcho(t, string(body))["headers"].(map[string]any)["x-note"]; fmt.Sprint(got) != "[héllo wörld]" {
		t.Fatalf("origin saw %v", got)
	}
	if req := rig.readFile(rig.lastRecord().ID, "request"); !strings.Contains(req, "X-Note: h?llo w?rld\r\n") {
		t.Fatalf("capture must ASCII-replace like the Python files: %q", req)
	}
}

func TestWebSocketRegistryInjectBypassHooksAndClose(t *testing.T) {
	srv := startWSServer(t, true)
	chain := &observingChain{}
	dataDir := t.TempDir()
	w := flowstore.NewWriter(dataDir)
	w.Init()
	reg := ws.New(w)
	t.Cleanup(reg.Close)
	p, err := New(Options{Capture: flowstore.NewCapture(w), Chain: chain, CARoot: t.TempDir(), WS: reg, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	browserProxy, err := p.Listen("abcde")
	if err != nil {
		t.Fatal(err)
	}
	conn, _ := wsDial(t, browserProxy, srv.URL+"?marker=inject-test")
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for range 2 {
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
	}

	var list []map[string]any
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list = reg.List()
		if len(list) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(list) != 1 || list[0]["kind"] != ws.KindProxied || list[0]["browser_id"] != "abcde" {
		t.Fatalf("list %v", list)
	}
	flowID := list[0]["flow_id"].(string)

	if _, err := reg.Send(ctx, flowID, "text", []byte("injected-msg")); err != nil {
		t.Fatal(err)
	}
	typ, data, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(data) != "injected-msg" {
		t.Fatalf("echo %v %q %v", typ, data, err)
	}

	if _, err := reg.CloseSocket(ctx, flowID, 4002, "cut"); err != nil {
		t.Fatal(err)
	}
	if len(reg.List()) != 0 {
		t.Fatalf("expected empty list after close, got %v", reg.List())
	}
	_, _, readErr := conn.Read(ctx)
	if websocket.CloseStatus(readErr) != 4002 {
		t.Fatalf("browser saw close status %v (%v)", websocket.CloseStatus(readErr), readErr)
	}

	lines := waitSidecar(t, dataDir, flowID)
	var sawInjected bool
	for _, l := range lines {
		if l["from"] == "client" && l["content"] == "injected-msg" && l["injected"] == true {
			sawInjected = true
		}
	}
	if !sawInjected {
		t.Fatalf("missing injected sidecar line: %v", lines)
	}
	last := lines[len(lines)-1]
	if last["type"] != "close" || last["code"] != float64(4002) || last["reason"] != "cut" || last["closed_by_client"] != true {
		t.Fatalf("close line %v", last)
	}

	chain.mu.Lock()
	defer chain.mu.Unlock()
	for _, m := range chain.seen {
		if m.From == "client" && m.Content == "injected-msg" {
			t.Fatalf("websocket_message hook unexpectedly fired on injected message: %+v", m)
		}
	}
}

func startSNIRequiringServer(t *testing.T, wantSNI string, h http.Handler) (*httptest.Server, *atomic.Value) {
	t.Helper()
	var saw atomic.Value
	ca, err := loadAuthority(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.leafFor(wantSNI)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(h)
	s.EnableHTTP2 = true
	s.TLS = &tls.Config{
		NextProtos: []string{"h2", "http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			saw.Store(hello.ServerName)
			if hello.ServerName != wantSNI {
				return nil, fmt.Errorf("unexpected SNI %q, want %q", hello.ServerName, wantSNI)
			}
			return cert, nil
		},
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s, &saw
}

func connectTLSTunnel(t *testing.T, proxyURL, target, sni string, protos ...string) *tls.Conn {
	t.Helper()
	raw, br := connectTunnel(t, proxyURL, target)
	inner := tls.Client(&bufferedConn{Conn: raw, r: br}, &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         sni,
		NextProtos:         protos,
	})
	if err := inner.Handshake(); err != nil {
		t.Fatalf("TLS handshake failed: %v", err)
	}
	return inner
}

type requestFuncChain struct {
	fn func(*exchange.Exchange) error
}

func (c requestFuncChain) Request(ex *exchange.Exchange) error                    { return c.fn(ex) }
func (c requestFuncChain) Response(*exchange.Exchange) error                      { return nil }
func (c requestFuncChain) WSMessage(*exchange.Exchange, exchange.WSMessage) error { return nil }

func TestConnectIPUsesClientSNIForOriginAndCapture(t *testing.T) {
	const wantSNI = "sni.example.test"
	srv, sawSNI := startSNIRequiringServer(t, wantSNI, echoHandler{})
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	target := "127.0.0.1:" + strconv.Itoa(port)
	rig := newRig(t, nil)

	for _, proto := range []string{"http/1.1", "h2"} {
		t.Run(proto, func(t *testing.T) {
			sawSNI.Store("")
			inner := connectTLSTunnel(t, rig.p.URL(), target, wantSNI, proto)
			if err := inner.ConnectionState().PeerCertificates[0].VerifyHostname(wantSNI); err != nil {
				t.Fatalf("leaf cert does not match %q: %v", wantSNI, err)
			}
			if got, _ := sawSNI.Load().(string); got != wantSNI {
				t.Fatalf("origin saw SNI %q, want %q", got, wantSNI)
			}
			if proto == "http/1.1" {
				if _, err := io.WriteString(inner, "GET /via-ip-h1 HTTP/1.1\r\nHost: "+wantSNI+"\r\nConnection: close\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(bufio.NewReader(inner), nil)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Fatalf("status %d %q", resp.StatusCode, body)
				}
				if got := decodeEcho(t, string(body))["host"]; got != wantSNI {
					t.Fatalf("origin saw Host %v, want %q", got, wantSNI)
				}
			} else {
				tr := &http2.Transport{}
				cc, err := tr.NewClientConn(inner)
				if err != nil {
					t.Fatal(err)
				}
				req, _ := http.NewRequest(http.MethodGet, "https://"+wantSNI+":"+strconv.Itoa(port)+"/via-ip-h2", nil)
				resp, err := cc.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Fatalf("status %d %q", resp.StatusCode, body)
				}
				if got, _ := decodeEcho(t, string(body))["host"].(string); !strings.HasPrefix(got, wantSNI) {
					t.Fatalf("origin saw authority %q, want prefix %q", got, wantSNI)
				}
			}
			rec := rig.lastRecord()
			if rec.Scheme != "https" || rec.Host != wantSNI || rec.Port != port || rec.StatusCode == nil || *rec.StatusCode != 200 {
				t.Fatalf("record %+v", rec)
			}
		})
	}
}

func TestConnectIPPlainHTTPUsesHostHeaderForCapture(t *testing.T) {
	const wantHost = "vhost.example.test"
	srv := startPlainServer(t, echoHandler{})
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	target := "127.0.0.1:" + strconv.Itoa(port)
	rig := newRig(t, nil)

	raw, br := connectTunnel(t, rig.p.URL(), target)
	if _, err := io.WriteString(raw, "GET /plain-ip HTTP/1.1\r\nHost: "+wantHost+"\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %q", resp.StatusCode, body)
	}
	if got := decodeEcho(t, string(body))["host"]; got != wantHost {
		t.Fatalf("origin saw Host %v, want %q", got, wantHost)
	}
	rec := rig.lastRecord()
	if rec.Scheme != "http" || rec.Host != wantHost || rec.Port != port || rec.StatusCode == nil || *rec.StatusCode != 200 {
		t.Fatalf("record %+v", rec)
	}
}

func TestConnectIPWebSocketUsesSNIAndDialsIP(t *testing.T) {
	const wantSNI = "ws-sni.example.test"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.Write(r.Context(), websocket.MessageText, []byte("hello-sni-ws"))
	})
	srv, sawSNI := startSNIRequiringServer(t, wantSNI, h)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	target := "127.0.0.1:" + strconv.Itoa(port)
	rig := newRig(t, nil)

	inner := connectTLSTunnel(t, rig.p.URL(), target, wantSNI, "http/1.1")
	wsReq := "GET /ws HTTP/1.1\r\nHost: " + wantSNI + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := io.WriteString(inner, wsReq); err != nil {
		t.Fatal(err)
	}
	ibr := bufio.NewReader(inner)
	if head, err := readHeadBytes(ibr); err != nil || !strings.HasPrefix(string(head), "HTTP/1.1 101 ") {
		t.Fatalf("WS upgrade answered %q (%v)", head, err)
	}
	op, payload := readWSFrame(ibr)
	if op != 1 || string(payload) != "hello-sni-ws" {
		t.Fatalf("WS frame op=%d payload=%q", op, payload)
	}
	inner.Close()
	if got, _ := sawSNI.Load().(string); got != wantSNI {
		t.Fatalf("origin saw SNI %q, want %q", got, wantSNI)
	}
	recs := waitRecords(t, rig, 1)
	rec := recs[len(recs)-1]
	if rec.Scheme != "https" || rec.Host != wantSNI || rec.Port != port || !rec.WS {
		t.Fatalf("record %+v", rec)
	}
}

func TestConnectIPReconnectPreservesSNI(t *testing.T) {
	const wantSNI = "reconnect-sni.example.test"
	var handshakes atomic.Int32
	ca, err := loadAuthority(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.leafFor(wantSNI)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		fmt.Fprintf(hj, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(r.URL.Path), r.URL.Path)
		hj.Close()
	}))
	srv.TLS = &tls.Config{
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.ServerName != wantSNI {
				return nil, fmt.Errorf("unexpected SNI %q", hello.ServerName)
			}
			handshakes.Add(1)
			return cert, nil
		},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	target := "127.0.0.1:" + strconv.Itoa(port)
	rig := newRig(t, nil)

	inner := connectTLSTunnel(t, rig.p.URL(), target, wantSNI, "http/1.1")
	ibr := bufio.NewReader(inner)
	for _, path := range []string{"/first", "/second"} {
		if _, err := io.WriteString(inner, "GET "+path+" HTTP/1.1\r\nHost: "+wantSNI+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(ibr, nil)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != path {
			t.Fatalf("%s: %d %q", path, resp.StatusCode, body)
		}
	}
	if n := handshakes.Load(); n < 2 {
		t.Fatalf("expected reconnect handshake with SNI, got %d handshakes", n)
	}
}

func TestConnectIPHookRewriteHostDoesNotReuseTunnelOrigin(t *testing.T) {
	const wantSNI = "orig-sni.example.test"
	origSrv, _ := startSNIRequiringServer(t, wantSNI, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "origin")
	}))
	altSrv := startTLSH1Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "rewritten")
	}))
	origPort := origSrv.Listener.Addr().(*net.TCPAddr).Port
	altPort := altSrv.Listener.Addr().(*net.TCPAddr).Port
	chain := requestFuncChain{fn: func(ex *exchange.Exchange) error {
		ex.Request.Host = "127.0.0.1"
		ex.Request.Port = altPort
		return nil
	}}
	rig := newRig(t, chain)

	inner := connectTLSTunnel(t, rig.p.URL(), "127.0.0.1:"+strconv.Itoa(origPort), wantSNI, "http/1.1")
	if _, err := io.WriteString(inner, "GET /reroute HTTP/1.1\r\nHost: "+wantSNI+"\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(inner), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "rewritten" {
		t.Fatalf("got %d %q, want 200 \"rewritten\"", resp.StatusCode, body)
	}
	rec := rig.lastRecord()
	if rec.Host != wantSNI || rec.Port != origPort {
		t.Fatalf("capture should stay pristine (%s:%d), got %+v", wantSNI, origPort, rec)
	}
}

func TestConnectIPClientDropMidClientHelloWritesNoFlow(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	rig := newRig(t, nil)

	raw, _ := connectTunnel(t, rig.p.URL(), "127.0.0.1:"+strconv.Itoa(port))
	if _, err := raw.Write([]byte{0x16, 0x03, 0x01, 0x00, 0x40, 0x01}); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	time.Sleep(150 * time.Millisecond)
	if recs := rig.records(); len(recs) != 0 {
		t.Fatalf("truncated ClientHello wrote flows: %+v", recs)
	}
}

func TestEmptyChunkedRedirectTerminatesOnKeepAlive(t *testing.T) {
	addr, _ := startScriptedOrigin(t, func(n int, c net.Conn) {
		if n == 1 {
			_, _ = io.WriteString(c, "HTTP/1.1 302 Found\r\nLocation: /next\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n")
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nok\r\n0\r\n\r\n")
	})
	rig := newRig(t, nil)
	conn := rawDial(t, addrOf(t, rig.p.URL()))
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	br := bufio.NewReader(conn)

	if _, err := io.WriteString(conn, fmt.Sprintf("GET http://%s/start HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr)); err != nil {
		t.Fatal(err)
	}
	resp1, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatalf("read 302 response: %v", err)
	}
	body1, err := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if err != nil {
		t.Fatalf("read empty chunked 302 body: %v", err)
	}
	if resp1.StatusCode != 302 || resp1.Header.Get("Location") != "/next" || len(body1) != 0 {
		t.Fatalf("resp1 = %d loc=%q body=%q", resp1.StatusCode, resp1.Header.Get("Location"), body1)
	}

	if _, err := io.WriteString(conn, fmt.Sprintf("GET http://%s/next HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", addr, addr)); err != nil {
		t.Fatal(err)
	}
	resp2, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		t.Fatalf("read second keep-alive response: %v", err)
	}
	body2, err := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if err != nil {
		t.Fatalf("read second body: %v", err)
	}
	if resp2.StatusCode != 200 || string(body2) != "ok" {
		t.Fatalf("resp2 = %d body=%q", resp2.StatusCode, body2)
	}
}

func TestOriginRetirementEdgeCases(t *testing.T) {
	rig := newRig(t, nil)
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	cc := rig.p.track(c1, rig.p.ambient)
	defer func() {
		rig.p.removeConn(cc)
		cc.close()
	}()

	ot := originTarget{scheme: "http", dialHost: "127.0.0.1", port: 1}
	o1Left, o1Right := net.Pipe()
	defer o1Right.Close()
	var o1 *h1Origin
	o1 = newH1Origin(rig.p, rig.p.networkConfig(), nil, ot, false, func() { cc.dropDetached(o1) })
	o1.conn.Store(connRef{o1Left})
	o1.br = bufio.NewReader(o1Left)
	if state := cc.setOrigin(ot.poolKey(), o1); state != poolStored {
		t.Fatalf("setOrigin o1 = %v", state)
	}

	o2Left, o2Right := net.Pipe()
	defer o2Right.Close()
	var o2 *h1Origin
	o2 = newH1Origin(rig.p, rig.p.networkConfig(), nil, ot, false, func() { cc.dropDetached(o2) })
	o2.conn.Store(connRef{o2Left})
	o2.br = bufio.NewReader(o2Left)
	if state := cc.setOrigin(ot.poolKey(), o2); state != poolStored {
		t.Fatalf("setOrigin o2 = %v", state)
	}
	if !o1.isRetired() {
		t.Fatal("overwritten origin was not retired")
	}
	if _, err := o1Right.Write([]byte("x")); err == nil {
		t.Fatal("overwritten idle origin socket was not closed")
	}
	cc.mu.Lock()
	detachedLen := len(cc.detached)
	cc.mu.Unlock()
	if detachedLen != 0 {
		t.Fatalf("detached leaked after overwriting idle origin: %d", detachedLen)
	}

	if cc.detachOrigin(ot.poolKey(), o1) {
		t.Fatal("detachOrigin succeeded for already-evicted origin")
	}
	if !cc.detachOrigin(ot.poolKey(), o2) {
		t.Fatal("detachOrigin failed for pooled origin")
	}
	cc.reattachOrClose(ot.poolKey(), o2)
	cc.mu.Lock()
	repooled := cc.pool[ot.poolKey()] == o2 && len(cc.detached) == 0
	cc.mu.Unlock()
	if !repooled {
		t.Fatal("reattachOrClose did not return fresh origin to pool")
	}

	o3 := newH1Origin(rig.p, rig.p.networkConfig(), nil, ot, false, nil)
	o3.retire()
	if err := o3.dial(context.Background()); !errors.Is(err, errOriginRetired) {
		t.Fatalf("retired h1Origin.dial = %v, want errOriginRetired", err)
	}

	h2 := newH2Origin(rig.p, rig.p.networkConfig(), originTarget{scheme: "https", dialHost: "127.0.0.1", port: 1}, nil, "", nil)
	fallback := newH1Origin(rig.p, rig.p.networkConfig(), nil, ot, true, nil)
	h2.h1 = fallback
	h2.h1Ptr.Store(fallback)
	h2.retire()
	if !fallback.isRetired() {
		t.Fatal("h2Origin.retire did not retire fallback h1Origin")
	}
	if _, _, err := h2.connect(context.Background()); !errors.Is(err, errOriginRetired) {
		t.Fatalf("retired h2Origin.connect = %v, want errOriginRetired", err)
	}
}

type countingChain struct {
	requests  atomic.Int32
	responses atomic.Int32
}

func (c *countingChain) Request(*exchange.Exchange) error                       { c.requests.Add(1); return nil }
func (c *countingChain) Response(*exchange.Exchange) error                      { c.responses.Add(1); return nil }
func (c *countingChain) WSMessage(*exchange.Exchange, exchange.WSMessage) error { return nil }

func TestIgnoreHostsHTTPSPassthroughByHostAndSNI(t *testing.T) {
	srv := startTLSH2Server(t, echoHandler{})
	originCert := srv.Certificate()
	chain := &countingChain{}
	rig := newRigWithOptions(t, Options{Chain: chain, Insecure: true, IgnoreHosts: []string{"127.0.0.1"}})
	c := proxyClient(t, rig.p.URL(), true)

	resp, err := c.Post(srv.URL+"/direct-ip", "text/plain", strings.NewReader("direct-ip"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || decodeEcho(t, string(body))["body"] != "direct-ip" {
		t.Fatalf("passthrough status=%d body=%s", resp.StatusCode, body)
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 || string(resp.TLS.PeerCertificates[0].Raw) != string(originCert.Raw) {
		t.Fatalf("HTTPS passthrough must present origin cert directly without MITM")
	}
	if recs := rig.records(); len(recs) != 0 {
		t.Fatalf("ignored HTTPS host recorded flows: %+v", recs)
	}
	if chain.requests.Load() != 0 || chain.responses.Load() != 0 {
		t.Fatalf("proxy scripts ran on ignored HTTPS host: req=%d resp=%d", chain.requests.Load(), chain.responses.Load())
	}

	if changed, err := rig.p.SetIgnoreHosts([]string{"*.gvt1.com"}); err != nil || !changed {
		t.Fatalf("SetIgnoreHosts = %v, %v", changed, err)
	}
	u, _ := url.Parse(rig.p.URL())
	sniClient := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(u),
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true,
				ServerName:         "edgedl.me.gvt1.com",
			},
			ForceAttemptHTTP2: true,
		},
		Timeout: 15 * time.Second,
	}
	defer sniClient.CloseIdleConnections()
	resp, err = sniClient.Post(srv.URL+"/via-sni", "text/plain", strings.NewReader("via-sni"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || decodeEcho(t, string(body))["body"] != "via-sni" {
		t.Fatalf("SNI passthrough status=%d body=%s", resp.StatusCode, body)
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 || string(resp.TLS.PeerCertificates[0].Raw) != string(originCert.Raw) {
		t.Fatalf("IP-literal CONNECT with ignored SNI must passthrough without MITM")
	}
	if recs := rig.records(); len(recs) != 0 {
		t.Fatalf("ignored SNI recorded flows: %+v", recs)
	}

	if changed, err := rig.p.SetIgnoreHosts([]string{}); err != nil || !changed {
		t.Fatalf("clear SetIgnoreHosts = %v, %v", changed, err)
	}
	c2 := proxyClient(t, rig.p.URL(), true)
	resp, err = c2.Get(srv.URL + "/captured-after-clear")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 || string(resp.TLS.PeerCertificates[0].Raw) == string(originCert.Raw) {
		t.Fatalf("clearing ignore_hosts must resume MITM")
	}
	if recs := waitRecords(t, rig, 1); len(recs) != 1 || recs[0].Path != "/captured-after-clear" {
		t.Fatalf("post-clear flows = %+v", recs)
	}
}

func TestIgnoreHostsPlainHTTPAndErrorSkipCapture(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	chain := &countingChain{}
	rig := newRigWithOptions(t, Options{Chain: chain, Insecure: true, IgnoreHosts: []string{"127.0.0.1"}})
	c := proxyClient(t, rig.p.URL(), false)

	resp, err := c.Post(srv.URL+"/plain-ignored", "text/plain", strings.NewReader("plain-ignored"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || decodeEcho(t, string(body))["body"] != "plain-ignored" {
		t.Fatalf("plain ignored status=%d body=%s", resp.StatusCode, body)
	}
	if recs := rig.records(); len(recs) != 0 {
		t.Fatalf("ignored plain HTTP recorded flows: %+v", recs)
	}
	if chain.requests.Load() != 0 || chain.responses.Load() != 0 {
		t.Fatalf("proxy scripts ran on ignored plain HTTP host")
	}

	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := dead.Addr().String()
	dead.Close()

	resp, err = c.Get("http://" + deadAddr + "/fail-plain")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Fatalf("dead plain ignored status = %d, want 502", resp.StatusCode)
	}

	if _, err := c.Get("https://" + deadAddr + "/fail-connect"); err == nil {
		t.Fatal("expected CONNECT failure to dead port")
	}
	if recs := rig.records(); len(recs) != 0 {
		t.Fatalf("ignored host errors must not record flows: %+v", recs)
	}
}

func TestIgnoreHostsHTTPSPassthroughUsesUpstream(t *testing.T) {
	srv := startTLSH2Server(t, echoHandler{})
	originCert := srv.Certificate()
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := testfix.ForwardProxy(t, logPath, "")
	upURL := "http://127.0.0.1:" + strconv.Itoa(fp.Port)
	rig := newRigWithOptions(t, Options{Insecure: true, Upstream: upURL, IgnoreHosts: []string{"127.0.0.1"}})
	c := proxyClient(t, rig.p.URL(), true)

	resp, err := c.Post(srv.URL+"/via-upstream", "text/plain", strings.NewReader("via-upstream"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || decodeEcho(t, string(body))["body"] != "via-upstream" {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	logData, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(logData), "CONNECT") {
		t.Fatalf("ignored HTTPS passthrough bypassed configured upstream: %q %v", string(logData), err)
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 || string(resp.TLS.PeerCertificates[0].Raw) != string(originCert.Raw) {
		t.Fatal("ignored HTTPS passthrough over upstream must not MITM")
	}
	if recs := rig.records(); len(recs) != 0 {
		t.Fatalf("ignored HTTPS host recorded flows: %+v", recs)
	}
}

func TestIgnoreHostsRuntimeToggleKeepAliveAndActiveTunnel(t *testing.T) {
	plainSrv := startPlainServer(t, echoHandler{})
	tlsSrv := startTLSH2Server(t, echoHandler{})
	originCert := tlsSrv.Certificate()
	rig := newRig(t, nil)

	plainClient := proxyClient(t, rig.p.URL(), false)
	resp, err := plainClient.Post(plainSrv.URL+"/p1", "text/plain", strings.NewReader("p1"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()

	tlsClient := proxyClient(t, rig.p.URL(), true)
	resp, err = tlsClient.Post(tlsSrv.URL+"/t1", "text/plain", strings.NewReader("t1"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	waitRecords(t, rig, 2)

	if changed, err := rig.p.SetIgnoreHosts([]string{"127.0.0.1"}); err != nil || !changed {
		t.Fatalf("SetIgnoreHosts = %v, %v", changed, err)
	}

	resp, err = plainClient.Post(plainSrv.URL+"/p2-ignored", "text/plain", strings.NewReader("p2"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || decodeEcho(t, string(body))["body"] != "p2" {
		t.Fatalf("keep-alive plain ignored: %d %s", resp.StatusCode, body)
	}

	resp, err = tlsClient.Post(tlsSrv.URL+"/t2-existing-tunnel", "text/plain", strings.NewReader("t2"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	recs := waitRecords(t, rig, 3)
	if recs[2].Path != "/t2-existing-tunnel" {
		t.Fatalf("expected existing MITM tunnel to keep capturing, got %+v", recs)
	}

	freshTLS := proxyClient(t, rig.p.URL(), true)
	resp, err = freshTLS.Post(tlsSrv.URL+"/t3-fresh-passthrough", "text/plain", strings.NewReader("t3"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 || string(resp.TLS.PeerCertificates[0].Raw) != string(originCert.Raw) {
		t.Fatal("fresh HTTPS connection after SetIgnoreHosts must passthrough")
	}
	if len(rig.records()) != 3 {
		t.Fatalf("fresh ignored HTTPS connection recorded flow: %+v", rig.records())
	}

	if changed, err := rig.p.SetIgnoreHosts([]string{}); err != nil || !changed {
		t.Fatalf("clear SetIgnoreHosts = %v, %v", changed, err)
	}
	resp, err = plainClient.Post(plainSrv.URL+"/p3-captured", "text/plain", strings.NewReader("p3"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	recs = waitRecords(t, rig, 4)
	if recs[3].Path != "/p3-captured" {
		t.Fatalf("keep-alive plain after clear did not resume capture: %+v", recs)
	}
}

func TestIgnoreHostsUpstreamPassthroughHalfClose(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		in, _ := io.ReadAll(c)
		_, _ = c.Write([]byte("echo:" + string(in)))
	}()

	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upLn.Close() })
	go func() {
		c, err := upLn.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := bufio.NewReader(c)
		first, err := br.ReadString('\n')
		if err != nil {
			return
		}
		for {
			line, err := br.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
		}
		parts := strings.Fields(first)
		if len(parts) < 2 {
			return
		}
		dst, err := net.Dial("tcp", parts[1])
		if err != nil {
			return
		}
		defer dst.Close()
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(dst, br)
			closeWrite(dst)
		}()
		go func() {
			defer wg.Done()
			_, _ = io.Copy(c, dst)
			closeWrite(c)
		}()
		wg.Wait()
	}()

	upURL := "http://" + upLn.Addr().String()
	rig := newRigWithOptions(t, Options{Insecure: true, Upstream: upURL, IgnoreHosts: []string{"127.0.0.1"}})

	conn, err := net.Dial("tcp", addrOf(t, rig.p.URL()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", ln.Addr().String(), ln.Addr().String())
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		t.Fatalf("CONNECT status = %q err = %v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
	}
	_, _ = conn.Write([]byte("halfclose-payload"))
	_ = conn.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(br)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "echo:halfclose-payload" {
		t.Fatalf("half-close passthrough over upstream = %q, want %q", string(got), "echo:halfclose-payload")
	}
}

func TestSOCKS5UpstreamHTTPHTTPSIgnoreHostsAndLiveSwitch(t *testing.T) {
	plain := startPlainServer(t, echoHandler{})
	dyn := testfix.DynServer(t)
	plainPort := addrOf(t, plain.URL)
	_, plainPortStr, _ := net.SplitHostPort(plainPort)

	logPath := filepath.Join(t.TempDir(), "socks5.jsonl")
	sp := testfix.SOCKS5Proxy(t, testfix.SOCKS5Options{
		LogPath:     logPath,
		RequireAuth: "me:s3cr3t",
		Resolve:     map[string]string{"remote-only.test": "127.0.0.1", "ignored.test": "127.0.0.1"},
	})
	badURL := "socks5://me:wrong@127.0.0.1:" + strconv.Itoa(sp.Port)
	socks5URL := "socks5://me:s3cr3t@127.0.0.1:" + strconv.Itoa(sp.Port)
	socks5hURL := "socks5h://me:s3cr3t@127.0.0.1:" + strconv.Itoa(sp.Port)

	rig := newRigWithOptions(t, Options{Insecure: true, Upstream: badURL, IgnoreHosts: []string{"ignored.test"}})
	c := proxyClient(t, rig.p.URL(), false)

	resp, body := get(t, c, "http://remote-only.test:"+plainPortStr+"/?marker=socks5-bad-auth")
	if resp.StatusCode != 502 {
		t.Fatalf("bad socks5 auth status = %d body %q", resp.StatusCode, body)
	}
	if rec := rig.lastRecord(); !rec.HasError() || !strings.Contains(*rec.Error, "authentication") || strings.Contains(*rec.Error, "wrong") {
		t.Fatalf("bad socks5 auth record = %+v", rec)
	}

	if _, drained, err := rig.p.ApplyNetworkConfig(true, socks5URL); err != nil || !drained {
		t.Fatalf("flip to socks5: %v %v", drained, err)
	}
	resp, _ = get(t, c, "http://remote-only.test:"+plainPortStr+"/?marker=socks5-plain-http")
	if resp.StatusCode != 200 {
		t.Fatalf("socks5 plain http status = %d", resp.StatusCode)
	}
	decoded, _ := base64.StdEncoding.DecodeString(resp.Header.Get("X-Echo-Request"))
	if !strings.HasPrefix(string(decoded), "GET /?marker=socks5-plain-http ") {
		t.Fatalf("origin saw non-origin-form request over socks5: %q", decoded)
	}
	if strings.Contains(strings.ToLower(string(decoded)), "proxy-authorization") {
		t.Fatalf("Proxy-Authorization leaked over socks5: %q", decoded)
	}
	if rec := rig.lastRecord(); rec.StatusCode == nil || *rec.StatusCode != 200 {
		t.Fatalf("plain http flow record = %+v", rec)
	}

	if _, drained, err := rig.p.ApplyNetworkConfig(true, socks5hURL); err != nil || !drained {
		t.Fatalf("flip to socks5h: %v %v", drained, err)
	}
	resp, body = get(t, c, "https://remote-only.test:"+strconv.Itoa(dyn.Port)+"/?body=socks5h-https-ok")
	if resp.StatusCode != 200 || body != "socks5h-https-ok" {
		t.Fatalf("socks5h https status = %d body = %q", resp.StatusCode, body)
	}

	beforeIgnored := len(rig.records())
	resp, body = get(t, c, "https://ignored.test:"+strconv.Itoa(dyn.Port)+"/?body=socks5-ignored-https")
	if resp.StatusCode != 200 || body != "socks5-ignored-https" {
		t.Fatalf("socks5 ignored https status = %d body = %q", resp.StatusCode, body)
	}
	resp, _ = get(t, c, "http://ignored.test:"+plainPortStr+"/?marker=socks5-ignored-http")
	if resp.StatusCode != 200 {
		t.Fatalf("socks5 ignored http status = %d", resp.StatusCode)
	}
	if got := len(rig.records()); got != beforeIgnored {
		t.Fatalf("ignore_hosts over socks5 recorded %d flows, want 0", got-beforeIgnored)
	}

	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(rawLog)
	for _, want := range []string{
		`"atyp": "fqdn"`,
		"remote-only.test:" + plainPortStr,
		"remote-only.test:" + strconv.Itoa(dyn.Port),
		"ignored.test:" + strconv.Itoa(dyn.Port),
		"ignored.test:" + plainPortStr,
	} {
		if !strings.Contains(logText, want) {
			t.Fatalf("socks5 log missing %q:\n%s", want, logText)
		}
	}

	if _, drained, err := rig.p.ApplyNetworkConfig(true, ""); err != nil || !drained {
		t.Fatalf("clear socks5 upstream: %v %v", drained, err)
	}
	countBeforeDirect := strings.Count(logText, `"kind": "connect"`)
	resp, _ = get(t, c, plain.URL+"/?marker=back-to-direct")
	if resp.StatusCode != 200 {
		t.Fatalf("direct after clearing socks5 status = %d", resp.StatusCode)
	}
	rawAfter, _ := os.ReadFile(logPath)
	if after := strings.Count(string(rawAfter), `"kind": "connect"`); after != countBeforeDirect {
		t.Fatalf("traffic still hit socks5 after clearing upstream: before=%d after=%d", countBeforeDirect, after)
	}
}
