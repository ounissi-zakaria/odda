package e2e

import (
	"bytes"
	"encoding/json"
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
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ounissi-zakaria/odda/internal/display"
	"github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0032.
func TestBrowserListRowsAndClosing(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	if got := h.Call("browser_list", map[string]any{}); len(asList(got)) != 0 {
		t.Fatalf("browser_list = %v", got)
	}
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	if tid != 1 {
		t.Fatalf("tab_id = %d", tid)
	}
	want := []map[string]any{{"browser_id": bid, "state": "open", "tab_count": float64(1)}}
	if got := brSansDisplayURLs(brRows(t, h.Call("browser_list", map[string]any{}))); !brEqual(got, want) {
		t.Fatalf("browser_list = %v", got)
	}
	bid2, tid2 := h.OpenBrowser()
	if tid2 != 1 || bid2 == bid {
		t.Fatalf("second browser: %s tab %d", bid2, tid2)
	}
	want = []map[string]any{{"browser_id": bid, "state": "open", "tab_count": float64(1)}, {"browser_id": bid2, "state": "open", "tab_count": float64(1)}}
	if got := brSortedByID(brSansDisplayURLs(brRows(t, h.Call("browser_list", map[string]any{})))); !brEqual(got, brSortedByID(want)) {
		t.Fatalf("browser_list = %v", got)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid2})
	want = []map[string]any{{"browser_id": bid, "state": "open", "tab_count": float64(1)}, {"browser_id": bid2, "state": "closed"}}
	if got := brSortedByID(brSansDisplayURLs(brRows(t, h.Call("browser_list", map[string]any{})))); !brEqual(got, brSortedByID(want)) {
		t.Fatalf("browser_list = %v", got)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
	want = []map[string]any{{"browser_id": bid, "state": "closed"}, {"browser_id": bid2, "state": "closed"}}
	if got := brRows(t, h.Call("browser_list", map[string]any{})); !brEqual(got, brSortedByID(want)) {
		t.Fatalf("browser_list = %v", got)
	}
}

// See ADR-0040.
func TestOpenRunsOnAVirtualDisplay(t *testing.T) {
	t.Parallel()
	h := Start(t)
	r := asMap(h.Call("browser_open", map[string]any{}))
	bid, tid := asStr(r["browser_id"]), asInt(r["tab_id"])
	if r["status"] != "launched" {
		t.Fatalf("browser_open = %v", r)
	}
	if !regexp.MustCompile(`^:\d+$`).MatchString(asStr(r["display"])) {
		t.Fatalf("display = %v", r["display"])
	}
	m := regexp.MustCompile(`^vnc://127\.0\.0\.1:(\d+)$`).FindStringSubmatch(asStr(r["vnc_url"]))
	if m == nil {
		t.Fatalf("vnc_url = %v", r["vnc_url"])
	}
	rfbPort, _ := strconv.Atoi(m[1])
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", rfbPort), 5*time.Second)
	if err != nil {
		t.Fatalf("rfb dial: %v", err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	banner := make([]byte, 12)
	if _, err := io.ReadFull(c, banner); err != nil || !bytes.HasPrefix(banner, []byte("RFB ")) {
		t.Fatalf("rfb banner = %q, %v", banner, err)
	}
	c.Close()

	m = regexp.MustCompile(`^http://127\.0\.0\.1:(\d+)/vnc\.html$`).FindStringSubmatch(asStr(r["novnc_url"]))
	if m == nil {
		t.Fatalf("novnc_url = %v", r["novnc_url"])
	}
	novncPort, _ := strconv.Atoi(m[1])
	if novncPort == rfbPort {
		t.Fatal("noVNC port must differ from the RFB port")
	}
	resp, err := http.Get(asStr(r["novnc_url"]))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if !bytes.Contains(body, []byte("noVNC")) {
		t.Fatalf("vnc.html body = %q", body)
	}
	if got := h.Eval(bid, tid, "[screen.width, screen.height].join('x')"); got != "1440x900" {
		t.Fatalf("screen = %q", got)
	}

	h.Call("browser_close", map[string]any{"browser_id": bid})
	if brPortOpen(rfbPort) || brPortOpen(novncPort) {
		t.Fatal("display endpoints survived browser_close")
	}
}

// See ADR-0040.
func TestHardKilledSessionCannotLeakItsDisplay(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestDisplayChildProcess$", "-test.v")
			cmd.Env = append(os.Environ(), "ODDA_E2E_DISPLAY_CHILD="+strconv.Itoa(int(sig)))
			out, err := cmd.CombinedOutput()
			exitErr, ok := err.(*exec.ExitError)
			ws, _ := exitErr.Sys().(syscall.WaitStatus)
			if !ok || !ws.Signaled() || ws.Signal() != sig {
				t.Fatalf("child exit = %v, want signal %d:\n%s", err, sig, out)
			}
			var info struct {
				Display string `json:"display"`
				RFB     int    `json:"rfb"`
				HTTP    int    `json:"http"`
			}
			found := false
			for _, line := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(line, "ODDA_DISPLAY ") {
					if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "ODDA_DISPLAY ")), &info); err != nil {
						t.Fatalf("child info %q: %v", line, err)
					}
					found = true
				}
			}
			if !found {
				t.Fatalf("child printed no display info:\n%s", out)
			}
			lock := fmt.Sprintf("/tmp/.X%s-lock", strings.TrimPrefix(info.Display, ":"))
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) && (brPortOpen(info.RFB) || brPortOpen(info.HTTP) || fileExists(lock)) {
				time.Sleep(250 * time.Millisecond)
			}
			if brPortOpen(info.RFB) {
				t.Error("Xvnc survived its killed parent")
			}
			if brPortOpen(info.HTTP) {
				t.Error("noVNC server survived its killed parent")
			}
			if fileExists(lock) {
				t.Error("SIGTERMed Xvnc left its lock behind")
			}
		})
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func TestDisplayChildProcess(t *testing.T) {
	t.Parallel()
	raw := os.Getenv("ODDA_E2E_DISPLAY_CHILD")
	if raw == "" {
		t.Skip("helper process for TestHardKilledSessionCannotLeakItsDisplay")
	}
	sig := syscall.Signal(atoi(raw))
	d, err := display.New("127.0.0.1", 640, 480)
	if err != nil {
		fmt.Printf("ODDA_DISPLAY_ERROR %v\n", err)
		os.Exit(3)
	}
	fmt.Printf("ODDA_DISPLAY {\"display\": %q, \"rfb\": %d, \"http\": %d}\n", d.Display(), d.RFBPort(), d.HTTPPort())
	_ = syscall.Kill(os.Getpid(), sig)
	time.Sleep(5 * time.Second)
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func TestEvalRunsJsAndRendersValues(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	if got := h.Eval(bid, tid, "document.title"); got != "Listener Test" {
		t.Fatalf("title = %q", got)
	}
	if got := h.Eval(bid, tid, "JSON.stringify({a: 1})"); got != `{"a":1}` {
		t.Fatalf("stringified = %q", got)
	}
	text := h.Eval(bid, tid, "({a: 1})")
	if !brEqual(brJSON(t, text), map[string]any{"a": float64(1)}) || !strings.Contains(text, `"a": 1`) {
		t.Fatalf("object render = %q", text)
	}
}

func TestEvalFileModeAndValidation(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	script := filepath.Join(t.TempDir(), "probe.js")
	if err := os.WriteFile(script, []byte("(function () {\n  return 6 * 7;\n})()"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := h.Call("eval", map[string]any{"browser_id": bid, "tab_id": tid, "file": script})
	if got := strings.TrimSpace(fmt.Sprint(r)); got != "42" {
		t.Fatalf("file eval = %q", got)
	}
	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "1", "file": script}); got != "Provide either js or file, not both" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": tid}); got != "Provide js <code> or file <path>" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": tid, "file": filepath.Join(t.TempDir(), "no-such.js")}); !strings.HasPrefix(got, "File not found:") {
		t.Fatalf("err = %q", got)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestEvalAwaitsAndTimesOut(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	if got := h.Eval(bid, tid, "await Promise.resolve(41)"); got != "41" {
		t.Fatalf("await eval = %q", got)
	}
	if got := h.Eval(bid, tid, "const r = await new Promise((ok) => setTimeout(() => ok(7), 100)); return r * 6"); got != "42" {
		t.Fatalf("awaiting statement list = %q", got)
	}
	if got := h.Eval(bid, tid, "let a = 1; a + 1"); got != "2" {
		t.Fatalf("statement list = %q", got)
	}
	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "new Promise(() => {})", "timeout": 0.5}); got != "Timeout after 0.5s waiting for the expression to finish (it may still be running in the page)" {
		t.Fatalf("timeout err = %q", got)
	}
	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "await 1 +"}); !strings.HasPrefix(got, "JavaScript error: Page.evaluate: SyntaxError") {
		t.Fatalf("syntax err = %q", got)
	}
}

