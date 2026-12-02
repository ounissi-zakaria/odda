package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

func brSlowSiteDir(t *testing.T) string {
	t.Helper()
	site := t.TempDir()
	data, err := os.ReadFile(filepath.Join(testfix.FixturesDir(), "spa-slow-load.html"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "spa-slow-load.html"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return site
}

// See ADR-0027.
func TestNavigateTimeoutErrorsAndNamesLoadEvent(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := testfix.SlowLoadServer(t, brSlowSiteDir(t))
	bid, tid := h.OpenBrowser()

	url := srv.Base() + "/spa-slow-load.html"
	start := time.Now()
	err := h.CallErr("navigate", map[string]any{"browser_id": bid, "tab_id": tid, "url": url, "timeout": 3})
	elapsed := time.Since(start)
	if !strings.Contains(err, "Timeout") || !strings.Contains(err, "wait-until `load`") {
		t.Fatalf("err = %q", err)
	}
	if elapsed >= 12*time.Second {
		t.Fatalf("navigate with timeout=3 took %.1fs", elapsed.Seconds())
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestNavigateWaitUntilDomcontentloadedSucceeds(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := testfix.SlowLoadServer(t, brSlowSiteDir(t))
	bid, tid := h.OpenBrowser()

	url := srv.Base() + "/spa-slow-load.html"
	nav := h.Navigate(bid, tid, url, map[string]any{"wait_until": "domcontentloaded"})
	if !strings.HasPrefix(asStr(nav["status"]), "Navigated to: ") {
		t.Fatalf("navigate = %v", nav)
	}
	text := h.Eval(bid, tid, "({ready: window.__spaReady, text: document.getElementById('app').textContent})")
	if obj := asMap(brJSON(t, text)); obj != nil {
		if obj["ready"] != true || !strings.Contains(asStr(obj["text"]), "SPA ready at") {
			t.Fatalf("page = %s", text)
		}
	} else if !strings.Contains(text, "SPA ready at") {
		t.Fatalf("page = %s", text)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestNavigateWaitUntilCommitSucceeds(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := testfix.SlowLoadServer(t, brSlowSiteDir(t))
	bid, tid := h.OpenBrowser()

	url := srv.Base() + "/spa-slow-load.html"
	nav := h.Navigate(bid, tid, url, map[string]any{"wait_until": "commit"})
	if !strings.HasPrefix(asStr(nav["status"]), "Navigated to: ") {
		t.Fatalf("navigate = %v", nav)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestNavigateWaitUntilNetworkidleTimesOut(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := testfix.SlowLoadServer(t, brSlowSiteDir(t))
	bid, tid := h.OpenBrowser()

	url := srv.Base() + "/spa-slow-load.html"
	err := h.CallErr("navigate", map[string]any{"browser_id": bid, "tab_id": tid, "url": url, "wait_until": "networkidle", "timeout": 3})
	if !strings.Contains(err, "Timeout") || !strings.Contains(err, "wait-until `networkidle`") {
		t.Fatalf("err = %q", err)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

// See ADR-0027.
func TestNavigateWaitUntilRejectsInvalidEvent(t *testing.T) {
	t.Parallel()
	h := Start(t)
	bid, tid := h.OpenBrowser()

	err := h.CallErr("navigate", map[string]any{"browser_id": bid, "tab_id": tid, "url": "about:blank", "wait_until": "bogus"})
	if !strings.Contains(err, "wait_until") {
		t.Fatalf("err = %q", err)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestNavigateInputSchemaDefaults(t *testing.T) {
	t.Parallel()
	h := Start(t)
	res, err := h.session.ListTools(h.Ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var props map[string]any
	for _, tool := range res.Tools {
		if tool.Name == "navigate" {
			props = asMap(asMap(tool.InputSchema)["properties"])
		}
	}
	if props == nil {
		t.Fatal("navigate tool not listed")
	}
	if asFloat(asMap(props["timeout"])["default"]) != 30.0 || asStr(asMap(props["wait_until"])["default"]) != "load" {
		t.Fatalf("navigate schema = %v", props)
	}
}
