package request

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestReplayH1KeepAliveReuse(t *testing.T) {
	srv := plainRecordingServer(t)
	c := NewReplayClient(ReplayOptions{Timeout: 5 * time.Second})
	defer c.Close()
	target := Target{Scheme: "http", Host: "127.0.0.1", Port: srv.port}
	for _, body := range []string{"one", "two"} {
		raw := []byte("GET /a?body=" + body + " HTTP/1.1\r\nHost: 127.0.0.1\r\nX-Replay: " + body + "\r\n\r\n")
		resp, head, err := c.Send(context.Background(), target, raw)
		if err != nil {
			t.Fatalf("send %s: %v", body, err)
		}
		if resp.StatusCode != 200 || resp.Version != "HTTP/1.1" || resp.Reason != "OK" || string(resp.Body) != body {
			t.Errorf("response %d %s %s %q", resp.StatusCode, resp.Version, resp.Reason, resp.Body)
		}
		if string(head) != string(resp.RawHead) || !strings.HasPrefix(string(head), "HTTP/1.1 200 OK\r\n") {
			t.Errorf("raw head %q", head)
		}
		if got, _ := resp.Headers.Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Errorf("content-type %q", got)
		}
	}
	seen := srv.handler.requests()
	if len(seen) != 2 {
		t.Fatalf("server saw %d requests", len(seen))
	}
	if seen[0].remote != seen[1].remote {
		t.Fatalf("two sequential sends opened two connections: %s vs %s", seen[0].remote, seen[1].remote)
	}
	if seen[1].header.Get("X-Replay") != "two" {
		t.Errorf("second request headers %v", seen[1].header)
	}
}

func TestReplayH2KeepAliveReuse(t *testing.T) {
	srv := tlsRecordingServer(t, alpnH2)
	c := NewReplayClient(ReplayOptions{Insecure: true, Timeout: 5 * time.Second})
	defer c.Close()
	target := Target{Scheme: "https", Host: "127.0.0.1", Port: srv.port, IsH2: true}
	for i, body := range []string{"one", "two"} {
		raw := []byte(fmt.Sprintf("POST /a?body=%s HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Length: 3\r\n\r\nabc", body, srv.port))
		resp, head, err := c.Send(context.Background(), target, raw)
		if err != nil {
			t.Fatalf("send %s: %v", body, err)
		}
		if resp.StatusCode != 200 || resp.Version != "HTTP/2" || string(resp.Body) != body {
			t.Errorf("response %d %s %q", resp.StatusCode, resp.Version, resp.Body)
		}
		if !strings.HasPrefix(string(head), "HTTP/2 200 OK\r\n") {
			t.Errorf("raw head %q", head)
		}
		_ = i
	}
	seen := srv.handler.requests()
	if len(seen) != 2 || seen[0].proto != "HTTP/2.0" || seen[0].remote != seen[1].remote {
		t.Fatalf("H2 replays must multiplex on one connection: %+v", seen)
	}
	if string(seen[1].body) != "abc" {
		t.Errorf("request body %q", seen[1].body)
	}
}

func TestReplayConnectionCloseIsNotReused(t *testing.T) {
	srv := plainRecordingServer(t)
	c := NewReplayClient(ReplayOptions{Timeout: 5 * time.Second})
	defer c.Close()
	target := Target{Scheme: "http", Host: "127.0.0.1", Port: srv.port}
	raw := []byte("GET /a?body=close HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	for range 2 {
		if _, _, err := c.Send(context.Background(), target, raw); err != nil {
			t.Fatal(err)
		}
	}
	seen := srv.handler.requests()
	if len(seen) != 2 || seen[0].remote == seen[1].remote {
		t.Fatalf("Connection: close must end reuse: %+v", seen)
	}
}

