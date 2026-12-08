package e2e

import (
	"sort"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

func brHasWrap(rows []map[string]any, name string) bool {
	for _, x := range rows {
		if asStr(x["wrap"]) == name {
			return true
		}
	}
	return false
}

// See ADR-0003, ADR-0004.
func TestWrapCallAccessRecordsAndClears(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"wrap.html", "iframe-inner.html"}, "")
	url := fx.Base() + "/wrap.html"
	bid, tid := h.OpenBrowser(url)

	r := asMap(h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "jp", "expr": "JSON.parse"}))
	if r["name"] != "jp" || r["type"] != "call" || r["expr"] != "JSON.parse" {
		t.Fatalf("wrap_calls_add = %v", r)
	}
	list := brRows(t, h.Call("wrap_list", map[string]any{"browser_id": bid}))
	if len(list) != 1 || asStr(list[0]["name"]) != "jp" || asStr(list[0]["type"]) != "call" || asStr(list[0]["expr"]) != "JSON.parse" {
		t.Fatalf("wrap_list = %v", list)
	}

	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaWrapFixture === 'function'")
	h.Eval(bid, tid, `String(window.__oddaWrapParseAndReturn('{"a": 1}').a)`)
	rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	if len(rows) < 1 {
		t.Fatalf("wrap_dump = %v", rows)
	}
	rec := rows[0]
	if rec["wrap"] != "jp" || rec["type"] != "call" || !brEqual(rec["args"], []any{`{"a": 1}`}) || !brEqual(rec["ret"], map[string]any{"a": float64(1)}) {
		t.Fatalf("record = %v", rec)
	}
	stack, _ := rec["stack"].([]any)
	if len(stack) < 1 {
		t.Fatalf("stack = %v", rec["stack"])
	}
	for _, f := range stack {
		keys := sortedKeys(asMap(f))
		if !brEqual(keys, []string{"col", "fn", "line", "url"}) {
			t.Fatalf("stack frame keys = %v", keys)
		}
	}

	// See ADR-0003.
	h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "ael", "expr": "EventTarget.prototype.addEventListener"})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaWrapFixture === 'function'")
	h.Eval(bid, tid, "String(window.__oddaWrapFixture(document.body, 'click', function myHandler() {}))")
	rows = brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	var ael []map[string]any
	for _, x := range rows {
		args, _ := x["args"].([]any)
		if asStr(x["wrap"]) != "ael" || len(args) == 0 || args[0] != "click" {
			continue
		}
		fn, ok := args[1].(map[string]any)
		if ok && asStr(fn["name"]) == "myHandler" {
			ael = append(ael, x)
		}
	}
	if len(ael) == 0 {
		t.Fatalf("addEventListener wrap recorded nothing: %v", rows)
	}
	fn := asMap(asList(ael[0]["args"])[1])
	if fn["type"] != "function" {
		t.Fatalf("callback = %v", fn)
	}
	src, _ := fn["source"].(string)
	if src == "" || !strings.Contains(src, "myHandler") {
		t.Fatalf("callback source = %q", src)
	}
	if ael[0]["ret"] != nil {
		t.Fatalf("addEventListener return = %v", ael[0]["ret"])
	}

	r = asMap(h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": "ih", "expr": "HTMLElement.prototype.innerHTML"}))
	if r["name"] != "ih" || r["type"] != "access" || r["expr"] != "HTMLElement.prototype.innerHTML" {
		t.Fatalf("wrap_access_add = %v", r)
	}
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaWrapFixture === 'function'")
	h.Eval(bid, tid, "String(window.__oddaWrapSetSink('<b>hi</b>'))")
	rows = brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	var ih []map[string]any
	for _, x := range rows {
		if asStr(x["wrap"]) == "ih" && x["type"] == "access" {
			ih = append(ih, x)
		}
	}
	if len(ih) == 0 || !brEqual(ih[0]["args"], []any{"<b>hi</b>"}) || ih[0]["ret"] != nil {
		t.Fatalf("innerHTML records = %v", ih)
	}
	if _, ok := ih[0]["this"]; !ok {
		t.Fatalf("access record lacks this: %v", ih[0])
	}
	if _, ok := ih[0]["stack"].([]any); !ok {
		t.Fatalf("access record stack = %v", ih[0]["stack"])
	}

	r = asMap(h.Call("wrap_clear", map[string]any{"browser_id": bid, "tab_id": tid}))
	if r["status"] != "cleared" || !(asFloat(r["count"]) >= 0) {
		t.Fatalf("wrap_clear = %v", r)
	}
	if rows := h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}); len(asList(rows)) != 0 {
		t.Fatalf("wrap_dump after clear = %v", rows)
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// See ADR-0004.
func TestWrapRecordsWipeInstallationPersistsIframes(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"wrap.html", "iframe-inner.html"}, "")
	url := fx.Base() + "/wrap.html"
	bid, tid := h.OpenBrowser(url)
	h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "jp", "expr": "JSON.parse"})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaWrapFixture === 'function'")

	h.Eval(bid, tid, `String(window.__oddaWrapParseAndReturn('{"x": 1}').x)`)
	if rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid})); !brHasWrap(rows, "jp") {
		t.Fatalf("wrap_dump = %v", rows)
	}
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaWrapFixture === 'function'")
	h.Call("wrap_clear", map[string]any{"browser_id": bid, "tab_id": tid})
	if rows := h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}); len(asList(rows)) != 0 {
		t.Fatalf("records must be wiped on navigation: %v", rows)
	}
	h.Eval(bid, tid, `String(window.__oddaWrapParseAndReturn('{"y": 2}').y)`)
	if rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid})); !brHasWrap(rows, "jp") {
		t.Fatalf("installation must persist across navigation: %v", rows)
	}

	h.Call("wrap_clear", map[string]any{"browser_id": bid, "tab_id": tid})
	h.Eval(bid, tid, "var f = document.getElementById('xframe'); var inner = f.contentWindow; inner.JSON.parse('{\"inf\": 1}'); 'ok'")
	if rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid})); !brHasWrap(rows, "jp") {
		t.Fatalf("same-origin iframe records must aggregate to the top frame: %v", rows)
	}
}