func TestWaitForAwaitsTheExpression(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	h.Eval(bid, tid, "window.__later = undefined; setTimeout(() => { window.__later = 'ready'; }, 300)")
	start := time.Now()
	if got := h.WaitFor(bid, tid, "new Promise((ok) => setTimeout(() => ok(window.__later), 5))"); got != "ready" || time.Since(start) < 300*time.Millisecond {
		t.Fatalf("promise wait = %q after %v", got, time.Since(start))
	}
	if got := h.WaitFor(bid, tid, "await new Promise((ok) => setTimeout(() => ok(window.__later), 5))"); got != "ready" {
		t.Fatalf("await wait = %q", got)
	}
	if got := h.CallErr("wait_for", map[string]any{"browser_id": bid, "tab_id": tid, "expression": "window.__never", "timeout": 0.5}); got != "Timeout after 0.5s waiting for expression to become truthy" {
		t.Fatalf("timeout err = %q", got)
	}
}

func TestScreenshotDefaultAndOutputPath(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	shot := asStr(h.Call("screenshot", map[string]any{"browser_id": bid, "tab_id": tid}))
	if !strings.HasSuffix(shot, ".jpeg") || !fileExists(shot) {
		t.Fatalf("screenshot = %q", shot)
	}
	target := filepath.Join(t.TempDir(), "nested", "dir", "shot.jpeg")
	shot = asStr(h.Call("screenshot", map[string]any{"browser_id": bid, "tab_id": tid, "output": target}))
	if shot != target || !fileExists(target) {
		t.Fatalf("screenshot = %q", shot)
	}
}

