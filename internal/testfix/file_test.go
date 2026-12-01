package testfix

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFileServer(t *testing.T) {
	dir := writeSite(t, map[string]string{"index.html": "<p>root</p>", "sub.txt": "sub"})
	srv := FileServer(t, dir)
	resp, body := get(t, http.DefaultClient, srv.Base()+"/")
	if resp.StatusCode != 200 || !strings.Contains(body, "<p>root</p>") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("index: status=%d type=%q body=%q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	resp, body = get(t, http.DefaultClient, srv.Base()+"/sub.txt")
	if resp.StatusCode != 200 || body != "sub" {
		t.Errorf("sub.txt: status=%d body=%q", resp.StatusCode, body)
	}
	resp, body = get(t, http.DefaultClient, srv.Base()+"/index.html")
	if resp.StatusCode != 200 || !strings.Contains(body, "<p>root</p>") {
		t.Errorf("index.html by name: status=%d body=%q, want 200 like http.server (no redirect)", resp.StatusCode, body)
	}
	resp, _ = get(t, http.DefaultClient, srv.Base()+"/missing")
	if resp.StatusCode != 404 {
		t.Errorf("missing: status = %d, want 404", resp.StatusCode)
	}
	srv.Stop()
	if _, err := http.Get(srv.Base() + "/"); err == nil {
		t.Errorf("server still serving after Stop")
	}
}

func TestFixtureSite(t *testing.T) {
	fx := FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	if fx.Path != "/site1" {
		t.Errorf("Path = %q, want /site1", fx.Path)
	}
	if want := "http://" + net.JoinHostPort(loopback, strconv.Itoa(fx.Port)) + "/site1"; fx.Base() != want {
		t.Errorf("Base() = %q, want %q", fx.Base(), want)
	}
	want, err := os.ReadFile(filepath.Join(FixturesDir(), "dialogs.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	resp, body := get(t, http.DefaultClient, fx.Base()+"/dialogs.html")
	if resp.StatusCode != 200 || body != string(want) {
		t.Errorf("dialogs.html: status=%d body=%q", resp.StatusCode, body)
	}
	resp, body = get(t, http.DefaultClient, fx.Base()+"/")
	if resp.StatusCode != 200 || !strings.Contains(body, `<button id="btn">`) {
		t.Errorf("index: status=%d body=%q", resp.StatusCode, body)
	}
	resp, _ = get(t, http.DefaultClient, fx.Base()+"/missing.html")
	if resp.StatusCode != 404 {
		t.Errorf("missing: status = %d, want 404", resp.StatusCode)
	}

	custom := FixtureSite(t, nil, "<!doctype html><html><body>ok</body></html>")
	resp, body = get(t, http.DefaultClient, custom.Base()+"/")
	if resp.StatusCode != 200 || body != "<!doctype html><html><body>ok</body></html>" {
		t.Errorf("index_body: status=%d body=%q", resp.StatusCode, body)
	}

	both := FixtureSite(t, []string{"dialogs.html"}, "<p>both</p>")
	resp, body = get(t, http.DefaultClient, both.Base()+"/")
	if resp.StatusCode != 200 || body != "<p>both</p>" {
		t.Errorf("index_body with files: status=%d body=%q", resp.StatusCode, body)
	}
	resp, body = get(t, http.DefaultClient, both.Base()+"/dialogs.html")
	if resp.StatusCode != 200 || body != string(want) {
		t.Errorf("dialogs.html beside index_body: status=%d body=%q", resp.StatusCode, body)
	}
}

func TestSlowLoadServer(t *testing.T) {
	dir := writeSite(t, map[string]string{"page.html": "<html>slow</html>"})
	srv := SlowLoadServer(t, dir)
	resp, body := get(t, http.DefaultClient, srv.Base()+"/page.html")
	if resp.StatusCode != 200 || body != "<html>slow</html>" {
		t.Errorf("page: status=%d body=%q", resp.StatusCode, body)
	}

	start := time.Now()
	resp, body = get(t, http.DefaultClient, srv.Base()+"/slow-image?sleep=0.5")
	elapsed := time.Since(start)
	if elapsed < 500*time.Millisecond {
		t.Errorf("slow-image returned after %v, want >= 500ms", elapsed)
	}
	if !bytes.HasPrefix(slowPNG, []byte("\x89PNG\r\n\x1a\n")) {
		t.Errorf("slowPNG is not a PNG")
	}
	if resp.StatusCode != 200 || body != string(slowPNG) {
		t.Errorf("slow-image: status=%d body=%x", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if resp.ContentLength != int64(len(slowPNG)) {
		t.Errorf("Content-Length = %d, want %d", resp.ContentLength, len(slowPNG))
	}

	start = time.Now()
	resp, body = get(t, http.DefaultClient, srv.Base()+"/slow-image")
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Errorf("slow-image without sleep took %v", elapsed)
	}
	if resp.StatusCode != 200 || body != string(slowPNG) {
		t.Errorf("fast slow-image: status=%d body=%x", resp.StatusCode, body)
	}

	head, _ := http.NewRequest(http.MethodHead, srv.Base()+"/slow-image", nil)
	hresp, err := http.DefaultClient.Do(head)
	if err != nil {
		t.Fatalf("HEAD slow-image: %v", err)
	}
	io.Copy(io.Discard, hresp.Body)
	hresp.Body.Close()
	if hresp.StatusCode != 404 {
		t.Errorf("HEAD slow-image: status = %d, want 404 (file server path)", hresp.StatusCode)
	}
}