// See ADR-0040.
func TestWrapTruncationRemoveAndErrors(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"wrap.html", "iframe-inner.html"}, "")
	url := fx.Base() + "/wrap.html"
	bid, tid := h.OpenBrowser(url)
	for _, we := range [][2]string{{"jp", "JSON.parse"}, {"big", "Array.of"}, {"ael", "EventTarget.prototype.addEventListener"}} {
		h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": we[0], "expr": we[1]})
	}
	h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": "ih", "expr": "HTMLElement.prototype.innerHTML"})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaWrapFixture === 'function'")

	h.Eval(bid, tid, "Array.of.apply(null, new Array(150).fill(0).map(function(_, i) { return i; })); 'ok'")
	rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	var big []map[string]any
	for _, x := range rows {
		if asStr(x["wrap"]) == "big" {
			big = append(big, x)
		}
	}
	if len(big) == 0 {
		t.Fatalf("Array.of wrap recorded nothing: %v", rows)
	}
	ret := asMap(big[0]["ret"])
	if ret["type"] != "array" || ret["truncated"] != true || asFloat(ret["length"]) != 150 {
		t.Fatalf("truncated array = %v", ret)
	}

	r := asMap(h.Call("wrap_remove", map[string]any{"browser_id": bid, "name": "jp"}))
	if r["name"] != "jp" || r["removed"] != true {
		t.Fatalf("wrap_remove = %v", r)
	}
	names := []string{}
	for _, w := range brRows(t, h.Call("wrap_list", map[string]any{"browser_id": bid})) {
		names = append(names, asStr(w["name"]))
	}
	sort.Strings(names)
	if !brEqual(names, []string{"ael", "big", "ih"}) {
		t.Fatalf("wrap_list = %v", names)
	}

	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaWrapFixture === 'function'")
	h.Eval(bid, tid, `String(window.__oddaWrapParseAndReturn('{"z": 3}').z)`)
	if rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid})); brHasWrap(rows, "jp") {
		t.Fatalf("removed wrap still records: %v", rows)
	}
	h.Eval(bid, tid, "String(window.__oddaWrapSetSink('<i>bye</i>'))")
	if rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid})); !brHasWrap(rows, "ih") {
		t.Fatalf("access wrap stopped recording: %v", rows)
	}

	if got := h.CallErr("wrap_list", map[string]any{"browser_id": "zzzzz"}); got != "Browser zzzzz not found." {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("wrap_remove", map[string]any{"browser_id": bid, "name": "no-such-wrap"}); got != "Wrap 'no-such-wrap' not found" {
		t.Fatalf("err = %q", got)
	}
	// See ADR-0040, ADR-0010.
	r = asMap(h.Call("tabs_close", map[string]any{"browser_id": bid, "tab_id": tid}))
	if r["browser_closed"] != true {
		t.Fatalf("tabs_close = %v", r)
	}
	if want := []map[string]any{{"browser_id": bid, "state": "closed"}}; !brEqual(brRows(t, h.Call("browser_list", map[string]any{})), want) {
		t.Fatalf("browser_list = %v", h.Call("browser_list", map[string]any{}))
	}
}

