package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestSessionBootsAndDrivesRealChrome(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")

	v := asMap(h.Call("version", map[string]any{}))
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(asStr(v["version"])) {
		t.Fatalf("version = %v", v)
	}
	proxy := h.Call("proxy_url", map[string]any{})
	if !strings.HasPrefix(fmt.Sprint(proxy), "http://127.0.0.1:") {
		t.Fatalf("proxy_url = %v", proxy)
	}
	if got := h.Call("browser_list", map[string]any{}); len(asList(got)) != 0 {
		t.Fatalf("browser_list before use = %v", got)
	}

	bid, tid := h.OpenBrowser(fx.Base() + "/")
	if tid != 1 {
		t.Fatalf("tab_id = %d", tid)
	}
	rows := brSansDisplayURLs(brRows(t, h.Call("browser_list", map[string]any{})))
	if want := []map[string]any{{"browser_id": bid, "state": "open", "tab_count": float64(1)}}; !brEqual(rows, want) {
		t.Fatalf("browser_list = %v, want %v", rows, want)
	}
	if title := h.Eval(bid, tid, "document.title"); title != "Listener Test" {
		t.Fatalf("title = %q", title)
	}
	shot := h.Call("screenshot", map[string]any{"browser_id": bid, "tab_id": tid})
	if !strings.HasSuffix(asStr(shot), ".jpeg") {
		t.Fatalf("screenshot = %v", shot)
	}

	h.Call("browser_close", map[string]any{"browser_id": bid})
	if want := []map[string]any{{"browser_id": bid, "state": "closed"}}; !brEqual(brRows(t, h.Call("browser_list", map[string]any{})), want) {
		t.Fatalf("browser_list after close = %v", h.Call("browser_list", map[string]any{}))
	}
}

// See ADR-0017.
func TestDataDirOwnershipAndIsolation(t *testing.T) {
	t.Parallel()
	h := Start(t)
	for _, sub := range []string{"flows", "browsers", "requests"} {
		if _, err := os.Stat(filepath.Join(h.DataDir, sub)); !os.IsNotExist(err) {
			t.Fatalf("%s must not exist before the first state-producing call", sub)
		}
	}
	if h.FlowCount() != 0 {
		t.Fatalf("flow count = %d", h.FlowCount())
	}
}
