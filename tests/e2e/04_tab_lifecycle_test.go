package e2e

import (
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0040.
func TestTabLifecycleAndIdMonotonicity(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	bid, tid := h.OpenBrowser()
	if tid != 1 {
		t.Fatalf("tab_id = %d", tid)
	}
	if n := brTabTotal(t, brRows(t, h.Call("tabs_list", map[string]any{}))); n != 1 {
		t.Fatalf("tabs = %d", n)
	}
	r := asMap(h.Call("tabs_open", map[string]any{"browser_id": bid, "url": fx.Base() + "/"}))
	if want := map[string]any{"browser_id": bid, "tab_id": float64(2), "status": "opened"}; !brEqual(r, want) {
		t.Fatalf("tabs_open = %v", r)
	}
	if n := brTabTotal(t, brRows(t, h.Call("tabs_list", map[string]any{}))); n != 2 {
		t.Fatalf("tabs = %d", n)
	}
	r = asMap(h.Call("tabs_open", map[string]any{"browser_id": bid}))
	if want := map[string]any{"browser_id": bid, "tab_id": float64(3), "status": "opened"}; !brEqual(r, want) {
		t.Fatalf("tabs_open = %v", r)
	}
	if n := brTabTotal(t, brRows(t, h.Call("tabs_list", map[string]any{}))); n != 3 {
		t.Fatalf("tabs = %d", n)
	}
	r = asMap(h.Call("tabs_close", map[string]any{"browser_id": bid, "tab_id": 2}))
	if want := map[string]any{"browser_id": bid, "tab_id": float64(2), "status": "closed"}; !brEqual(r, want) {
		t.Fatalf("tabs_close = %v", r)
	}
	if n := brTabTotal(t, brRows(t, h.Call("tabs_list", map[string]any{}))); n != 2 {
		t.Fatalf("tabs = %d", n)
	}
	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": 2, "js": "1"}); got != "Tab 2 not found in browser "+bid+"." {
		t.Fatalf("err = %q", got)
	}
	r = asMap(h.Call("tabs_open", map[string]any{"browser_id": bid, "url": fx.Base() + "/"}))
	if asInt(r["tab_id"]) != 4 || r["status"] != "opened" {
		t.Fatalf("tabs_open = %v", r)
	}
	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": 2, "js": "1"}); got != "Tab 2 not found in browser "+bid+"." {
		t.Fatalf("err = %q", got)
	}
	for _, tab := range []int{1, 3} {
		h.Call("tabs_close", map[string]any{"browser_id": bid, "tab_id": tab})
	}
	rows := brRows(t, h.Call("tabs_list", map[string]any{}))
	if n := len(brTabs(t, rows[0])); n != 1 {
		t.Fatalf("tabs = %d", n)
	}
	r = asMap(h.Call("tabs_close", map[string]any{"browser_id": bid, "tab_id": 4}))
	if r["browser_closed"] != true {
		t.Fatalf("closing the last tab must close the browser: %v", r)
	}
	if got := h.CallErr("tabs_list", map[string]any{"browser_id": bid}); got != "Browser "+bid+" is not open." {
		t.Fatalf("err = %q", got)
	}
}

func TestMultipleBrowsersIsolatedAndIdsNeverReused(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	bid1, _ := h.OpenBrowser()
	h.Call("browser_close", map[string]any{"browser_id": bid1})
	bid2, tid2 := h.OpenBrowser()
	if tid2 != 1 || bid2 == bid1 {
		t.Fatalf("second browser: %s tab %d", bid2, tid2)
	}
	r := asMap(h.Navigate(bid2, tid2, fx.Base()+"/"))
	if want := map[string]any{"status": "Navigated to: " + fx.Base() + "/"}; !brEqual(r, want) {
		t.Fatalf("navigate = %v", r)
	}
	if n := brTabTotal(t, brRows(t, h.Call("tabs_list", map[string]any{}))); n != 1 {
		t.Fatalf("tabs = %d", n)
	}
	bid3, tid3 := h.OpenBrowser()
	if tid3 != 1 || bid3 == bid1 || bid3 == bid2 {
		t.Fatalf("third browser: %s tab %d", bid3, tid3)
	}
	if n := len(brRows(t, h.Call("tabs_list", map[string]any{}))); n != 2 {
		t.Fatalf("browsers = %d", n)
	}
	if got := h.Eval(bid3, tid3, "document.title"); got != "" {
		t.Fatalf("fresh tab title = %q", got)
	}
	if got := h.Eval(bid2, tid2, "document.title"); got != "Listener Test" {
		t.Fatalf("title = %q", got)
	}
	counts := map[string]int{}
	for _, b := range brRows(t, h.Call("tabs_list", map[string]any{})) {
		counts[asStr(b["browser_id"])] = len(brTabs(t, b))
	}
	if counts[bid2] != 1 || counts[bid3] != 1 || len(counts) != 2 {
		t.Fatalf("tab counts = %v", counts)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid3})
	h.Call("browser_close", map[string]any{"browser_id": bid2})
	if got := h.CallErr("navigate", map[string]any{"browser_id": bid2, "tab_id": 1, "url": "http://x"}); got != "Browser "+bid2+" is not open." {
		t.Fatalf("err = %q", got)
	}
}