func TestWrapAccessDataSlotsAndPageDefinedProps(t *testing.T) {
	t.Parallel()
	body := "<!doctype html><html><body><script>window.__oddaLib = 'page-set';</script></body></html>"
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	h.Call("userscript_install", map[string]any{"browser_id": bid, "name": "000-setup", "source": "window.__oddaOwn = 42;window.__oddaBase = {shared: 1};window.__oddaKid = Object.create(window.__oddaBase);"})
	for _, ne := range [][2]string{{"lib", "window.__oddaLib"}, {"own", "window.__oddaOwn"}, {"kid", "window.__oddaKid.shared"}, {"never", "window.__oddaNever"}} {
		r := asMap(h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": ne[0], "expr": ne[1]}))
		if r["name"] != ne[0] || r["type"] != "access" {
			t.Fatalf("wrap_access_add = %v", r)
		}
	}
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "window.__oddaLib === 'page-set'")

	dump := func(name string) []map[string]any {
		rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": name}))
		return rows
	}
	lib := dump("lib")
	found := false
	for _, x := range lib {
		if brEqual(x["args"], []any{"page-set"}) && x["ret"] == nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("lib records = %v", lib)
	}
	if got := h.Eval(bid, tid, "String(window.__oddaOwn)"); got != "42" {
		t.Fatalf("own = %q", got)
	}
	h.Eval(bid, tid, "window.__oddaOwn = 43; String(window.__oddaOwn)")
	own := dump("own")
	if !brHas(own, []any{}, float64(42)) || !brHas(own, []any{float64(43)}, nil) || !brHas(own, []any{}, float64(43)) {
		t.Fatalf("own records = %v", own)
	}
	h.Eval(bid, tid, "window.__oddaKid.shared = 2; String(window.__oddaKid.shared)")
	if got := h.Eval(bid, tid, "String(window.__oddaBase.shared)"); got != "1" {
		t.Fatalf("base shared = %q", got)
	}
	kid := dump("kid")
	if !brHas(kid, []any{float64(2)}, nil) || !brHas(kid, []any{}, float64(2)) {
		t.Fatalf("kid records = %v", kid)
	}
	out := h.Eval(bid, tid, "JSON.stringify({neverIn: '__oddaNever' in window, neverListed: Object.keys(window).indexOf('__oddaNever') >= 0, libListed: Object.keys(window).indexOf('__oddaLib') >= 0})")
	want := map[string]any{"neverIn": true, "neverListed": false, "libListed": true}
	if !brEqual(brJSON(t, out), want) {
		t.Fatalf("own = %s", out)
	}
}

