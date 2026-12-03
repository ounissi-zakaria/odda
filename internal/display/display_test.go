package display

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func requireXvnc(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("Xvnc"); err != nil {
		t.Skip("Xvnc not on PATH")
	}
}

func readBanner(t *testing.T, port int) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", net.JoinHostPort(rfbTarget, strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		t.Fatalf("rfb dial: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 12)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("rfb banner: %v", err)
	}
	return string(buf)
}

func portClosed(t *testing.T, port int) bool {
	t.Helper()
	c, err := net.DialTimeout("tcp", net.JoinHostPort(rfbTarget, strconv.Itoa(port)), 300*time.Millisecond)
	if err != nil {
		return true
	}
	c.Close()
	return false
}

func TestNewServesNoVNCAndPipesRFB(t *testing.T) {
	requireXvnc(t)
	d, err := New("127.0.0.1", 640, 480)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if !regexp.MustCompile(`^:\d+$`).MatchString(d.Display()) {
		t.Fatalf("display = %q", d.Display())
	}
	if got, want := d.Env(), map[string]string{"DISPLAY": d.Display()}; got["DISPLAY"] != want["DISPLAY"] || len(got) != 1 {
		t.Fatalf("Env = %v", got)
	}
	if want := fmt.Sprintf("vnc://127.0.0.1:%d", d.RFBPort()); d.VNCURL() != want {
		t.Fatalf("VNCURL = %q, want %q", d.VNCURL(), want)
	}
	if want := fmt.Sprintf("http://127.0.0.1:%d/vnc.html", d.HTTPPort()); d.NoVNCURL() != want {
		t.Fatalf("NoVNCURL = %q, want %q", d.NoVNCURL(), want)
	}
	if d.RFBPort() == d.HTTPPort() {
		t.Fatal("rfb and http ports collide")
	}
	if got := readBanner(t, d.RFBPort()); !strings.HasPrefix(got, "RFB ") {
		t.Fatalf("raw rfb banner = %q", got)
	}

	resp, err := http.Get(d.NoVNCURL())
	if err != nil {
		t.Fatalf("GET vnc.html: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "noVNC") {
		t.Fatalf("vnc.html: status %d, %d bytes", resp.StatusCode, len(body))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("vnc.html content-type %q", ct)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", d.HTTPPort())
	for path, wantCT := range map[string]string{
		"/app/ui.js":                            "text/javascript",
		"/app/styles/base.css":                  "text/css",
		"/app/images/icons/novnc.ico":           "image/x-icon",
		"/core/rfb.js":                          "text/javascript",
		"/third_party/pako/lib/zlib/inflate.js": "text/javascript",
	} {
		r, err := http.Get(base + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), wantCT) {
			t.Fatalf("GET %s: status %d, content-type %q", path, r.StatusCode, r.Header.Get("Content-Type"))
		}
	}
	r, err := http.Get(base + "/no-such-file.js")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 404 {
		t.Fatalf("missing asset: status %d", r.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, fmt.Sprintf("ws://127.0.0.1:%d/websockify", d.HTTPPort()), nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")
	c.SetReadLimit(-1)
	_, banner, err := c.Read(ctx)
	if err != nil || !strings.HasPrefix(string(banner), "RFB 003.") {
		t.Fatalf("ws banner = %q, err = %v", banner, err)
	}
	if err := c.Write(ctx, websocket.MessageBinary, []byte("RFB 003.008\n")); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	_, sec, err := c.Read(ctx)
	if err != nil || len(sec) < 2 || sec[0] != 1 || sec[1] != 1 {
		t.Fatalf("security types = %v, err = %v", sec, err)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")

	rfbPort, httpPort, displayNum := d.RFBPort(), d.HTTPPort(), strings.TrimPrefix(d.Display(), ":")
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if !portClosed(t, rfbPort) || !portClosed(t, httpPort) {
		t.Fatal("ports still open after Close")
	}
	if _, err := os.Stat(fmt.Sprintf("/tmp/.X%s-lock", displayNum)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Xvnc lock survived Close: %v", err)
	}
}

func TestReapStaleDisplay(t *testing.T) {
	num := 0
	for n := displayMax() - 1; n >= displayMin; n-- {
		if _, err := os.Stat(fmt.Sprintf("/tmp/.X%d-lock", n)); errors.Is(err, os.ErrNotExist) {
			num = n
			break
		}
	}
	if num == 0 {
		t.Skip("no free display number to test reaping")
	}
	lock := fmt.Sprintf("/tmp/.X%d-lock", num)
	socket := filepath.Join(x11Unix, fmt.Sprintf("X%d", num))
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Skip("stale socket present for the chosen display number")
	}
	if reapStaleDisplay(num) != true {
		t.Fatal("free display number must be reapable")
	}
	dead := 4194001
	for ; dead > 4193000; dead-- {
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", dead)); errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	if err := os.WriteFile(lock, []byte(fmt.Sprintf("%10d\n", dead)), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(lock); _ = os.Remove(socket) })
	if reapStaleDisplay(num) != true {
		t.Fatal("dead-owner lock must be reaped")
	}
	for _, p := range []string{lock, socket} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived reaping", p)
		}
	}
	if err := os.WriteFile(lock, []byte(fmt.Sprintf("%10d\n", os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	if reapStaleDisplay(num) {
		t.Fatal("live-owner lock must not be reaped")
	}
	if err := os.WriteFile(lock, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if reapStaleDisplay(num) {
		t.Fatal("unparseable lock must not be reaped")
	}
}

func displayMax() int { return displayMin + displaySpan }

func TestBindHost(t *testing.T) {
	if got := bindHost("127.0.0.1"); got != "127.0.0.1" {
		t.Fatalf("bindHost literal = %q", got)
	}
	for _, wildcard := range []string{"0.0.0.0", "::"} {
		host := bindHost(wildcard)
		if host == wildcard && net.ParseIP(host) != nil && (host == "0.0.0.0" || host == "::") {
			t.Logf("no route for %s discovery (offline?) — %q kept", wildcard, host)
		}
	}
}
