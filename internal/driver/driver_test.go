package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const interactionHTML = `<!doctype html>
<html><head><title>Interaction</title></head>
<body>
<main><section><div>
<button id="btn" onclick="window.clicks = (window.clicks || 0) + 1">Click me</button>
<input id="inp">
<input id="file" type="file">
<div id="hover" onmouseenter="this.dataset.hovered = '1'" style="width:40px;height:20px">hover</div>
<div id="coords" onclick="this.dataset.hit = '1'" style="position:absolute;left:200px;top:200px;width:50px;height:50px">coords</div>
</div></section></main>
</body></html>`

const frameHTML = `<!doctype html>
<html><head><title>Frames</title></head>
<body><p>main</p><iframe src="/child.html" title="child"></iframe></body></html>`

var chromeCandidates = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"}

func findChrome(t *testing.T) string {
	t.Helper()
	for _, name := range chromeCandidates {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("no Chrome or Chromium executable on PATH")
	return ""
}

func hangingServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		var held []net.Conn
		for {
			conn, err := ln.Accept()
			if err != nil {
				for _, c := range held {
					_ = c.Close()
				}
				return
			}
			held = append(held, conn)
		}
	}()
	return "http://" + ln.Addr().String() + "/never"
}

func testServer(t *testing.T) *httptest.Server {
	t.Helper()
	pages := map[string]string{
		"/interaction.html": interactionHTML,
		"/frames.html":      frameHTML,
		"/child.html":       `<!doctype html><html><head><title>Child</title></head><body><p>child</p></body></html>`,
		"/set-cookie.html":  `<!doctype html><html><head><title>Cookies</title></head><body>cookies</body></html>`,
		"/script.html":      `<!doctype html><html><head><title>Script</title><script src="/app.js"></script></head><body>script</body></html>`,
		"/app.js":           "window.appLoaded = true;\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set-cookie.html" {
			http.SetCookie(w, &http.Cookie{Name: "srv", Value: "1", Path: "/"})
		}
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/app.js" {
			w.Header().Set("Content-Type", "application/javascript")
		} else {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func launchOptions(t *testing.T, extra ...string) LaunchOptions {
	t.Helper()
	dir := t.TempDir()
	args := []string{
		"--headless=new",
		"--no-first-run",
		"--no-default-browser-check",
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--window-size=1280,720",
		"--hide-scrollbars",
		"--mute-audio",
		"--user-data-dir=" + dir,
		"--remote-debugging-pipe",
	}
	args = append(args, extra...)
	args = append(args, "about:blank")
	env := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if k == "DISPLAY" || k == "WAYLAND_DISPLAY" {
			continue
		}
		env[k] = v
	}
	return LaunchOptions{UserDataDir: dir, ExecutablePath: findChrome(t), Args: args, Env: env}
}

func startClient(t *testing.T) *Client {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	c, err := Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return c
}

func launch(t *testing.T, c *Client, extra ...string) (*Context, *Page) {
	t.Helper()
	ctx, err := c.LaunchPersistentContext(context.Background(), launchOptions(t, extra...))
	if err != nil {
		t.Fatalf("LaunchPersistentContext: %v", err)
	}
	pages, err := ctx.Pages()
	if err != nil || len(pages) == 0 {
		t.Fatalf("initial pages: %v %d", err, len(pages))
	}
	return ctx, pages[0]
}

var refPattern = regexp.MustCompile(`\[ref=((?:f\d+)?e\d+)\]`)

func refFor(t *testing.T, snapshot, linePattern string) string {
	t.Helper()
	re := regexp.MustCompile(linePattern)
	for _, line := range strings.Split(snapshot, "\n") {
		if re.MatchString(line) {
			m := refPattern.FindStringSubmatch(line)
			if m != nil {
				return m[1]
			}
		}
	}
	t.Fatalf("no ref for %q in snapshot:\n%s", linePattern, snapshot)
	return ""
}

func waitEvent(t *testing.T, ch <-chan map[string]any, what string) map[string]any {
	t.Helper()
	select {
	case p := <-ch:
		return p
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func TestStartMaterializesEmbeddedDriver(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	c, err := Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	version, err := embeddedVersion()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cache, "odda", "driver", version)
	for _, rel := range []string{"shim.js", "package.json", "node_modules/patchright/package.json", "node_modules/patchright-core/package.json", "node_modules/.package-lock.json"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("missing %s: %v", rel, err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(cache, "odda", "driver"))
	if len(entries) != 1 || entries[0].Name() != version {
		t.Errorf("cache holds %v, want only %s", entries, version)
	}
	var hello struct {
		Protocol int `json:"protocol"`
	}
	if err := c.call("hello", nil, &hello); err != nil || hello.Protocol != protocolVersion {
		t.Errorf("hello: %v %d", err, hello.Protocol)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if err := c.call("hello", nil, &hello); err == nil {
		t.Error("call after Close succeeded")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("driver dir removed by Close: %v", err)
	}
}

func TestStartWithoutNodeFails(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv(nodeMirrorEnv, "http://127.0.0.1:1")
	if _, err := Start(context.Background()); err == nil || !strings.Contains(err.Error(), "Node.js 20+ on PATH") || !strings.Contains(err.Error(), nodeEnv) {
		t.Errorf("Start without node: %v", err)
	}
}

func TestStartContextCancellationClosesClient(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	c, err := Start(ctx)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	cancel()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if err := c.call("hello", nil, nil); err != nil {
			if !strings.Contains(err.Error(), "exited") {
				t.Errorf("error after cancellation: %v", err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("client still alive after context cancellation")
}

func TestPageInteraction(t *testing.T) {
	c := startClient(t)
	srv := testServer(t)
	_, page := launch(t, c)
	if page.IsClosed() {
		t.Fatal("fresh page reports closed")
	}
	nav, err := page.Goto(srv.URL+"/interaction.html", 10*time.Second, "load")
	if err != nil {
		t.Fatalf("Goto: %v", err)
	}
	if nav == nil || nav.URL != srv.URL+"/interaction.html" || nav.Status != 200 {
		t.Errorf("navigation = %+v", nav)
	}
	if got, _ := page.Title(); got != "Interaction" {
		t.Errorf("title = %q", got)
	}
	if got, _ := page.URL(); got != srv.URL+"/interaction.html" {
		t.Errorf("url = %q", got)
	}
	v, err := page.EvaluateContext(context.Background(), "({n: 1 + 1, s: 'x', b: true, nil: null, u: undefined, arr: [1, 'a'], win: typeof window.__oddaWrap})")
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	obj, ok := v.(map[string]any)
	if !ok || obj["n"] != float64(2) || obj["s"] != "x" || obj["b"] != true || obj["nil"] != nil || obj["u"] != nil || obj["win"] != "undefined" {
		t.Errorf("evaluate = %#v", v)
	}
	if obj["arr"].([]any)[0] != float64(1) {
		t.Errorf("arr = %#v", obj["arr"])
	}
	if v, err := page.EvaluateContext(context.Background(), "window.__x = 7"); err != nil || v != float64(7) {
		t.Errorf("assignment evaluate = %#v %v", v, err)
	}
	if v, err := page.EvaluateContext(context.Background(), "() => window.__x"); err != nil || v != float64(7) {
		t.Errorf("function expression evaluate = %#v %v", v, err)
	}
	if v, err := page.EvaluateContext(context.Background(), "window.__x"); err != nil || v != float64(7) {
		t.Errorf("main world read = %#v %v", v, err)
	}
	dpr, _ := page.EvaluateContext(context.Background(), "window.devicePixelRatio")
	if n, ok := dpr.(float64); !ok || n <= 0 {
		t.Errorf("devicePixelRatio = %#v", dpr)
	}
	if v, err := page.EvaluateContext(context.Background(), "await Promise.resolve(41)"); err != nil || v != float64(41) {
		t.Errorf("await evaluate = %#v %v", v, err)
	}
	if v, err := page.EvaluateContext(context.Background(), "const r = await Promise.resolve(41); return r + 1"); err != nil || v != float64(42) {
		t.Errorf("awaiting statement list = %#v %v", v, err)
	}
	if v, err := page.EvaluateContext(context.Background(), "let a = 1; a + 1"); err != nil || v != float64(2) {
		t.Errorf("statement list evaluate = %#v %v", v, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = page.EvaluateContext(ctx, "new Promise(() => {})")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Errorf("deadline = %v after %v", err, time.Since(start))
	}

	snapshot, err := page.AriaSnapshot(AriaSnapshotOptions{Mode: "ai"})
	if err != nil {
		t.Fatalf("AriaSnapshot: %v", err)
	}
	if !strings.Contains(snapshot, "[ref=") || !strings.Contains(snapshot, `- button "Click me"`) || strings.Contains(snapshot, "[box=") {
		t.Errorf("snapshot = %q", snapshot)
	}
	boxed, err := page.AriaSnapshot(AriaSnapshotOptions{Mode: "ai", Boxes: true})
	if err != nil || !strings.Contains(boxed, "[box=") {
		t.Errorf("boxed snapshot = %q %v", boxed, err)
	}
	depth := 1
	shallow, err := page.AriaSnapshot(AriaSnapshotOptions{Mode: "ai", Depth: &depth})
	if err != nil || len(strings.Split(shallow, "\n")) >= len(strings.Split(snapshot, "\n")) {
		t.Errorf("depth=1 snapshot not shallower: %q %v", shallow, err)
	}
	two := 2
	if depth2, err := page.AriaSnapshot(AriaSnapshotOptions{Mode: "ai", Depth: &two}); err != nil || len(strings.Split(depth2, "\n")) <= len(strings.Split(shallow, "\n")) {
		t.Errorf("depth=2 snapshot not deeper than depth=1: %q %v", depth2, err)
	}

	if err := page.LocatorByAriaRef(refFor(t, snapshot, `- button "Click me"`)).Click(5 * time.Second); err != nil {
		t.Fatalf("click: %v", err)
	}
	if v, _ := page.EvaluateContext(context.Background(), "window.clicks"); v != float64(1) {
		t.Errorf("clicks = %#v", v)
	}
	if err := page.LocatorByAriaRef(refFor(t, snapshot, `- textbox`)).Fill("hello", 5*time.Second); err != nil {
		t.Fatalf("fill: %v", err)
	}
	if v, _ := page.EvaluateContext(context.Background(), "document.getElementById('inp').value"); v != "hello" {
		t.Errorf("input value = %#v", v)
	}
	if err := page.LocatorByAriaRef(refFor(t, snapshot, `- textbox`)).Hover(5 * time.Second); err != nil {
		t.Fatalf("hover: %v", err)
	}
	if v, _ := page.EvaluateContext(context.Background(), "document.getElementById('inp').matches(':hover')"); v != true {
		t.Errorf("hover state = %#v", v)
	}
	upload := filepath.Join(t.TempDir(), "upload.txt")
	if err := os.WriteFile(upload, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := page.LocatorByAriaRef(refFor(t, snapshot, `- button "Choose File"`)).SetInputFiles([]string{upload}, 5*time.Second); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if v, _ := page.EvaluateContext(context.Background(), "document.getElementById('file').files[0].name"); v != "upload.txt" {
		t.Errorf("uploaded file = %#v", v)
	}
	if err := page.MouseMove(205, 205); err != nil {
		t.Fatalf("MouseMove: %v", err)
	}
	if err := page.MouseClick(205, 205); err != nil {
		t.Fatalf("MouseClick: %v", err)
	}
	if v, _ := page.EvaluateContext(context.Background(), "document.getElementById('coords').dataset.hit"); v != "1" {
		t.Errorf("coordinate click = %#v", v)
	}

	dims, _ := page.EvaluateContext(context.Background(), "[innerWidth, innerHeight]")
	xy, _ := dims.([]any)
	if len(xy) != 2 {
		t.Fatalf("viewport = %#v", dims)
	}
	wantW, wantH := int(xy[0].(float64)), int(xy[1].(float64))
	jpegData, err := page.Screenshot("jpeg")
	if err != nil {
		t.Fatalf("screenshot jpeg: %v", err)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpegData)); err != nil {
		t.Errorf("screenshot is not a JPEG: %v", err)
	} else if cfg.Width != wantW || cfg.Height != wantH {
		t.Errorf("jpeg size = %dx%d, viewport %dx%d", cfg.Width, cfg.Height, wantW, wantH)
	}
	pngData, err := page.Screenshot("png")
	if err != nil {
		t.Fatalf("screenshot png: %v", err)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(pngData)); err != nil {
		t.Errorf("screenshot is not a PNG: %v", err)
	}
	if _, err := page.Screenshot("gif"); err == nil {
		t.Error("gif screenshot succeeded")
	}
}

func TestEvaluateErrorsCarryPlaywrightText(t *testing.T) {
	c := startClient(t)
	_, page := launch(t, c)
	_, err := page.EvaluateContext(context.Background(), "throw new Error('boom')")
	var perr *Error
	if !errors.As(err, &perr) || perr.Name != "Error" || !strings.HasPrefix(err.Error(), "Page.evaluate: Error: boom") {
		t.Errorf("evaluate error = %#v", err)
	}
	_, err = page.Goto(hangingServer(t), 500*time.Millisecond, "load")
	if !errors.As(err, &perr) || perr.Name != "TimeoutError" || !strings.Contains(strings.ToLower(err.Error()), "timeout") {
		t.Errorf("goto timeout error = %#v", err)
	}
	err = page.LocatorByAriaRef("e999").Click(300 * time.Millisecond)
	if !errors.As(err, &perr) || perr.Name != "TimeoutError" {
		t.Errorf("locator timeout error = %#v", err)
	}
	if nav, err := page.Goto("about:blank", 5*time.Second, "load"); err != nil || nav != nil {
		t.Errorf("about:blank navigation = %#v %v", nav, err)
	}
}

func TestWaitForFunction(t *testing.T) {
	c := startClient(t)
	_, page := launch(t, c)
	fn := "() => { try { const v = (" + "window.__v" + "); return v ? v : false; } catch (e) { return false; } }"
	go func() {
		_, _ = page.EvaluateContext(context.Background(), "setTimeout(() => { window.__v = {ok: 42}; }, 200)")
	}()
	v, err := page.WaitForFunction(fn, nil, 5*time.Second)
	if err != nil {
		t.Fatalf("WaitForFunction: %v", err)
	}
	if obj, ok := v.(map[string]any); !ok || obj["ok"] != float64(42) {
		t.Errorf("value = %#v", v)
	}
	start := time.Now()
	_, err = page.WaitForFunction("() => false", nil, 400*time.Millisecond)
	var perr *Error
	if !errors.As(err, &perr) || perr.Name != "TimeoutError" || time.Since(start) > 5*time.Second {
		t.Errorf("timeout error = %#v after %v", err, time.Since(start))
	}
	v, err = page.WaitForFunction("(arg) => arg.answer", map[string]any{"answer": 42}, 5*time.Second)
	if err != nil || v != float64(42) {
		t.Errorf("arg value = %#v %v", v, err)
	}
	_, _ = page.EvaluateContext(context.Background(), "window.__later = undefined; setTimeout(() => { window.__later = 42; }, 200)")
	start = time.Now()
	for _, fn := range []string{
		"async () => { try { const v = await (new Promise((resolve) => setTimeout(() => resolve(window.__later), 5))); return v ? v : false; } catch (e) { return false; } }",
		"async () => { try { const v = await (await new Promise((resolve) => setTimeout(() => resolve(window.__later), 5))); return v ? v : false; } catch (e) { return false; } }",
	} {
		if v, err = page.WaitForFunction(fn, nil, 5*time.Second); err != nil || v != float64(42) || time.Since(start) < 200*time.Millisecond {
			t.Errorf("promise wait %s = %#v %v after %v", fn, v, err, time.Since(start))
		}
	}
}

func TestWaitForFunctionSurvivesNavigation(t *testing.T) {
	c := startClient(t)
	_, page := launch(t, c)
	srv := testServer(t)
	fn := "async () => { try { const v = await (location.pathname === '/child.html' ? 'arrived' : await (location.href = '" + srv.URL + "/child.html', new Promise(() => {}))); return v ? v : false; } catch (e) { return false; } }"
	v, err := page.WaitForFunction(fn, nil, 10*time.Second)
	if err != nil || v != "arrived" {
		t.Fatalf("WaitForFunction across a navigation = %#v, %v", v, err)
	}
}

func TestCDPSessions(t *testing.T) {
	c := startClient(t)
	srv := testServer(t)
	ctx, page := launch(t, c)
	parsed := make(chan map[string]any, 256)
	sess, err := ctx.NewCDPSession(page)
	if err != nil {
		t.Fatalf("NewCDPSession: %v", err)
	}
	off := sess.On("Debugger.scriptParsed", func(params map[string]any) { parsed <- params })
	if _, err := sess.Send("Debugger.enable", nil); err != nil {
		t.Fatalf("Debugger.enable: %v", err)
	}
	res, err := sess.Send("Runtime.evaluate", map[string]any{"expression": "6 * 7", "returnByValue": true})
	if err != nil {
		t.Fatalf("Runtime.evaluate: %v", err)
	}
	inner, _ := res["result"].(map[string]any)
	if inner["value"] != float64(42) {
		t.Errorf("Runtime.evaluate = %#v", res)
	}
	if _, err := page.Goto(srv.URL+"/script.html", 10*time.Second, "load"); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(15 * time.Second)
	var sawScript bool
	for !sawScript {
		select {
		case p := <-parsed:
			if strings.HasSuffix(fmt.Sprint(p["url"]), "/app.js") {
				sawScript = true
				if p["scriptId"] == "" {
					t.Errorf("scriptParsed params = %#v", p)
				}
			}
		case <-deadline:
			t.Fatal("no Debugger.scriptParsed for the page")
		}
	}
	off()
	browser, err := ctx.NewBrowserCDPSession()
	if err != nil {
		t.Fatalf("NewBrowserCDPSession: %v", err)
	}
	res, err = browser.Send("Browser.getVersion", nil)
	if err != nil || !strings.Contains(fmt.Sprint(res["product"]), "Chrome/") {
		t.Errorf("Browser.getVersion = %#v %v", res, err)
	}
	if _, err := browser.Send("No.suchMethod", nil); err == nil {
		t.Error("unknown CDP method succeeded")
	}
	if err := sess.Detach(); err != nil {
		t.Errorf("Detach: %v", err)
	}
	if err := browser.Detach(); err != nil {
		t.Errorf("browser Detach: %v", err)
	}
}

func TestCookies(t *testing.T) {
	c := startClient(t)
	srv := testServer(t)
	ctx, page := launch(t, c)
	if err := ctx.AddCookies([]Cookie{
		{Name: "a", Value: "1", URL: srv.URL},
		{Name: "b", Value: "2", Domain: "127.0.0.1", Path: "/", HTTPOnly: true, SameSite: "Lax"},
		{Name: "c", Value: "3", URL: "http://other.invalid/"},
	}); err != nil {
		t.Fatalf("AddCookies: %v", err)
	}
	all, err := ctx.Cookies()
	if err != nil || len(all) != 3 {
		t.Fatalf("Cookies = %#v %v", all, err)
	}
	ours, err := ctx.Cookies(srv.URL)
	if err != nil || len(ours) != 2 {
		t.Fatalf("Cookies(url) = %#v %v", ours, err)
	}
	var b Cookie
	for _, ck := range ours {
		if ck.Name == "b" {
			b = ck
		}
	}
	if b.Value != "2" || b.Domain != "127.0.0.1" || b.Path != "/" || !b.HTTPOnly || b.Secure || b.SameSite != "Lax" || b.Expires != -1 {
		t.Errorf("cookie b = %+v", b)
	}
	encoded, _ := json.Marshal(b)
	if !strings.Contains(string(encoded), `"httpOnly":true`) || !strings.Contains(string(encoded), `"secure":false`) || !strings.Contains(string(encoded), `"expires":-1`) {
		t.Errorf("cookie json = %s", encoded)
	}
	if _, err := page.Goto(srv.URL+"/set-cookie.html", 10*time.Second, "load"); err != nil {
		t.Fatal(err)
	}
	all, _ = ctx.Cookies()
	names := map[string]bool{}
	for _, ck := range all {
		names[ck.Name] = true
	}
	if !names["srv"] || len(all) != 4 {
		t.Errorf("jar after server cookie = %#v", all)
	}
	if err := ctx.ClearCookies(ClearCookiesOptions{Name: "a"}); err != nil {
		t.Fatalf("ClearCookies: %v", err)
	}
	all, _ = ctx.Cookies()
	if len(all) != 3 {
		t.Errorf("jar after clear = %#v", all)
	}
	if err := ctx.ClearCookies(ClearCookiesOptions{Domain: "other.invalid"}); err != nil {
		t.Fatal(err)
	}
	all, _ = ctx.Cookies()
	if len(all) != 2 {
		t.Errorf("jar after domain clear = %#v", all)
	}
	if err := ctx.ClearCookies(ClearCookiesOptions{}); err != nil {
		t.Fatal(err)
	}
	all, _ = ctx.Cookies()
	if len(all) != 0 {
		t.Errorf("jar after clear all = %#v", all)
	}
	if err := ctx.AddCookies([]Cookie{{Name: "bad", Value: "v", Domain: "127.0.0.1"}}); err == nil {
		t.Error("cookie without url or domain/path accepted")
	}
}

func TestDialogs(t *testing.T) {
	c := startClient(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>Dialogs</title></head><body>
<button id="alert" onclick="alert('alert-message'); window.afterAlert = 'done'">Alert me</button>
<button id="confirm" onclick="window.confirmResult = confirm('confirm-message')">Confirm me</button>
<button id="prompt" onclick="window.promptResult = prompt('prompt-message', 'default')">Prompt me</button>
</body></html>`)
	}))
	t.Cleanup(srv.Close)
	_, page := launch(t, c)
	dialogs := make(chan map[string]any, 16)
	if _, err := page.Goto(srv.URL+"/", 10*time.Second, "load"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := page.AriaSnapshot(AriaSnapshotOptions{Mode: "ai"})
	if err != nil {
		t.Fatal(err)
	}
	alertRef := refFor(t, snapshot, `- button "Alert me"`)
	clickDone := make(chan error, 1)
	go func() { clickDone <- page.LocatorByAriaRef(alertRef).Click(20 * time.Second) }()

	// See ADR-0022.
	time.Sleep(500 * time.Millisecond)
	off := page.On("dialog", func(params map[string]any) { dialogs <- params })
	dlg := waitEvent(t, dialogs, "buffered alert dialog")
	id, _ := dlg["id"].(string)
	if id == "" || dlg["type"] != "alert" || dlg["message"] != "alert-message" || dlg["defaultValue"] != "" {
		t.Errorf("dialog = %#v", dlg)
	}
	select {
	case err := <-clickDone:
		t.Fatalf("click finished while the dialog was open: %v", err)
	default:
	}
	if title, err := page.Title(); err != nil || title != "" {
		t.Errorf("title during dialog = %q %v", title, err)
	}
	if err := page.AcceptDialog(id, ""); err != nil {
		t.Fatalf("AcceptDialog: %v", err)
	}
	if err := <-clickDone; err != nil {
		t.Fatalf("click after accept: %v", err)
	}
	if v, _ := page.EvaluateContext(context.Background(), "window.afterAlert"); v != "done" {
		t.Errorf("page resumed with %#v", v)
	}
	if err := page.AcceptDialog(id, ""); err == nil || !strings.Contains(err.Error(), "already handled") {
		t.Errorf("stale accept = %v", err)
	}

	confirmRef := refFor(t, snapshot, `- button "Confirm me"`)
	go func() { clickDone <- page.LocatorByAriaRef(confirmRef).Click(20 * time.Second) }()
	dlg = waitEvent(t, dialogs, "confirm dialog")
	if dlg["type"] != "confirm" || dlg["message"] != "confirm-message" {
		t.Errorf("confirm = %#v", dlg)
	}
	if err := page.DismissDialog(dlg["id"].(string)); err != nil {
		t.Fatalf("DismissDialog: %v", err)
	}
	if err := <-clickDone; err != nil {
		t.Fatal(err)
	}
	if v, _ := page.EvaluateContext(context.Background(), "window.confirmResult"); v != false {
		t.Errorf("dismissed confirm = %#v", v)
	}

	promptRef := refFor(t, snapshot, `- button "Prompt me"`)
	go func() { clickDone <- page.LocatorByAriaRef(promptRef).Click(20 * time.Second) }()
	dlg = waitEvent(t, dialogs, "prompt dialog")
	if dlg["type"] != "prompt" || dlg["defaultValue"] != "default" {
		t.Errorf("prompt = %#v", dlg)
	}
	if err := page.AcceptDialog(dlg["id"].(string), "typed"); err != nil {
		t.Fatalf("AcceptDialog(promptText): %v", err)
	}
	if err := <-clickDone; err != nil {
		t.Fatal(err)
	}
	if v, _ := page.EvaluateContext(context.Background(), "window.promptResult"); v != "typed" {
		t.Errorf("accepted prompt = %#v", v)
	}
	off()
	if err := page.AcceptDialog("nope", ""); err == nil {
		t.Error("unknown dialog accepted")
	}
	if title, err := page.Title(); err != nil || title != "Dialogs" {
		t.Errorf("title after dialogs = %q %v", title, err)
	}
}

func TestPageEvents(t *testing.T) {
	c := startClient(t)
	srv := testServer(t)
	_, page := launch(t, c)
	type event struct {
		name   string
		params map[string]any
	}
	events := make(chan event, 64)
	page.On("framenavigated", func(params map[string]any) { events <- event{"framenavigated", params} })
	page.On("close", func(params map[string]any) { events <- event{"close", params} })
	next := func() event {
		t.Helper()
		select {
		case ev := <-events:
			return ev
		case <-time.After(15 * time.Second):
			t.Fatal("timed out waiting for a page event")
			return event{}
		}
	}
	if _, err := page.Goto(srv.URL+"/frames.html", 10*time.Second, "load"); err != nil {
		t.Fatal(err)
	}
	mainFrame, childFrame := false, false
	for !mainFrame || !childFrame {
		ev := next()
		if ev.name != "framenavigated" {
			t.Fatalf("unexpected %s event", ev.name)
		}
		parent := ev.params["parentFrame"]
		switch {
		case parent == nil:
			mainFrame = true
			if ev.params["url"] != srv.URL+"/frames.html" {
				t.Errorf("main frame = %#v", ev.params)
			}
		case ev.params["url"] == srv.URL+"/child.html":
			childFrame = true
			if p, ok := parent.(map[string]any); !ok || p["url"] != srv.URL+"/frames.html" {
				t.Errorf("child frame parent = %#v", parent)
			}
		}
	}
	if page.IsClosed() {
		t.Fatal("page closed before Close")
	}
	if err := page.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !page.IsClosed() {
		t.Error("page not marked closed")
	}
	if ev := next(); ev.name != "close" || len(ev.params) != 0 {
		t.Errorf("close event = %#v", ev)
	}
	if err := page.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := page.Title(); err == nil || !strings.Contains(err.Error(), "has been closed") {
		t.Errorf("title on closed page = %v", err)
	}
	if url, err := page.URL(); err != nil || url != srv.URL+"/frames.html" {
		t.Errorf("url on closed page = %q %v", url, err)
	}
}

func TestTwoContextsOnOneClient(t *testing.T) {
	c := startClient(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/a.html":
			fmt.Fprint(w, `<!doctype html><title>A</title><body><button onclick="window.open('/popup.html')">open</button></body>`)
		default:
			fmt.Fprint(w, `<!doctype html><title>popup</title><body>popup</body>`)
		}
	}))
	t.Cleanup(srv.Close)
	ctxA, pageA := launch(t, c)
	ctxB, pageB := launch(t, c)
	popup := make(chan *Page, 4)
	ctxA.OnPage(func(p *Page) { popup <- p })
	if _, err := pageA.Goto(srv.URL+"/a.html", 10*time.Second, "load"); err != nil {
		t.Fatal(err)
	}
	if _, err := pageB.Goto(srv.URL+"/b.html", 10*time.Second, "load"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if v, err := pageA.EvaluateContext(context.Background(), "'A' + 1"); err != nil || v != "A1" {
			t.Errorf("pageA evaluate = %#v %v", v, err)
		}
	}()
	go func() {
		defer wg.Done()
		if v, err := pageB.EvaluateContext(context.Background(), "'B' + 2"); err != nil || v != "B2" {
			t.Errorf("pageB evaluate = %#v %v", v, err)
		}
	}()
	wg.Wait()
	snapshot, err := pageA.AriaSnapshot(AriaSnapshotOptions{Mode: "ai"})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = pageA.LocatorByAriaRef(refFor(t, snapshot, `- button "open"`)).Click(10 * time.Second) }()
	var newPage *Page
	select {
	case newPage = <-popup:
	case <-time.After(15 * time.Second):
		t.Fatal("no OnPage for popup")
	}
	pagesA, err := ctxA.Pages()
	if err != nil || len(pagesA) != 2 || pagesA[0] != pageA || pagesA[1] != newPage {
		t.Errorf("pages of A = %v %v", pagesA, err)
	}
	pagesB, _ := ctxB.Pages()
	if len(pagesB) != 1 || pagesB[0] != pageB {
		t.Errorf("pages of B = %v", pagesB)
	}
	created, err := ctxB.NewPage()
	if err != nil || created == nil || created.ctx != ctxB {
		t.Errorf("NewPage = %v %v", created, err)
	}
	if err := ctxA.Close(); err != nil {
		t.Fatalf("close A: %v", err)
	}
	if !pageA.IsClosed() || !newPage.IsClosed() || pageB.IsClosed() {
		t.Errorf("closed flags: a=%v popup=%v b=%v", pageA.IsClosed(), newPage.IsClosed(), pageB.IsClosed())
	}
	pagesA, _ = ctxA.Pages()
	if len(pagesA) != 0 {
		t.Errorf("pages of closed A = %v", pagesA)
	}
	if _, err := pageB.EvaluateContext(context.Background(), "'still ' + 'alive'"); err != nil {
		t.Errorf("B after closing A: %v", err)
	}
	if err := ctxB.Close(); err != nil {
		t.Errorf("close B: %v", err)
	}
	if !pageB.IsClosed() {
		t.Error("B not marked closed")
	}
	if _, err := ctxB.NewPage(); err == nil {
		t.Error("NewPage on closed context succeeded")
	}
}

func TestLaunchFailures(t *testing.T) {
	c := startClient(t)
	o := launchOptions(t)
	o.ExecutablePath = filepath.Join(t.TempDir(), "missing-chrome")
	if _, err := c.LaunchPersistentContext(context.Background(), o); err == nil {
		t.Fatal("launch with missing executable succeeded")
	}
	relative := LaunchOptions{UserDataDir: "relative", ExecutablePath: findChrome(t), Args: launchOptions(t).Args}
	if _, err := c.LaunchPersistentContext(context.Background(), relative); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("relative UserDataDir: %v", err)
	}
	o = launchOptions(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.LaunchPersistentContext(ctx, o); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled launch = %v", err)
	}
	waitForBrowserExit(t, chromePID(t, o.UserDataDir))
}

func chromePID(t *testing.T, userDataDir string) int {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		target, err := os.Readlink(filepath.Join(userDataDir, "SingletonLock"))
		if err == nil {
			pid, err := strconv.Atoi(target[strings.LastIndex(target, "-")+1:])
			if err == nil {
				return pid
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("Chrome did not lock its profile")
	return 0
}

func waitForBrowserExit(t *testing.T, pid int) {
	t.Helper()
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if proc.Signal(syscall.Signal(0)) != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("Chrome pid %d still running", pid)
}

func TestKilledDriverTakesBrowserDown(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	c, err := Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	o := launchOptions(t)
	ctx, err := c.LaunchPersistentContext(context.Background(), o)
	if err != nil {
		t.Fatalf("LaunchPersistentContext: %v", err)
	}
	pid := chromePID(t, o.UserDataDir)
	if err := c.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitForBrowserExit(t, pid)
	if err := ctx.Close(); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Errorf("Close on a dead driver = %v", err)
	}
	if err := c.Close(); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Errorf("client Close = %v", err)
	}
}
