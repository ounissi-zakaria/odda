package e2e

// See ADR-0012.

import (
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestLargeEvalResponseSucceeds(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")

	text := h.Eval(bid, tid, "'x'.repeat(70000)")
	if len(text) < 70000 {
		t.Fatalf("eval returned %d bytes", len(text))
	}
}

func proxyWrapInject() string {
	return "window.__oddaWrap = [];" +
		"for (var i = 0; i < 300; i++) {" +
		"  window.__oddaWrap.push({wrap: 'big', type: 'call'," +
		"    this: null, args: ['{\"k\":' + i + '}'], ret: {v: i}," +
		"    stack: [{fn: 'f', url: 'http://x/b.js', line: i, col: 1}]});" +
		"}" +
		"window.__oddaWrap.length;"
}

func TestLargeWrapDumpSucceeds(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")

	h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "big", "expr": "JSON.parse"})
	h.Navigate(bid, tid, fx.Base()+"/")

	if got := h.Eval(bid, tid, proxyWrapInject()); got != "300" {
		t.Fatalf("inject returned %q", got)
	}

	dump := asList(h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	if len(dump) != 300 {
		t.Fatalf("wrap_dump returned %d records", len(dump))
	}
}

func TestWrapDumpNameFiltersServerSide(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")

	h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "big", "expr": "JSON.parse"})
	h.Navigate(bid, tid, fx.Base()+"/")

	if got := h.Eval(bid, tid, proxyWrapInject()); got != "300" {
		t.Fatalf("inject returned %q", got)
	}
	inject2 := "window.__oddaWrap.push({wrap: 'other', type: 'call', this: null, args: [], ret: null, stack: []});window.__oddaWrap.length;"
	if got := h.Eval(bid, tid, inject2); got != "301" {
		t.Fatalf("inject2 returned %q", got)
	}

	big := asList(h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "big"}))
	if len(big) != 300 {
		t.Fatalf("big dump %d records", len(big))
	}
	for _, r := range big {
		if asMap(r)["wrap"] != "big" {
			t.Fatalf("foreign record in big dump: %v", r)
		}
	}
	other := asList(h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "other"}))
	if len(other) != 1 || asMap(other[0])["wrap"] != "other" {
		t.Fatalf("other dump %v", other)
	}
	if got := h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "no-such-wrap"}); len(asList(got)) != 0 {
		t.Fatalf("unknown wrap dump %v", got)
	}

	err := h.CallErr("wrap_dump", map[string]any{"browser_id": bid, "tab_id": 9999, "name": "big"})
	if err != "Tab 9999 not found in browser "+bid+"." {
		t.Fatalf("error %q", err)
	}
}

func TestCircularEvalDoesNotKillServer(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")

	r, err := h.CallRaw("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "var a = {}; a.self = a; a"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsError {
		t.Fatalf("circular eval unexpectedly succeeded: %v", r.StructuredContent)
	}

	if got := h.Eval(bid, tid, "1 + 1"); got != "2" {
		t.Fatalf("server unhealthy after circular eval: %q", got)
	}
}
