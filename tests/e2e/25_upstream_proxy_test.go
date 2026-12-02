package e2e

// See ADR-0024.

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

type upstreamEntry struct {
	Kind string `json:"kind"`
	Line string `json:"line"`
}

func upstreamLog(t *testing.T, logPath string) []upstreamEntry {
	t.Helper()
	if _, err := os.Stat(logPath); err != nil {
		return nil
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var entries []upstreamEntry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e upstreamEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("forward proxy log line %q: %v", line, err)
		}
		entries = append(entries, e)
	}
	return entries
}

func upstreamSet(h *Harness, url, auth string) map[string]any {
	in := map[string]any{"url": url}
	if auth != "" {
		in["auth"] = auth
	}
	return asMap(h.Call("proxy_upstream_set", in))
}

func curlStatus(t *testing.T, target, proxy string, extra ...string) string {
	t.Helper()
	return e2efix.Curl(t, target, proxy, extra...).Stdout
}

func TestUpstreamStateInitiallyDirect(t *testing.T) {
	t.Parallel()
	h := Start(t)
	r := asMap(h.Call("proxy_upstream_get", map[string]any{}))
	if r["upstream"] != nil || r["auth_set"] != false || len(r) != 2 {
		t.Fatalf("proxy_upstream_get %v", r)
	}
}

func TestUpstreamSetRejectsSocksAndUserinfo(t *testing.T) {
	t.Parallel()
	h := Start(t)
	err := h.CallErr("proxy_upstream_set", map[string]any{"url": "socks5://127.0.0.1:1080"})
	if !strings.Contains(err, "http") || !strings.Contains(err, "https") {
		t.Fatalf("socks: %q", err)
	}
	err = h.CallErr("proxy_upstream_set", map[string]any{"url": "127.0.0.1:3128"})
	if !strings.Contains(err, "scheme") {
		t.Fatalf("no scheme: %q", err)
	}
	err = h.CallErr("proxy_upstream_set", map[string]any{"url": "http://user:pass@127.0.0.1:3128"})
	if !strings.Contains(err, "auth") {
		t.Fatalf("userinfo: %q", err)
	}
	r := asMap(h.Call("proxy_upstream_get", map[string]any{}))
	if r["upstream"] != nil || r["auth_set"] != false {
		t.Fatalf("state changed by rejected set: %v", r)
	}
}