// See ADR-0027.
func TestScreenshotInlinePixelsDefaultAndOptOut(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	r, err := h.CallRaw("screenshot", map[string]any{"browser_id": bid, "tab_id": tid})
	if err != nil || r.IsError {
		t.Fatalf("screenshot: %v %v", err, texts(r))
	}
	if types := brContentTypes(r); !brEqual(types, []string{"text", "image"}) {
		t.Fatalf("content types = %v", types)
	}
	path := brText(r, 0)
	if !strings.HasSuffix(path, ".jpeg") || !fileExists(path) {
		t.Fatalf("path = %q", path)
	}
	img := r.Content[1].(*mcp.ImageContent)
	want, _ := os.ReadFile(path)
	if img.MIMEType != "image/jpeg" || !bytes.Equal(img.Data, want) {
		t.Fatalf("inline image differs from %s (%d vs %d bytes)", path, len(img.Data), len(want))
	}
	r, err = h.CallRaw("screenshot", map[string]any{"browser_id": bid, "tab_id": tid, "return_image": false})
	if err != nil || r.IsError {
		t.Fatalf("screenshot: %v %v", err, texts(r))
	}
	if types := brContentTypes(r); !brEqual(types, []string{"text"}) {
		t.Fatalf("content types = %v", types)
	}
	if !strings.HasSuffix(brText(r, 0), ".jpeg") {
		t.Fatalf("path = %q", brText(r, 0))
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestEventListenersListsWindowAndDocumentTypes(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	rows := brRows(t, h.Call("event_listeners", map[string]any{"browser_id": bid, "tab_id": tid}))
	set := map[string]bool{}
	for _, l := range rows {
		set[asStr(l["type"])] = true
	}
	if !set["resize"] || !set["scroll"] {
		t.Fatalf("listener types = %v", set)
	}
}

func TestWaitForAlreadyTrue(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	if got := h.WaitFor(bid, tid, "document.title", 5); got != "Listener Test" {
		t.Fatalf("wait_for = %q", got)
	}
}

func TestWaitForPollsUntilDelayedValueLands(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	h.Eval(bid, tid, "setTimeout(() => { window.__waitTest__ = 'arrived'; }, 1000)")
	if got := h.WaitFor(bid, tid, "window.__waitTest__", 5); got != "arrived" {
		t.Fatalf("wait_for = %q", got)
	}
}

func TestWaitForTimesOutWhenNeverTruthy(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("wait_for", map[string]any{"browser_id": bid, "tab_id": tid, "expression": "window.__never__", "timeout": 2})
	if !strings.Contains(err, "Timeout after 2s") {
		t.Fatalf("err = %q", err)
	}
}

// See ADR-0014.
func TestWaitForTreatsThrownErrorAsFalsy(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("wait_for", map[string]any{"browser_id": bid, "tab_id": tid, "expression": "document.querySelector('#root').children.length > 0", "timeout": 2})
	if !strings.Contains(err, "Timeout") {
		t.Fatalf("err = %q", err)
	}
}

// See ADR-0032.
func TestReopenRecordRestoresProfile(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	h.Eval(bid, tid, "localStorage.setItem('persisted', 'yes') || 'set'")
	h.Call("tabs_open", map[string]any{"browser_id": bid, "url": fx.Base() + "/"})
	rows := brRows(t, h.Call("tabs_list", map[string]any{"browser_id": bid}))
	if n := len(brTabs(t, rows[0])); n != 2 {
		t.Fatalf("tabs = %d", n)
	}
	if !isDir(filepath.Join(h.DataDir, "browsers", bid, "profile")) {
		t.Fatal("record profile missing")
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
	if want := []map[string]any{{"browser_id": bid, "state": "closed"}}; !brEqual(brRows(t, h.Call("browser_list", map[string]any{})), want) {
		t.Fatalf("browser_list = %v", h.Call("browser_list", map[string]any{}))
	}
	r := asMap(h.Call("browser_open", map[string]any{"browser_id": bid}))
	if r["browser_id"] != bid || asInt(r["tab_id"]) != 1 {
		t.Fatalf("reopen = %v", r)
	}
	if want := []map[string]any{{"browser_id": bid, "state": "open", "tab_count": float64(1)}}; !brEqual(brSansDisplayURLs(brRows(t, h.Call("browser_list", map[string]any{}))), want) {
		t.Fatalf("browser_list = %v", h.Call("browser_list", map[string]any{}))
	}
	h.Navigate(bid, asInt(r["tab_id"]), fx.Base()+"/")
	if got := h.Eval(bid, asInt(r["tab_id"]), "localStorage.getItem('persisted')"); got != "yes" {
		t.Fatalf("localStorage after reopen = %q", got)
	}
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// See ADR-0030, ADR-0032.
func TestOpenErrorsUnknownAndOpenBrowsers(t *testing.T) {
	t.Parallel()
	h := Start(t)
	if got := h.CallErr("browser_open", map[string]any{"browser_id": "zzzzz"}); got != "Browser zzzzz not found. Omit browser_id to open a fresh browser." {
		t.Fatalf("err = %q", got)
	}
	bid, _ := h.OpenBrowser()
	if got := h.CallErr("browser_open", map[string]any{"browser_id": bid}); got != "Browser "+bid+" is already open." {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("browser_open", map[string]any{"browser_id": strings.ToUpper(bid)}); got != "Browser "+bid+" is already open." {
		t.Fatalf("err = %q", got)
	}
}

// See ADR-0032.
func TestStaleLockReadsClosed(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dead := 0
	for p := 4194000; p > 4193000; p-- {
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", p)); os.IsNotExist(err) {
			dead = p
			break
		}
	}
	record := filepath.Join(h.DataDir, "browsers", "qwert")
	if err := os.MkdirAll(filepath.Join(record, "userscripts-extension"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(record, "profile"), 0o755); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	if err := os.Symlink(fmt.Sprintf("%s-%d", host, dead), filepath.Join(record, "profile", "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	if want := []map[string]any{{"browser_id": "qwert", "state": "closed"}}; !brEqual(brRows(t, h.Call("browser_list", map[string]any{})), want) {
		t.Fatalf("browser_list = %v", h.Call("browser_list", map[string]any{}))
	}
	r := asMap(h.Call("browser_open", map[string]any{"browser_id": "qwert"}))
	if r["browser_id"] != "qwert" {
		t.Fatalf("browser_open = %v", r)
	}
}

// See ADR-0032.
func TestLegacyDirsAreNotRecords(t *testing.T) {
	t.Parallel()
	h := Start(t)
	browsers := filepath.Join(h.DataDir, "browsers")
	for _, p := range []string{"1", filepath.Join("abcde", "userscripts-extension")} {
		if err := os.MkdirAll(filepath.Join(browsers, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.Call("browser_list", map[string]any{}); len(asList(got)) != 0 {
		t.Fatalf("browser_list = %v", got)
	}
	if got := h.CallErr("browser_open", map[string]any{"browser_id": "abcde"}); got != "Browser abcde not found. Omit browser_id to open a fresh browser." {
		t.Fatalf("err = %q", got)
	}
}

// See ADR-0032.
func TestBaseProfileSeedsCreationOnly(t *testing.T) {
	t.Parallel()
	h := Start(t)
	base := filepath.Join(h.CfgHome, "chrome-profile")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "seed-marker"), []byte("seeded"), 0o644); err != nil {
		t.Fatal(err)
	}
	bid, _ := h.OpenBrowser()
	profile := filepath.Join(h.DataDir, "browsers", bid, "profile")
	marker := filepath.Join(profile, "seed-marker")
	if data, err := os.ReadFile(marker); err != nil || string(data) != "seeded" {
		t.Fatalf("seed marker = %q, %v", data, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
	r := asMap(h.Call("browser_open", map[string]any{"browser_id": bid}))
	if r["browser_id"] != bid {
		t.Fatalf("reopen = %v", r)
	}
	if fileExists(marker) {
		t.Fatal("reopen must not re-seed the record")
	}
}

// See ADR-0032.
func TestOpenInAnotherSession(t *testing.T) {
	t.Parallel()
	h1 := Start(t)
	h2 := StartOn(t, h1.DataDir, h1.CfgHome)
	bid, _ := h1.OpenBrowser()
	if want := []map[string]any{{"browser_id": bid, "state": "open in another session"}}; !brEqual(brRows(t, h2.Call("browser_list", map[string]any{})), want) {
		t.Fatalf("h2 browser_list = %v", h2.Call("browser_list", map[string]any{}))
	}
	if got := h2.CallErr("browser_open", map[string]any{"browser_id": bid}); got != "Browser "+bid+" is open in another session." {
		t.Fatalf("err = %q", got)
	}
	h1.Call("browser_close", map[string]any{"browser_id": bid})
	if want := []map[string]any{{"browser_id": bid, "state": "closed"}}; !brEqual(brRows(t, h2.Call("browser_list", map[string]any{})), want) {
		t.Fatalf("h2 browser_list = %v", h2.Call("browser_list", map[string]any{}))
	}
	r := asMap(h2.Call("browser_open", map[string]any{"browser_id": bid}))
	if r["browser_id"] != bid {
		t.Fatalf("h2 reopen = %v", r)
	}
	if want := []map[string]any{{"browser_id": bid, "state": "open", "tab_count": float64(1)}}; !brEqual(brSansDisplayURLs(brRows(t, h2.Call("browser_list", map[string]any{}))), want) {
		t.Fatalf("h2 browser_list = %v", h2.Call("browser_list", map[string]any{}))
	}
}