func TestWrapAccessFrozenTargetsStayUnwrapped(t *testing.T) {
	t.Parallel()
	body := "<!doctype html><html><body>ok</body></html>"
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	h.Call("userscript_install", map[string]any{"browser_id": bid, "name": "000-setup", "source": "window.__oddaFrozen = Object.freeze({pinned: 1});Object.defineProperty(window, '__oddaPinned', {value: 7, writable: false, configurable: false, enumerable: true});"})
	for _, ne := range [][2]string{{"fz", "window.__oddaFrozen.pinned"}, {"pin", "window.__oddaPinned"}} {
		h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": ne[0], "expr": ne[1]})
	}
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "window.__oddaFrozen && window.__oddaPinned === 7")
	out := h.Eval(bid, tid, "window.__oddaFrozen.pinned = 9; window.__oddaPinned = 9; JSON.stringify([window.__oddaFrozen.pinned, window.__oddaPinned])")
	if !brEqual(brJSON(t, out), []any{float64(1), float64(7)}) {
		t.Fatalf("frozen targets = %s", out)
	}
	rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	if brHasWrap(rows, "fz") || brHasWrap(rows, "pin") {
		t.Fatalf("frozen targets must stay unwrapped: %v", rows)
	}
}

func TestWrapAccessProtoDataSlotIsPerReceiver(t *testing.T) {
	t.Parallel()
	body := "<!doctype html><html><body>ok</body></html>"
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	h.Call("userscript_install", map[string]any{"browser_id": bid, "name": "000-setup", "source": "window.__oddaProto = {flag: 1};window.__oddaA = Object.create(window.__oddaProto);window.__oddaB = Object.create(window.__oddaProto);"})
	h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": "flag", "expr": "window.__oddaProto.flag"})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "window.__oddaProto && window.__oddaA")
	h.Eval(bid, tid, "window.__oddaA.flag = 2")
	out := h.Eval(bid, tid, "JSON.stringify([window.__oddaA.flag, window.__oddaB.flag, window.__oddaProto.flag])")
	if !brEqual(brJSON(t, out), []any{float64(2), float64(1), float64(1)}) {
		t.Fatalf("per-receiver = %s", out)
	}
	flag := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "flag"}))
	if !brHas(flag, []any{float64(2)}, nil) || !brHas(flag, []any{}, float64(1)) {
		t.Fatalf("flag records = %v", flag)
	}
}

func TestWrapAccessOwnerAppearingLater(t *testing.T) {
	t.Parallel()
	body := "<!doctype html><html><body><script>window.libX = {modY: {flag: 1}};let gobjL = {flag: 1}; gobjL.flag = 8;</script></body></html>"
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	for _, ne := range [][2]string{{"late", "libX.modY.flag"}, {"glet", "gobjL.flag"}} {
		h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": ne[0], "expr": ne[1]})
	}
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "window.libX && window.libX.modY.flag === 1")
	h.Eval(bid, tid, "window.libX.modY.flag = 5; String(window.libX.modY.flag)")
	late := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "late"}))
	if !brHas(late, []any{float64(5)}, nil) || !brHas(late, []any{}, float64(5)) {
		t.Fatalf("late records = %v", late)
	}
	if got := h.Eval(bid, tid, "window.libX = {modY: {flag: 9}}; String(window.libX.modY.flag)"); got != "9" {
		t.Fatalf("libX replaced = %q", got)
	}
	h.Eval(bid, tid, "window.libX.modY.flag = 3")
	late = brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "late"}))
	if !brHas(late, []any{}, float64(9)) || !brHas(late, []any{float64(3)}, nil) {
		t.Fatalf("late records after replacement = %v", late)
	}
	rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	if brHasWrap(rows, "glet") {
		t.Fatalf("global let must stay unwrapped: %v", rows)
	}
}

func TestWrapAccessArmedChainSurvivesChurn(t *testing.T) {
	t.Parallel()
	body := "<!doctype html><html><body><script>for (var i = 0; i < 30; i++) window.libX = null;window.libX = {modY: {flag: 2}};</script></body></html>"
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": "churn", "expr": "libX.modY.flag"})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "window.libX && window.libX.modY.flag === 2")
	h.Eval(bid, tid, "window.libX.modY.flag = 6; String(window.libX.modY.flag)")
	churn := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "churn"}))
	if !brHas(churn, []any{float64(6)}, nil) || !brHas(churn, []any{}, float64(6)) {
		t.Fatalf("churn records = %v", churn)
	}
}