func TestReplayStaleIdleConnectionIsRetried(t *testing.T) {
	ln := listen(t)
	h := &recordingHandler{}
	srv := &http.Server{Handler: h, IdleTimeout: 300 * time.Millisecond}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	c := NewReplayClient(ReplayOptions{Timeout: 5 * time.Second})
	defer c.Close()
	target := Target{Scheme: "http", Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port}
	raw := []byte("GET /a?body=stale HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	if _, _, err := c.Send(context.Background(), target, raw); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	resp, _, err := c.Send(context.Background(), target, raw)
	if err != nil {
		t.Fatalf("a pooled connection the server closed while idle must be replaced, not fail: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	seen := h.requests()
	if len(seen) != 2 || seen[0].remote == seen[1].remote {
		t.Fatalf("second send should have dialed afresh: %+v", seen)
	}
}

func TestReplayTimeoutIsBareTimeoutError(t *testing.T) {
	srv := silentServer(t)
	c := NewReplayClient(ReplayOptions{Timeout: 500 * time.Millisecond})
	defer c.Close()
	start := time.Now()
	_, _, err := c.Send(context.Background(), Target{Scheme: "http", Host: "127.0.0.1", Port: srv.port}, []byte("GET / HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"))
	if err == nil || err.Error() != "TimeoutError" {
		t.Fatalf("err %v", err)
	}
	if time.Since(start) < 400*time.Millisecond {
		t.Fatalf("timeout after %s", time.Since(start))
	}
}

func TestReplayContextDeadlineAndCancel(t *testing.T) {
	srv := silentServer(t)
	c := NewReplayClient(ReplayOptions{Timeout: 10 * time.Second})
	defer c.Close()
	target := Target{Scheme: "http", Host: "127.0.0.1", Port: srv.port}
	raw := []byte("GET / HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := c.Send(ctx, target, raw); err == nil {
		t.Fatal("context deadline must end the read")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("context deadline took %s", time.Since(start))
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel2() }()
	start = time.Now()
	if _, _, err := c.Send(ctx2, target, raw); err == nil {
		t.Fatal("cancellation must end the read")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("cancellation took %s", time.Since(start))
	}
}

func TestReplayALPNPinned(t *testing.T) {
	srv := tlsRecordingServer(t, "")
	c := NewReplayClient(ReplayOptions{Insecure: true, Timeout: 5 * time.Second})
	defer c.Close()
	_, _, err := c.Send(context.Background(), Target{Scheme: "https", Host: "127.0.0.1", Port: srv.port, IsH2: true}, []byte("GET / HTTP/2\r\n\r\n"))
	if err == nil || err.Error() != "Server did not negotiate h2 (negotiated: None)" {
		t.Fatalf("H2 target against a non-ALPN server: %v", err)
	}
	resp, _, err := c.Send(context.Background(), Target{Scheme: "https", Host: "127.0.0.1", Port: srv.port}, []byte("GET /a?body=h1 HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"))
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "h1" {
		t.Fatalf("H1 target on the same server: %v %+v", err, resp)
	}
}

func TestReplayH2BodyLimitAndHeaderRules(t *testing.T) {
	srv := tlsRecordingServer(t, alpnH2)
	c := NewReplayClient(ReplayOptions{Insecure: true, Timeout: 5 * time.Second})
	defer c.Close()
	target := Target{Scheme: "https", Host: "127.0.0.1", Port: srv.port, IsH2: true}
	big := strings.Repeat("y", 20000)
	_, _, err := c.Send(context.Background(), target, []byte("POST /a HTTP/2\r\nContent-Length: 20000\r\n\r\n"+big))
	if err == nil || err.Error() != "Cannot send frame size 20000, max frame size is 16384" {
		t.Fatalf("oversized H2 body: %v", err)
	}
	_, _, err = c.Send(context.Background(), target, []byte("GET /a HTTP/2\r\nte: chunked\r\n\r\n"))
	if err == nil || err.Error() != "Invalid value for TE header: b'chunked'" {
		t.Fatalf("TE validation: %v", err)
	}
	_, _, err = c.Send(context.Background(), target, []byte("garbage"))
	if err == nil || !strings.Contains(err.Error(), "Invalid request line") {
		t.Fatalf("unparsable raw request: %v", err)
	}
}

func TestReplayZeroContentLengthIsInstant(t *testing.T) {
	srv := plainRecordingServer(t)
	c := NewReplayClient(ReplayOptions{Timeout: 15 * time.Second})
	defer c.Close()
	target := Target{Scheme: "http", Host: "127.0.0.1", Port: srv.port}
	raw := []byte("GET /a?status=414&body= HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	start := time.Now()
	resp, head, err := c.Send(context.Background(), target, raw)
	if err != nil || resp.StatusCode != 414 || len(resp.Body) != 0 {
		t.Fatalf("414 with Content-Length: 0: %v %+v", err, resp)
	}
	if !strings.Contains(string(head), "Content-Length: 0\r\n") {
		t.Fatalf("head %q", head)
	}
	if _, _, err := c.Send(context.Background(), target, raw); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("two empty-bodied replies took %s; the keep-alive connection must be reused without waiting", elapsed)
	}
	seen := srv.handler.requests()
	if len(seen) != 2 || seen[0].remote != seen[1].remote {
		t.Fatalf("CL:0 responses must leave the connection reusable: %+v", seen)
	}
}

func TestReplayHEADAndBareBody(t *testing.T) {
	srv := plainRecordingServer(t)
	c := NewReplayClient(ReplayOptions{Timeout: 5 * time.Second})
	defer c.Close()
	target := Target{Scheme: "http", Host: "127.0.0.1", Port: srv.port}
	start := time.Now()
	resp, _, err := c.Send(context.Background(), target, []byte("HEAD /a?body=headed HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"))
	cl, _ := resp.Headers.Get("Content-Length")
	if err != nil || resp.StatusCode != 200 || len(resp.Body) != 0 || cl != "6" {
		t.Fatalf("HEAD: %v %+v", err, resp)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("HEAD waited for a body: %s", time.Since(start))
	}
	resp, _, err = c.Send(context.Background(), target, []byte("POST /a?body=bare HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\nhello"))
	if err != nil || string(resp.Body) != "bare" {
		t.Fatalf("bare body: %v %+v", err, resp)
	}
}

func proxyLog(t *testing.T, path string) []struct {
	Kind string `json:"kind"`
	Line string `json:"line"`
} {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []struct {
		Kind string `json:"kind"`
		Line string `json:"line"`
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e struct {
			Kind string `json:"kind"`
			Line string `json:"line"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("proxy log line %q: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

func TestReplayThroughForwardProxy(t *testing.T) {
	logPath := t.TempDir() + "/proxy.jsonl"
	proxy := testfix.ForwardProxy(t, logPath, "")
	plain := plainRecordingServer(t)
	h2 := tlsRecordingServer(t, alpnH2)
	h1 := tlsRecordingServer(t, alpnH1)
	c := NewReplayClient(ReplayOptions{Insecure: true, Timeout: 5 * time.Second, ProxyURL: "http://127.0.0.1:" + strconv.Itoa(proxy.Port)})
	defer c.Close()

	resp, _, err := c.Send(context.Background(), Target{Scheme: "http", Host: "127.0.0.1", Port: plain.port}, []byte("GET /a?body=via-proxy HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"))
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "via-proxy" {
		t.Fatalf("http via proxy: %v %+v", err, resp)
	}
	if seen := plain.handler.requests(); len(seen) != 1 || seen[0].header.Get("Proxy-Authorization") != "" || seen[0].path != "/a?body=via-proxy" {
		t.Fatalf("origin saw %+v", seen)
	}

	resp, _, err = c.Send(context.Background(), Target{Scheme: "https", Host: "127.0.0.1", Port: h2.port, IsH2: true}, []byte("GET /a?body=h2-via-proxy HTTP/2\r\n\r\n"))
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "h2-via-proxy" || resp.Version != "HTTP/2" {
		t.Fatalf("https h2 via proxy: %v %+v", err, resp)
	}
	if seen := h2.handler.requests(); len(seen) != 1 || seen[0].proto != "HTTP/2.0" {
		t.Fatalf("origin saw %+v", seen)
	}

	resp, _, err = c.Send(context.Background(), Target{Scheme: "https", Host: "127.0.0.1", Port: h1.port}, []byte("GET /a?body=h1-via-proxy HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"))
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "h1-via-proxy" || resp.Version != "HTTP/1.1" {
		t.Fatalf("https h1 via proxy: %v %+v", err, resp)
	}

	entries := proxyLog(t, logPath)
	kinds := map[string]string{}
	for _, e := range entries {
		kinds[e.Kind] = e.Line
	}
	if kinds["request"] != "GET http://127.0.0.1:"+strconv.Itoa(plain.port)+"/a?body=via-proxy HTTP/1.1" {
		t.Errorf("absolute-form line %q", kinds["request"])
	}
	if kinds["connect"] != "CONNECT 127.0.0.1:"+strconv.Itoa(h1.port)+" HTTP/1.1" {
		t.Errorf("connect line (last one wins) %q", kinds["connect"])
	}
}

func TestReplayThroughAuthenticatedProxy(t *testing.T) {
	logPath := t.TempDir() + "/proxy.jsonl"
	proxy := testfix.ForwardProxy(t, logPath, "user:pass")
	plain := plainRecordingServer(t)
	c := NewReplayClient(ReplayOptions{Timeout: 5 * time.Second, ProxyURL: "http://user:pass@127.0.0.1:" + strconv.Itoa(proxy.Port)})
	defer c.Close()
	resp, _, err := c.Send(context.Background(), Target{Scheme: "http", Host: "127.0.0.1", Port: plain.port}, []byte("GET /a?body=authed HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"))
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "authed" {
		t.Fatalf("authed proxy: %v %+v", err, resp)
	}
	if seen := plain.handler.requests(); len(seen) != 1 || seen[0].header.Get("Proxy-Authorization") == "" {
		t.Fatalf("proxy credentials not forwarded: %+v", seen)
	}

	anon := NewReplayClient(ReplayOptions{Timeout: 5 * time.Second, ProxyURL: "http://127.0.0.1:" + strconv.Itoa(proxy.Port)})
	defer anon.Close()
	resp, _, err = anon.Send(context.Background(), Target{Scheme: "http", Host: "127.0.0.1", Port: plain.port}, []byte("GET /a HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"))
	if err != nil || resp.StatusCode != 407 {
		t.Fatalf("anonymous http via auth proxy gets the proxy's 407: %v %+v", err, resp)
	}
	_, _, err = anon.Send(context.Background(), Target{Scheme: "https", Host: "127.0.0.1", Port: plain.port}, []byte("GET / HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"))
	if err == nil || !strings.Contains(err.Error(), "upstream proxy rejected CONNECT with status 407") {
		t.Fatalf("anonymous CONNECT: %v", err)
	}
}

func TestReplayRejectsBadProxyURLAndClosedClient(t *testing.T) {
	bad := NewReplayClient(ReplayOptions{ProxyURL: "ftp://127.0.0.1:1"})
	defer bad.Close()
	if _, _, err := bad.Send(context.Background(), Target{Scheme: "http", Host: "127.0.0.1", Port: 80}, []byte("GET / HTTP/1.1\r\n\r\n")); err == nil || !strings.Contains(err.Error(), "unsupported upstream proxy scheme") || !errs.IsAnticipated(err) {
		t.Fatalf("bad proxy scheme: %v", err)
	}
	c := NewReplayClient(ReplayOptions{ProxyURL: "://bad"})
	defer c.Close()
	if _, _, err := c.Send(context.Background(), Target{Scheme: "http", Host: "127.0.0.1", Port: 80}, []byte("GET / HTTP/1.1\r\n\r\n")); err == nil || !strings.Contains(err.Error(), "unsupported upstream proxy scheme") || !errs.IsAnticipated(err) {
		t.Fatalf("bad proxy URL: %v", err)
	}
	srv := plainRecordingServer(t)
	c2 := NewReplayClient(ReplayOptions{Timeout: 5 * time.Second})
	if _, _, err := c2.Send(context.Background(), Target{Scheme: "http", Host: "127.0.0.1", Port: srv.port}, []byte("GET / HTTP/1.1\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	if err := c2.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c2.Send(context.Background(), Target{Scheme: "http", Host: "127.0.0.1", Port: srv.port}, []byte("GET / HTTP/1.1\r\n\r\n")); err == nil || err.Error() != "replay client is closed" || errs.IsAnticipated(err) {
		t.Fatalf("closed client: %v", err)
	}
}

func TestReplayH2ContinuationHeaders(t *testing.T) {
	srv := tlsRecordingServer(t, alpnH2)
	c := NewReplayClient(ReplayOptions{Insecure: true, Timeout: 5 * time.Second})
	defer c.Close()
	target := Target{Scheme: "https", Host: "127.0.0.1", Port: srv.port, IsH2: true}
	paths := []string{
		"/a?body=one&p=" + strings.Repeat("ab", maxFrameSize),
		"/a?body=two&p=" + strings.Repeat("cd", 2*maxFrameSize),
	}
	for i, path := range paths {
		raw := []byte(fmt.Sprintf("GET %s HTTP/2\r\nHost: 127.0.0.1:%d\r\n\r\n", path, srv.port))
		resp, _, err := c.Send(context.Background(), target, raw)
		if err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		if resp.StatusCode != 200 {
			t.Fatalf("send %d status %d", i, resp.StatusCode)
		}
	}
	seen := srv.handler.requests()
	if len(seen) != len(paths) {
		t.Fatalf("server saw %d requests, want %d", len(seen), len(paths))
	}
	for i, want := range paths {
		if seen[i].path != want {
			t.Errorf("request %d path len %d, want %d", i, len(seen[i].path), len(want))
		}
	}
}

func TestReplayThroughSOCKS5Proxy(t *testing.T) {
	logPath := t.TempDir() + "/socks5.jsonl"
	sp := testfix.SOCKS5Proxy(t, testfix.SOCKS5Options{
		LogPath:     logPath,
		RequireAuth: "alice:s3cr3t",
		Resolve:     map[string]string{"remote-only.test": "127.0.0.1"},
	})
	plain := plainRecordingServer(t)
	h2 := tlsRecordingServer(t, alpnH2)
	h1 := tlsRecordingServer(t, alpnH1)

	c := NewReplayClient(ReplayOptions{Insecure: true, Timeout: 5 * time.Second, ProxyURL: "socks5://alice:s3cr3t@127.0.0.1:" + strconv.Itoa(sp.Port)})
	defer c.Close()

	resp, _, err := c.Send(context.Background(), Target{Scheme: "http", Host: "remote-only.test", Port: plain.port}, []byte("GET /a?body=socks5-http HTTP/1.1\r\nHost: remote-only.test\r\n\r\n"))
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "socks5-http" {
		t.Fatalf("http via socks5: %v %+v", err, resp)
	}
	if seen := plain.handler.requests(); len(seen) != 1 || seen[0].header.Get("Proxy-Authorization") != "" || seen[0].path != "/a?body=socks5-http" {
		t.Fatalf("origin saw %+v", seen)
	}

	resp, _, err = c.Send(context.Background(), Target{Scheme: "https", Host: "remote-only.test", Port: h2.port, IsH2: true}, []byte("GET /a?body=socks5-h2 HTTP/2\r\n\r\n"))
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "socks5-h2" || resp.Version != "HTTP/2" {
		t.Fatalf("h2 via socks5: %v %+v", err, resp)
	}

	resp, _, err = c.Send(context.Background(), Target{Scheme: "https", Host: "remote-only.test", Port: h1.port}, []byte("GET /a?body=socks5-h1 HTTP/1.1\r\nHost: remote-only.test\r\nConnection: close\r\n\r\n"))
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "socks5-h1" || resp.Version != "HTTP/1.1" {
		t.Fatalf("https h1 via socks5: %v %+v", err, resp)
	}

	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawLog), `"atyp": "fqdn"`) || !strings.Contains(string(rawLog), "remote-only.test:"+strconv.Itoa(plain.port)) {
		t.Fatalf("socks5 log missing remote fqdn: %s", string(rawLog))
	}
}
