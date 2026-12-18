package e2e

// See ADR-0063, ADR-0067.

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
	h.WriteProjectConfig("upstream = " + strconv.Quote(rawURL) + "\n")
	return h.ReloadConfig()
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

func TestUpstreamSetRejectsUnsupportedSchemesAndMissingPort(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.WriteProjectConfig("upstream = \"socks4://127.0.0.1:1080\"\n")
	err := h.CallErr("config_reload", map[string]any{})
	if !strings.Contains(err, "unsupported upstream proxy scheme") {
		t.Fatalf("socks4: %q", err)
	}
	h.WriteProjectConfig("upstream = \"socks5://127.0.0.1\"\n")
	err = h.CallErr("config_reload", map[string]any{})
	if !strings.Contains(err, "explicit port") {
		t.Fatalf("socks5 missing port: %q", err)
	}
	h.WriteProjectConfig("upstream = \"127.0.0.1:3128\"\n")
	err = h.CallErr("config_reload", map[string]any{})
	if !strings.Contains(err, "scheme") {
		t.Fatalf("no scheme: %q", err)
	}
	r := asMap(h.Call("config_get", map[string]any{}))
	if r["upstream"] != "" {
		t.Fatalf("state changed by rejected reload: %v", r)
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

	r := upstreamSet(h, "", "")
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
	h.RemoveProjectConfig()
	r = h.ReloadConfig()
	if r["upstream"] != "" || !strings.Contains(asStr(r["note"]), "pooled origin connections were retired") {
		t.Fatalf("clear via file removal %v", r)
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
	h.WriteProjectConfig("insecure = true\n")
	h.ReloadConfig()
	if out := curlStatus(t, dyn.TLSBase()+"/?body=fas-tls-seed", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("seed curl got %q", out)
	}
	rec := h.WaitFlow("fas-tls-seed")
	h.WriteProjectConfig("insecure = false\n")
	h.ReloadConfig()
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
	h.WriteProjectConfig("insecure = true\n")
	h.ReloadConfig()
	res = asMap(h.Call("fas_guess", map[string]any{"flow_id": asStr(rec["id"]), "where": "url", "wordlists": []string{wordlist}}))
	if asInt(res["requests_sent"]) < 2 {
		t.Fatalf("fas_guess inherited insecure=true: %v", res)
	}
	if err := h.CallErr("fas_guess", map[string]any{"flow_id": asStr(rec["id"]), "where": "url", "wordlists": []string{wordlist}, "insecure": false}); err == "" {
		t.Fatal("fas_guess explicit insecure=false override succeeded against self-signed origin")
	}
}

type socks5LogEntry struct {
	Kind   string `json:"kind"`
	Atyp   string `json:"atyp"`
	Target string `json:"target"`
}

func socks5Log(t *testing.T, logPath string) []socks5LogEntry {
	t.Helper()
	if _, err := os.Stat(logPath); err != nil {
		return nil
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var entries []socks5LogEntry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var e socks5LogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("socks5 log line %q: %v", line, err)
		}
		entries = append(entries, e)
	}
	return entries
}

func socks5Has(entries []socks5LogEntry, kind, atyp, target string) bool {
	for _, e := range entries {
		if e.Kind == kind && (atyp == "" || e.Atyp == atyp) && (target == "" || e.Target == target) {
			return true
		}
	}
	return false
}

func TestSOCKS5UpstreamBrowserHTTPHTTPSAuthAndClear(t *testing.T) {
	t.Parallel()
	h := Start(t)
	site := e2efix.FixtureSite(t, []string{"index.html"}, "socks5-http-body")
	dyn := e2efix.DynServer(t)
	logPath := filepath.Join(t.TempDir(), "socks5.jsonl")
	sp := e2efix.SOCKS5Proxy(t, e2efix.SOCKS5Options{
		LogPath:     logPath,
		RequireAuth: "me:secret",
		Resolve:     map[string]string{"remote-only.test": "127.0.0.1"},
	})
	baseURL := "socks5://127.0.0.1:" + strconv.Itoa(sp.Port)
	proxy := h.ProxyURL()

	upstreamSet(h, baseURL, "")
	if out := curlStatus(t, "http://remote-only.test:"+strconv.Itoa(site.Port)+"/?marker=socks5-noauth", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "502" {
		t.Fatalf("unauthenticated socks5 got %q", out)
	}
	if !socks5Has(socks5Log(t, logPath), "reject", "", "") {
		t.Fatalf("socks5 proxy logged no reject: %v", socks5Log(t, logPath))
	}

	r := upstreamSet(h, baseURL, "me:secret")
	if r["upstream"] != "socks5://me:xxxxx@127.0.0.1:"+strconv.Itoa(sp.Port) {
		t.Fatalf("redacted socks5 upstream = %v", r)
	}
	if out := curlStatus(t, "http://remote-only.test:"+strconv.Itoa(site.Port)+site.Path+"/?marker=socks5-http-ok", proxy, "-w", "%{http_code}"); !strings.HasSuffix(out, "200") || !strings.Contains(out, "socks5-http-body") {
		t.Fatalf("socks5 plain http curl = %q", out)
	}
	h.WaitFlow("socks5-http-ok")

	bid, tid := h.OpenBrowser()
	h.Navigate(bid, tid, "https://remote-only.test:"+strconv.Itoa(dyn.Port)+"/?body=socks5-browser-https")
	h.WaitFlow("socks5-browser-https")

	r = upstreamSet(h, "socks5h://127.0.0.1:"+strconv.Itoa(sp.Port), "me:secret")
	if r["upstream"] != "socks5h://me:xxxxx@127.0.0.1:"+strconv.Itoa(sp.Port) {
		t.Fatalf("redacted socks5h upstream = %v", r)
	}
	h.Navigate(bid, tid, "https://remote-only.test:"+strconv.Itoa(dyn.Port)+"/?body=socks5h-browser-https")
	h.WaitFlow("socks5h-browser-https")

	entries := socks5Log(t, logPath)
	if !socks5Has(entries, "connect", "fqdn", "remote-only.test:"+strconv.Itoa(site.Port)) {
		t.Fatalf("socks5 log missing plain http fqdn connect: %v", entries)
	}
	if !socks5Has(entries, "connect", "fqdn", "remote-only.test:"+strconv.Itoa(dyn.Port)) {
		t.Fatalf("socks5 log missing https fqdn connect: %v", entries)
	}

	beforeClear := len(entries)
	upstreamSet(h, "", "")
	if out := curlStatus(t, site.Base()+"/?marker=socks5-cleared", proxy, "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("direct after clear got %q", out)
	}
	if after := len(socks5Log(t, logPath)); after != beforeClear {
		t.Fatalf("socks5 still saw traffic after clear: before=%d after=%d", beforeClear, after)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestSOCKS5AndHTTPUpstreamFASGuessAndRequestSend(t *testing.T) {
	t.Parallel()
	h := Start(t)
	site := e2efix.FixtureSite(t, []string{"index.html"}, "req-socks5-site")
	dyn := e2efix.DynServer(t)
	socksLogPath := filepath.Join(t.TempDir(), "socks5.jsonl")
	sp := e2efix.SOCKS5Proxy(t, e2efix.SOCKS5Options{
		LogPath:     socksLogPath,
		RequireAuth: "me:secret",
		Resolve:     map[string]string{"pivot-only.test": "127.0.0.1"},
	})
	upstreamSet(h, "socks5://127.0.0.1:"+strconv.Itoa(sp.Port), "me:secret")

	if out := curlStatus(t, "https://pivot-only.test:"+strconv.Itoa(dyn.Port)+"/?body=fas-socks5-seed", h.ProxyURL(), "-k", "-o", "/dev/null", "-w", "%{http_code}"); out != "200" {
		t.Fatalf("seed curl over socks5 got %q", out)
	}
	seedRec := h.WaitFlow("fas-socks5-seed")
	wordlist := filepath.Join(t.TempDir(), "wl.txt")
	if err := os.WriteFile(wordlist, []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fasRes := asMap(h.Call("fas_guess", map[string]any{
		"flow_id":   asStr(seedRec["id"]),
		"where":     "url",
		"wordlists": []string{wordlist},
	}))
	if asInt(fasRes["requests_sent"]) < 2 {
		t.Fatalf("fas_guess over socks5 = %v", fasRes)
	}
	runs, err := os.ReadFile(filepath.Join(h.DataDir, "fas", "runs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(runs), "secret") {
		t.Fatalf("runs.jsonl leaked socks5 secret: %s", runs)
	}

	h.Call("request_new", map[string]any{"name": "s5http", "host": "pivot-only.test", "protocol": "http", "port": site.Port})
	if err := os.WriteFile(filepath.Join(h.DataDir, "requests", "s5http", "request"), []byte("GET / HTTP/1.1\r\nHost: pivot-only.test\r\nConnection: close\r\n\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sent := asMap(h.Call("request_send", map[string]any{"name": "s5http"}))
	if asInt(sent["status_code"]) != 200 {
		t.Fatalf("request_send plain HTTP over socks5 = %v", sent)
	}
	if !socks5Has(socks5Log(t, socksLogPath), "connect", "fqdn", "pivot-only.test:"+strconv.Itoa(site.Port)) {
		t.Fatalf("request_send plain HTTP did not traverse socks5 with fqdn: %v", socks5Log(t, socksLogPath))
	}

	fpLogPath := filepath.Join(t.TempDir(), "fp.jsonl")
	fp := e2efix.ForwardProxy(t, fpLogPath, "me:pass")
	upstreamSet(h, "http://127.0.0.1:"+strconv.Itoa(fp.Port), "me:pass")
	h.Call("request_new", map[string]any{"name": "fphttp", "host": "127.0.0.1", "protocol": "http", "port": site.Port})
	if err := os.WriteFile(filepath.Join(h.DataDir, "requests", "fphttp", "request"), []byte("GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sentFP := asMap(h.Call("request_send", map[string]any{"name": "fphttp"}))
	if asInt(sentFP["status_code"]) != 200 {
		t.Fatalf("request_send plain HTTP over HTTP CONNECT = %v", sentFP)
	}
	wantConnect := "CONNECT 127.0.0.1:" + strconv.Itoa(site.Port)
	var sawConnect bool
	for _, e := range upstreamLog(t, fpLogPath) {
		if e.Kind == "connect" && strings.Contains(e.Line, wantConnect) {
			sawConnect = true
		}
	}
	if !sawConnect {
		t.Fatalf("request_send did not tunnel plain HTTP via CONNECT: %v", upstreamLog(t, fpLogPath))
	}

	upstreamSet(h, "http://127.0.0.1:"+strconv.Itoa(fp.Port), "")
	sentRejected := asMap(h.Call("request_send", map[string]any{"name": "fphttp"}))
	if sentRejected["status_code"] != nil || !strings.Contains(asStr(sentRejected["error"]), "407") {
		t.Fatalf("rejected HTTP CONNECT should record error flow without bypass: %v", sentRejected)
	}
}