func TestWrapAccessExistingPrefixReplaced(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, "<!doctype html><html><body>ok</body></html>")
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	h.Call("userscript_install", map[string]any{"browser_id": bid, "name": "000-setup", "source": "window.libX = {};"})
	h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": "pfx", "expr": "libX.modY.flag"})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "window.libX && typeof window.libX === 'object'")
	h.Eval(bid, tid, "window.libX = {modY: {flag: 1}}; window.libX.modY.flag = 4; String(window.libX.modY.flag)")
	pfx := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "pfx"}))
	if !brHas(pfx, []any{float64(4)}, nil) || !brHas(pfx, []any{}, float64(4)) {
		t.Fatalf("pfx records = %v", pfx)
	}
}

func TestWrapCallsOwnerAndFunctionAppearingLater(t *testing.T) {
	t.Parallel()
	body := "<!doctype html><html><body><script>window.libC = {modC: {calc: function (x) { return x * 2; }}};window.__laterFn = function (y) { return y + 1; };</script></body></html>"
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	for _, ne := range [][2]string{{"calc", "libC.modC.calc"}, {"lf", "__laterFn"}} {
		h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": ne[0], "expr": ne[1]})
	}
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "window.libC && typeof window.__laterFn === 'function'")
	if got := h.Eval(bid, tid, "String(window.libC.modC.calc(21))"); got != "42" {
		t.Fatalf("calc = %q", got)
	}
	if got := h.Eval(bid, tid, "String(window.__laterFn(1))"); got != "2" {
		t.Fatalf("laterFn = %q", got)
	}
	dump := func(name string) []map[string]any {
		return brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": name}))
	}
	if !brHas(dump("calc"), []any{float64(21)}, float64(42)) || !brHas(dump("lf"), []any{float64(1)}, float64(2)) {
		t.Fatalf("records: calc=%v lf=%v", dump("calc"), dump("lf"))
	}
	h.Eval(bid, tid, "window.__laterFn = function (z) { return z * 10; }; String(window.__laterFn(4))")
	if !brHas(dump("lf"), []any{float64(4)}, float64(40)) {
		t.Fatalf("lf records after replacement = %v", dump("lf"))
	}
	h.Eval(bid, tid, "window.__laterFn = window.__laterFn; String(window.__laterFn(7))")
	var lf7 []map[string]any
	for _, x := range dump("lf") {
		if brEqual(x["args"], []any{float64(7)}) {
			lf7 = append(lf7, x)
		}
	}
	if len(lf7) != 1 || !brEqual(lf7[0]["ret"], float64(70)) {
		t.Fatalf("self-assignment must not double-wrap: %v", lf7)
	}
}

func TestWrapRecordsPageDeclaredGlobals(t *testing.T) {
	t.Parallel()
	body := "<!doctype html><html><body><script>function jsAlert() { return 'alerted'; }var declVar = 5;</script></body></html>"
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "jsa", "expr": "jsAlert"})
	h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": "dv", "expr": "window.declVar"})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof jsAlert === 'function' && declVar === 5")
	if got := h.Eval(bid, tid, "String(jsAlert())"); got != "alerted" {
		t.Fatalf("jsAlert = %q", got)
	}
	h.Eval(bid, tid, "window.declVar = 6; String(window.declVar)")
	dump := func(name string) []map[string]any {
		return brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": name}))
	}
	if !brHas(dump("jsa"), []any{}, "alerted") || !brHas(dump("dv"), []any{float64(6)}, nil) || !brHas(dump("dv"), []any{}, float64(6)) {
		t.Fatalf("declared globals: jsa=%v dv=%v", dump("jsa"), dump("dv"))
	}
}

