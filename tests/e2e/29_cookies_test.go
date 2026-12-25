package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0041.
func TestCookiesListSeesHttponlyThatJsCannot(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := testfix.DynServer(t)
	bid, tid := h.OpenBrowser()
	url := brSetCookieURL(dyn.TLSBase(), "cookie-httponly", "odda_ht=1; HttpOnly; Path=/", "odda_plain=2; Path=/")
	h.Navigate(bid, tid, url)

	jar := brCookieJar(t, h, bid)
	ht, plain := jar["odda_ht"], jar["odda_plain"]
	if ht == nil || plain == nil || ht["value"] != "1" || ht["httpOnly"] != true || ht["domain"] != "127.0.0.1" || plain["value"] != "2" || plain["httpOnly"] != false {
		t.Fatalf("jar = %v", jar)
	}
	if parsed := brCookiesJSONArray(t, h, bid); len(parsed) < 2 {
		t.Fatalf("parsed cookies = %v", parsed)
	}
	if visible := h.Eval(bid, tid, "document.cookie"); visible != "odda_plain=2" {
		t.Fatalf("document.cookie = %q", visible)
	}
}

func brCookiesJSONArray(t *testing.T, h *Harness, bid string) []map[string]any {
	t.Helper()
	raw, err := h.CallRaw("cookies_list", map[string]any{"browser_id": bid})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw.Content) != 1 {
		t.Fatalf("cookies_list content blocks = %d, want 1", len(raw.Content))
	}
	text := raw.Content[0].(*mcp.TextContent).Text
	var parsed []map[string]any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("cookies_list text is not one JSON array: %v\n%s", err, text)
	}
	if parsed == nil {
		t.Fatalf("cookies_list text decoded to nil instead of JSON array: %s", text)
	}
	return parsed
}

func brCookieJar(t *testing.T, h *Harness, bid string) map[string]map[string]any {
	t.Helper()
	jar := map[string]map[string]any{}
	for _, c := range brRows(t, h.Call("cookies_list", map[string]any{"browser_id": bid})) {
		jar[asStr(c["name"])] = c
	}
	return jar
}

// See ADR-0041.
func TestCookiesClearNameFilterSparesSiblings(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := testfix.DynServer(t)
	bid, tid := h.OpenBrowser()
	url := brSetCookieURL(dyn.TLSBase(), "cookie-clear-filter", "odda_a=1; Path=/", "odda_b=2; Path=/", "odda_c=3; Path=/")
	h.Navigate(bid, tid, url)

	if r := h.Call("cookies_clear", map[string]any{"browser_id": bid, "name": "odda_b"}); !brEqual(r, map[string]any{"cleared": float64(1)}) {
		t.Fatalf("cookies_clear = %v", r)
	}
	ours := map[string]bool{}
	for _, c := range brRows(t, h.Call("cookies_list", map[string]any{"browser_id": bid})) {
		if c["domain"] == "127.0.0.1" {
			ours[asStr(c["name"])] = true
		}
	}
	if len(ours) != 2 || !ours["odda_a"] || !ours["odda_c"] {
		t.Fatalf("ours = %v", ours)
	}
}

// See ADR-0041.
func TestCookiesClearWipesWholeJar(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := testfix.DynServer(t)
	bid, tid := h.OpenBrowser()
	url := brSetCookieURL(dyn.TLSBase(), "cookie-clear-all", "odda_a=1; HttpOnly; Path=/", "odda_b=2; Path=/")
	h.Navigate(bid, tid, url)

	r := h.Call("cookies_clear", map[string]any{"browser_id": bid})
	if asFloat(asMap(r)["cleared"]) < 2 {
		t.Fatalf("cookies_clear = %v", r)
	}
	for _, c := range brRows(t, h.Call("cookies_list", map[string]any{"browser_id": bid})) {
		if c["domain"] == "127.0.0.1" {
			t.Fatalf("cookie survived clear: %v", c)
		}
	}
	brCookiesJSONArray(t, h, bid)
}

// See ADR-0041.
func TestCookiesSetPlantsHttponlyAndSendsOnWire(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := testfix.DynServer(t)
	bid, tid := h.OpenBrowser()
	r := h.Call("cookies_set", map[string]any{"browser_id": bid, "cookies": []any{
		map[string]any{"name": "odda_sess", "value": "abc", "domain": "127.0.0.1", "path": "/", "httpOnly": true},
		map[string]any{"name": "odda_pref", "value": "dark", "url": dyn.TLSBase() + "/"},
	}})
	if !brEqual(r, map[string]any{"set": float64(2)}) {
		t.Fatalf("cookies_set = %v", r)
	}

	jar := brCookieJar(t, h, bid)
	sess, pref := jar["odda_sess"], jar["odda_pref"]
	if sess == nil || pref == nil || sess["value"] != "abc" || sess["httpOnly"] != true || pref["value"] != "dark" {
		t.Fatalf("jar = %v", jar)
	}

	h.Navigate(bid, tid, dyn.TLSBase()+"/?marker=cookie-set-send")
	flow := h.WaitFlow("cookie-set-send")
	request, err := os.ReadFile(filepath.Join(h.DataDir, "flows", asStr(flow["id"]), "request"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(request, []byte("odda_sess=abc")) {
		t.Fatalf("request lacks the planted cookie: %s", request)
	}
	visible := h.Eval(bid, tid, "document.cookie")
	if strings.Contains(visible, "odda_sess=") || !strings.Contains(visible, "odda_pref=dark") {
		t.Fatalf("document.cookie = %q", visible)
	}
}

// See ADR-0041.
func TestCookiesSetValidatesAndUnknownBrowserErrors(t *testing.T) {
	t.Parallel()
	h := Start(t)
	err := h.CallErr("cookies_set", map[string]any{"browser_id": "aaaaa", "cookies": []any{map[string]any{"name": "odda_x"}}})
	if !strings.Contains(err, "name") || !strings.Contains(err, "value") {
		t.Fatalf("err = %q", err)
	}
	err = h.CallErr("cookies_set", map[string]any{"browser_id": "aaaaa", "cookies": []any{map[string]any{"name": "odda_x", "value": "1"}}})
	if !strings.Contains(err, "url") || !strings.Contains(err, "domain") {
		t.Fatalf("err = %q", err)
	}
	err = h.CallErr("cookies_set", map[string]any{"browser_id": "aaaaa", "cookies": []any{map[string]any{"name": "odda_x", "value": "1", "url": "http://127.0.0.1/", "domain": "127.0.0.1"}}})
	if !strings.Contains(err, "not both") {
		t.Fatalf("err = %q", err)
	}
	if err := h.CallErr("cookies_list", map[string]any{"browser_id": "zzzzz"}); err != "Browser zzzzz not found." {
		t.Fatalf("err = %q", err)
	}
}