func TestUpstreamHTTPTrafficTraversesUpstream(t *testing.T) {
	t.Parallel()
	h := Start(t)
	site := e2efix.FixtureSite(t, []string{"index.html"}, "upstream-http-chain")
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := e2efix.ForwardProxy(t, logPath, "")

	upstreamURL := "http://127.0.0.1:" + strconv.Itoa(fp.Port)
	r := upstreamSet(h, upstreamURL, "")
	if r["upstream"] != upstreamURL || r["auth_set"] != false || !strings.Contains(asStr(r["note"]), "open connections were closed") {
		t.Fatalf("set %v", r)
	}

	out := curlStatus(t, site.Base()+"/?marker=up-chain-http", h.ProxyURL(), "-w", "%{http_code}")
	if !strings.HasSuffix(out, "200") || !strings.Contains(out, "upstream-http-chain") {
		t.Fatalf("curl: %q", out)
	}

	rec := h.WaitFlow("up-chain-http")
	if fi, err := os.Stat(filepath.Join(h.DataDir, "flows", asStr(rec["id"]))); err != nil || !fi.IsDir() {
		t.Fatalf("flow dir: %v", err)
	}

	var saw bool
	for _, e := range upstreamLog(t, logPath) {
		if e.Kind == "request" && strings.Contains(e.Line, "GET "+site.Base()+"/?marker=up-chain-http") {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("forward proxy saw no absolute-form request: %v", upstreamLog(t, logPath))
	}

	r = asMap(h.Call("proxy_upstream_get", map[string]any{}))
	if r["upstream"] != upstreamURL || r["auth_set"] != false {
		t.Fatalf("get %v", r)
	}
}

func TestUpstreamHTTPSConnectTraversesUpstream(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := e2efix.ForwardProxy(t, logPath, "")

	bid, tid := h.OpenBrowser()
	r := upstreamSet(h, "http://127.0.0.1:"+strconv.Itoa(fp.Port), "")
	if r["upstream"] != "http://127.0.0.1:"+strconv.Itoa(fp.Port) {
		t.Fatalf("set %v", r)
	}

	h.Navigate(bid, tid, dyn.TLSBase()+"/?body=upstream-connect-ok")
	rec := h.WaitFlow("upstream-connect-ok")
	if fi, err := os.Stat(filepath.Join(h.DataDir, "flows", asStr(rec["id"]))); err != nil || !fi.IsDir() {
		t.Fatalf("flow dir: %v", err)
	}

	want := "CONNECT 127.0.0.1:" + strconv.Itoa(dyn.Port)
	var saw bool
	for _, e := range upstreamLog(t, logPath) {
		if e.Kind == "connect" && strings.Contains(e.Line, want) {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("forward proxy saw no %s: %v", want, upstreamLog(t, logPath))
	}
}

func TestUpstreamAuth407ThenOK(t *testing.T) {
	t.Parallel()
	h := Start(t)
	site := e2efix.FixtureSite(t, []string{"index.html"}, "auth-chain-body")
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := e2efix.ForwardProxy(t, logPath, "me:secret")
	upstreamURL := "http://127.0.0.1:" + strconv.Itoa(fp.Port)
	upstreamSet(h, upstreamURL, "")
	proxy := h.ProxyURL()

	if out := curlStatus(t, site.Base()+"/?marker=up-auth-missing", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "407" {
		t.Fatalf("unauthenticated request got %q", out)
	}
	var saw bool
	for _, e := range upstreamLog(t, logPath) {
		if e.Kind == "reject" && strings.Contains(e.Line, "up-auth-missing") {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("forward proxy logged no reject: %v", upstreamLog(t, logPath))
	}

	r := upstreamSet(h, upstreamURL, "me:secret")
	if r["auth_set"] != true {
		t.Fatalf("set with auth %v", r)
	}
	if out := curlStatus(t, site.Base()+"/?marker=up-auth-ok", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("authenticated request got %q", out)
	}
	h.WaitFlow("up-auth-ok")
}

func TestUpstreamClearRestoresDirect(t *testing.T) {
	t.Parallel()
	h := Start(t)
	site := e2efix.FixtureSite(t, []string{"index.html"}, "cleared-direct-body")
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := e2efix.ForwardProxy(t, logPath, "")
	upstreamSet(h, "http://127.0.0.1:"+strconv.Itoa(fp.Port), "")
	proxy := h.ProxyURL()

	if out := curlStatus(t, site.Base()+"/?marker=up-clear-a", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("a got %q", out)
	}
	if n := len(upstreamLog(t, logPath)); n != 1 {
		t.Fatalf("forward proxy entries after first request: %d", n)
	}

	r := asMap(h.Call("proxy_upstream_clear", map[string]any{}))
	if r["upstream"] != nil || r["auth_set"] != false || !strings.Contains(asStr(r["note"]), "open connections were closed") {
		t.Fatalf("clear %v", r)
	}

	if out := curlStatus(t, site.Base()+"/?marker=up-clear-b", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("b got %q", out)
	}
	if n := len(upstreamLog(t, logPath)); n != 1 {
		t.Fatalf("forward proxy still sees traffic after clear: %d entries", n)
	}
	r = asMap(h.Call("proxy_upstream_get", map[string]any{}))
	if r["upstream"] != nil || r["auth_set"] != false || len(r) != 2 {
		t.Fatalf("get %v", r)
	}
}

func TestUpstreamFlipClosesLivePooledConnection(t *testing.T) {
	t.Parallel()
	h := Start(t)
	proxy := h.ProxyURL()
	port, err := strconv.Atoi(proxy[strings.LastIndex(proxy, ":")+1:])
	if err != nil {
		t.Fatalf("proxy_url %q", proxy)
	}
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(250 * time.Millisecond)

	r := upstreamSet(h, "http://127.0.0.1:1", "")
	if asInt(r["closed_connections"]) < 1 {
		t.Fatalf("flip closed nothing: %v", r)
	}

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	n, err := conn.Read(buf)
	if n != 0 || err == nil {
		t.Fatalf("pooled connection not closed: %d bytes, %v", n, err)
	}
}

func TestUpstreamFlipAppliesToPooledBrowser(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := e2efix.ForwardProxy(t, logPath, "")

	bid, tid := h.OpenBrowser()
	h.Navigate(bid, tid, dyn.TLSBase()+"/?body=pre-flip-vantage")
	h.WaitFlow("pre-flip-vantage")

	r := upstreamSet(h, "http://127.0.0.1:"+strconv.Itoa(fp.Port), "")
	if asInt(r["closed_connections"]) < 1 {
		t.Fatalf("flip closed nothing: %v", r)
	}

	h.Navigate(bid, tid, dyn.TLSBase()+"/?body=post-flip-vantage")
	h.WaitFlow("post-flip-vantage")

	want := "CONNECT 127.0.0.1:" + strconv.Itoa(dyn.Port)
	var saw bool
	for _, e := range upstreamLog(t, logPath) {
		if e.Kind == "connect" && strings.Contains(e.Line, want) {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("forward proxy saw no %s: %v", want, upstreamLog(t, logPath))
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestUpstreamResetWithoutAuthDropsStaleCredentials(t *testing.T) {
	t.Parallel()
	h := Start(t)
	site := e2efix.FixtureSite(t, []string{"index.html"}, "auth-drop-body")
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := e2efix.ForwardProxy(t, logPath, "me:secret")
	upstreamURL := "http://127.0.0.1:" + strconv.Itoa(fp.Port)
	upstreamSet(h, upstreamURL, "me:secret")
	proxy := h.ProxyURL()

	if out := curlStatus(t, site.Base()+"/?marker=up-auth-drop-ok", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("authenticated request got %q", out)
	}

	upstreamSet(h, upstreamURL, "")
	r := asMap(h.Call("proxy_upstream_get", map[string]any{}))
	if r["upstream"] != upstreamURL || r["auth_set"] != false {
		t.Fatalf("get %v", r)
	}
	if out := curlStatus(t, site.Base()+"/?marker=up-auth-drop-stale", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "407" {
		t.Fatalf("stale credentials still sent: got %q", out)
	}
}