func TestWrapLiveAttachConstructorsPromisesBigIntAndPreRedirect(t *testing.T) {
	t.Parallel()
	body := `<!doctype html><html><body>
		<div id="box" class="card"></div>
		<script>
			window.Tok = class Tok { constructor(v) { this.v = v; } static kind() { return "tok"; } };
			window.Svc = {
				async fetchVal(x) { return { doubled: x * 2 }; },
				inspect(b, e, u, el) { return { ok: true, tag: el.tagName }; },
				helper() { return 1; }
			};
			window.BareGlob = "init";
			window.FrozenObj = Object.freeze({ x: 1 });
		</script>
	</body></html>`
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	url := fx.Base() + "/"
	bid, tid := h.OpenBrowser(url)
	h.WaitFor(bid, tid, "typeof window.Tok === 'function'")

	if got := h.CallErr("wrap_calls_add", map[string]any{"browser_id": bid, "name": "bad", "expr": "1 + 2"}); !strings.Contains(got, "invalid wrap target") {
		t.Fatalf("expected validation error, got %q", got)
	}

	r := asMap(h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "tok", "expr": "Tok"}))
	if r["live"] == nil {
		t.Fatalf("expected live attach status: %v", r)
	}
	h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "urlctor", "expr": "URL"})
	h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "fval", "expr": "Svc.fetchVal"})
	h.Call("wrap_calls_add", map[string]any{"browser_id": bid, "name": "insp", "expr": "Svc.inspect"})
	h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": "bare", "expr": "BareGlob"})
	fz := asMap(h.Call("wrap_access_add", map[string]any{"browser_id": bid, "name": "fz", "expr": "FrozenObj.x"}))
	if fzLive := asMap(asMap(fz["live"])["1"]); fzLive["status"] != "unwrappable" {
		t.Fatalf("frozen target must report unwrappable: %v", fz)
	}

	if got := h.Eval(bid, tid, "var t = new Tok(7n); String(t instanceof Tok) + ':' + Tok.kind() + ':' + new URL('https://example.test/p').pathname"); got != "true:tok:/p" {
		t.Fatalf("constructor eval = %q", got)
	}
	if got := h.Eval(bid, tid, "await Svc.fetchVal(21)"); !strings.Contains(got, "42") {
		t.Fatalf("async eval = %q", got)
	}
	h.Eval(bid, tid, "Svc.inspect(9007199254740993123n, new TypeError('boom'), new Uint8Array([0x68, 0x69]), document.getElementById('box'))")
	h.Eval(bid, tid, "BareGlob = 'updated'; BareGlob")

	rows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	if len(rows) < 5 {
		t.Fatalf("BigInt must not poison wrap_dump, got %d rows: %v", len(rows), rows)
	}
	inspRows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "insp"}))
	if len(inspRows) != 1 {
		t.Fatalf("inspRows = %v", inspRows)
	}
	args := asList(inspRows[0]["args"])
	if asMap(args[0])["type"] != "bigint" || asMap(args[1])["type"] != "error" || asMap(args[2])["hex"] != "6869" || asMap(args[3])["selector"] != "div#box" {
		t.Fatalf("serialized args = %v", args)
	}
	if _, hasSrc := asMap(asMap(inspRows[0]["this"])["helper"])["source"]; hasSrc {
		t.Fatalf("this sibling methods must not include source: %v", inspRows[0]["this"])
	}

	fvalRows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "fval"}))
	if len(fvalRows) != 1 || asMap(fvalRows[0]["ret"])["state"] != "fulfilled" {
		t.Fatalf("promise settlement not recorded: %v", fvalRows)
	}
	bareRows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "name": "bare"}))
	hasSet, hasGet := false, false
	for _, b := range bareRows {
		if b["op"] == "set" {
			hasSet = true
		}
		if b["op"] == "get" {
			hasGet = true
		}
	}
	if !hasSet || !hasGet {
		t.Fatalf("bare global access wrap op missing: %v", bareRows)
	}

	sum := asMap(h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "summary": true}))
	if asFloat(sum["total"]) < 5 || asMap(asMap(sum["status"])["fz"])["status"] != "unwrappable" {
		t.Fatalf("summary = %v", sum)
	}
	tailed := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "tail": 2}))
	if len(tailed) != 2 {
		t.Fatalf("tail = %v", tailed)
	}

	h.Navigate(bid, tid, url+"?next=1")
	h.WaitFor(bid, tid, "typeof window.Tok === 'function'")
	allRows := brRows(t, h.Call("wrap_dump", map[string]any{"browser_id": bid, "tab_id": tid, "all_navigations": true, "name": "insp"}))
	if len(allRows) < 1 {
		t.Fatalf("all_navigations must retain pre-navigation records: %v", allRows)
	}
}
