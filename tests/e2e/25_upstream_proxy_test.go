package e2e

// See ADR-0063.

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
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

func upstreamSet(h *Harness, rawURL, auth string) map[string]any {
	if auth != "" {
		rawURL = strings.Replace(rawURL, "://", "://"+auth+"@", 1)
	}
	return asMap(h.Call("config_set", map[string]any{"upstream": rawURL}))
}

func curlStatus(t *testing.T, target, proxy string, extra ...string) string {
	t.Helper()
	return e2efix.Curl(t, target, proxy, extra...).Stdout
}

func TestUpstreamStateInitiallyDirect(t *testing.T) {
	t.Parallel()
	h := Start(t)
	r := asMap(h.Call("config_get", map[string]any{}))
	if r["upstream"] != "" {
		t.Fatalf("config_get %v", r)
	}
}

func TestUpstreamSetRejectsSocksAndSchemeless(t *testing.T) {
	t.Parallel()
	h := Start(t)
	err := h.CallErr("config_set", map[string]any{"upstream": "socks5://127.0.0.1:1080"})
	if !strings.Contains(err, "http") || !strings.Contains(err, "https") {
		t.Fatalf("socks: %q", err)
	}
	err = h.CallErr("config_set", map[string]any{"upstream": "127.0.0.1:3128"})
	if !strings.Contains(err, "scheme") {
		t.Fatalf("no scheme: %q", err)
	}
	r := asMap(h.Call("config_get", map[string]any{}))
	if r["upstream"] != "" {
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
	if r["upstream"] != upstreamURL || !strings.Contains(asStr(r["note"]), "pooled origin connections were retired") {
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

	r = asMap(h.Call("config_get", map[string]any{}))
	if r["upstream"] != upstreamURL {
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
	if r["upstream"] != "http://me:xxxxx@127.0.0.1:"+strconv.Itoa(fp.Port) {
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

	r := asMap(h.Call("config_set", map[string]any{"upstream": ""}))
	if r["upstream"] != "" || !strings.Contains(asStr(r["note"]), "pooled origin connections were retired") {
		t.Fatalf("clear %v", r)
	}

	if out := curlStatus(t, site.Base()+"/?marker=up-clear-b", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("b got %q", out)
	}
	if n := len(upstreamLog(t, logPath)); n != 1 {
		t.Fatalf("forward proxy still sees traffic after clear: %d entries", n)
	}
	r = asMap(h.Call("config_get", map[string]any{}))
	if r["upstream"] != "" {
		t.Fatalf("get %v", r)
	}

	upstreamSet(h, "http://127.0.0.1:"+strconv.Itoa(fp.Port), "")
	r = asMap(h.Call("config_set", map[string]any{"upstream": nil}))
	if r["upstream"] != "" || !strings.Contains(asStr(r["note"]), "pooled origin connections were retired") {
		t.Fatalf("clear via null %v", r)
	}
	if out := curlStatus(t, site.Base()+"/?marker=up-clear-c", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("c got %q", out)
	}
	if n := len(upstreamLog(t, logPath)); n != 1 {
		t.Fatalf("forward proxy still sees traffic after null clear: %d entries", n)
	}
}

func TestUpstreamFlipRetiresPooledOriginAndSparesClientSocket(t *testing.T) {
	t.Parallel()
	h := Start(t)
	site := e2efix.FixtureSite(t, []string{"index.html"}, "pooled-origin-body")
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

	pu, err := url.Parse(proxy)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	resp, err := client.Get(site.Base() + "/?marker=keepalive-pre")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("pre-flip status %d", resp.StatusCode)
	}
	time.Sleep(150 * time.Millisecond)

	r := upstreamSet(h, "http://127.0.0.1:1", "")
	if asInt(r["closed_connections"]) < 1 {
		t.Fatalf("flip retired no idle origin: %v", r)
	}

	if err := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	if n, err := conn.Read(buf); err == nil || !err.(net.Error).Timeout() {
		t.Fatalf("idle client socket unexpectedly closed: n=%d err=%v", n, err)
	}

	resp, err = client.Get(site.Base() + "/?marker=keepalive-post")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Fatalf("pooled origin survived flip: status %d", resp.StatusCode)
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
	r := asMap(h.Call("config_get", map[string]any{}))
	if r["upstream"] != upstreamURL {
		t.Fatalf("get %v", r)
	}
	if out := curlStatus(t, site.Base()+"/?marker=up-auth-drop-stale", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "407" {
		t.Fatalf("stale credentials still sent: got %q", out)
	}
}

func TestFASGuessInheritsUpstreamAndInsecure(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	logPath := filepath.Join(t.TempDir(), "upstream.jsonl")
	fp := e2efix.ForwardProxy(t, logPath, "me:secret")
	if out := curlStatus(t, dyn.TLSBase()+"/?body=fas-seed", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("seed curl got %q", out)
	}
	rec := h.WaitFlow("fas-seed")
	wordlist := filepath.Join(t.TempDir(), "wl.txt")
	if err := os.WriteFile(wordlist, []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	upstreamSet(h, "http://127.0.0.1:"+strconv.Itoa(fp.Port), "me:secret")
	res := asMap(h.Call("fas_guess", map[string]any{
		"flow_id":   asStr(rec["id"]),
		"where":     "url",
		"wordlists": []string{wordlist},
	}))
	if asInt(res["requests_sent"]) < 2 {
		t.Fatalf("fas_guess = %v", res)
	}
	want := "CONNECT 127.0.0.1:" + strconv.Itoa(dyn.Port)
	var saw bool
	for _, e := range upstreamLog(t, logPath) {
		if e.Kind == "connect" && strings.Contains(e.Line, want) {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("fas_guess did not traverse session upstream: %v", upstreamLog(t, logPath))
	}
	runs, err := os.ReadFile(filepath.Join(h.DataDir, "fas", "runs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(runs), `"proxy"`) || strings.Contains(string(runs), "secret") {
		t.Fatalf("runs.jsonl recorded proxy or secret: %s", runs)
	}
}

func TestFASGuessInsecureDefaultAndOverrides(t *testing.T) {
	t.Parallel()
	h := StartStrict(t)
	dyn := e2efix.DynServer(t)
	h.Call("config_set", map[string]any{"insecure": true})
	if out := curlStatus(t, dyn.TLSBase()+"/?body=fas-tls-seed", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("seed curl got %q", out)
	}
	rec := h.WaitFlow("fas-tls-seed")
	h.Call("config_set", map[string]any{"insecure": false})
	wordlist := filepath.Join(t.TempDir(), "wl.txt")
	if err := os.WriteFile(wordlist, []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.CallErr("fas_guess", map[string]any{"flow_id": asStr(rec["id"]), "where": "url", "wordlists": []string{wordlist}}); err == "" {
		t.Fatal("fas_guess succeeded against self-signed origin with default insecure=false")
	}
	res := asMap(h.Call("fas_guess", map[string]any{"flow_id": asStr(rec["id"]), "where": "url", "wordlists": []string{wordlist}, "insecure": true}))
	if asInt(res["requests_sent"]) < 2 {
		t.Fatalf("fas_guess insecure=true override: %v", res)
	}
	h.Call("config_set", map[string]any{"insecure": true})
	res = asMap(h.Call("fas_guess", map[string]any{"flow_id": asStr(rec["id"]), "where": "url", "wordlists": []string{wordlist}}))
	if asInt(res["requests_sent"]) < 2 {
		t.Fatalf("fas_guess inherited insecure=true: %v", res)
	}
	if err := h.CallErr("fas_guess", map[string]any{"flow_id": asStr(rec["id"]), "where": "url", "wordlists": []string{wordlist}, "insecure": false}); err == "" {
		t.Fatal("fas_guess explicit insecure=false override succeeded against self-signed origin")
	}
}
