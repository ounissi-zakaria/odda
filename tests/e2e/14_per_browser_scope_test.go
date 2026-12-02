package e2e

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

const brWrapPrefix = "__odda-wrap__"

// See ADR-0010.
func TestWrapScopeIsPerBrowser(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid1, _ := h.OpenBrowser(fx.Base() + "/")
	bid2, _ := h.OpenBrowser(fx.Base() + "/")
	if bid2 == bid1 {
		t.Fatalf("browser ids collide: %s", bid1)
	}

	h.Call("wrap_calls_add", map[string]any{"browser_id": bid1, "name": "leaktest", "expr": "JSON.parse"})
	if got := h.Call("wrap_list", map[string]any{"browser_id": bid2}); len(asList(got)) != 0 {
		t.Fatalf("wrap_list b2 = %v", got)
	}
	if rows := brRows(t, h.Call("wrap_list", map[string]any{"browser_id": bid1})); !brHasName(rows, "leaktest") {
		t.Fatalf("wrap_list b1 = %v", rows)
	}

	h.Call("wrap_calls_add", map[string]any{"browser_id": bid2, "name": "b2wrap", "expr": "JSON.parse"})
	if rows := brRows(t, h.Call("wrap_list", map[string]any{"browser_id": bid1})); brHasName(rows, "b2wrap") {
		t.Fatalf("b2wrap leaked into b1: %v", rows)
	}
	if rows := brRows(t, h.Call("wrap_list", map[string]any{"browser_id": bid2})); !brHasName(rows, "b2wrap") {
		t.Fatalf("wrap_list b2 = %v", rows)
	}
	if rows := brRows(t, h.Call("userscript_list", map[string]any{"browser_id": bid2})); brHasName(rows, brWrapPrefix+"leaktest") {
		t.Fatalf("leaktest wrap leaked into b2: %v", rows)
	}
}

func brHasName(rows []map[string]any, name string) bool {
	for _, x := range rows {
		if x["name"] == name {
			return true
		}
	}
	return false
}

// See ADR-0010.
func TestUserscriptScopeIsPerBrowser(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid1, tid1 := h.OpenBrowser(fx.Base() + "/")
	bid2, tid2 := h.OpenBrowser(fx.Base() + "/")

	usFile := filepath.Join(t.TempDir(), "us1.js")
	if err := os.WriteFile(usFile, []byte(`window.__perBrowserUs__ = "browser-1";`), 0o644); err != nil {
		t.Fatal(err)
	}
	h.Call("userscript_install", map[string]any{"browser_id": bid1, "name": "us1", "file": usFile})

	if rows := brRows(t, h.Call("userscript_list", map[string]any{"browser_id": bid2})); brHasName(rows, "us1") {
		t.Fatalf("us1 leaked into b2: %v", rows)
	}
	if rows := brRows(t, h.Call("userscript_list", map[string]any{"browser_id": bid1})); !brHasName(rows, "us1") {
		t.Fatalf("userscript_list b1 = %v", rows)
	}

	h.Navigate(bid2, tid2, fx.Base()+"/")
	if v := h.WaitFor(bid2, tid2, "typeof window.__perBrowserUs__", 3); v != "undefined" {
		t.Fatalf("b2 saw b1's userscript: %q", v)
	}
	h.Navigate(bid1, tid1, fx.Base()+"/")
	if v := h.WaitFor(bid1, tid1, "window.__perBrowserUs__", 3); v != "browser-1" {
		t.Fatalf("b1 userscript = %q", v)
	}
}

// See ADR-0010, ADR-0004.
func TestDefaultUserscriptsShipInEveryBrowser(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid1, tid1 := h.OpenBrowser(fx.Base() + "/")
	bid2, tid2 := h.OpenBrowser(fx.Base() + "/")

	if v := h.WaitFor(bid1, tid1, "window.__oddaLogpoint !== undefined", 3); v != "true" {
		t.Fatalf("b1 = %q", v)
	}
	if v := h.WaitFor(bid2, tid2, "window.__oddaLogpoint !== undefined", 3); v != "true" {
		t.Fatalf("b2 = %q", v)
	}
}
