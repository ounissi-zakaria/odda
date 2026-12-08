package e2e

import (
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0004.
func TestLogpointPlantRecordListAndRemove(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"logpoint.html", "logpoint.js"}, "")
	jsURL := fx.Base() + "/logpoint.js"
	url := fx.Base() + "/logpoint.html"
	bid, tid := h.OpenBrowser(url)
	h.WaitFor(bid, tid, "typeof window.__oddaLogpointFixture === 'function'")

	r := asMap(h.Call("logpoint_add", map[string]any{"browser_id": bid, "tab_id": tid, "url": jsURL, "line": 2, "col": 0, "expr": "greeting"}))
	if r["status"] != "planted" || r["id"] == nil {
		t.Fatalf("logpoint_add = %v", r)
	}
	if _, has := r["warning"]; has {
		t.Fatalf("a loaded script must not warn: %v", r)
	}
	if out := h.Eval(bid, tid, "String(window.__oddaLogpointFixture('world'))"); out != "hello world" {
		t.Fatalf("fixture = %q", out)
	}
	rows := brRows(t, h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	if len(rows) < 1 {
		t.Fatalf("logpoint_dump = %v", rows)
	}
	rec := rows[0]
	for _, k := range []string{"logpoint", "url", "line", "col"} {
		if _, has := rec[k]; !has {
			t.Fatalf("record lacks %s: %v", k, rec)
		}
	}
	if !strings.Contains(asStr(rec["url"]), "/logpoint.js") || asFloat(rec["line"]) != 2 || asFloat(rec["col"]) != 0 || rec["value"] != "hello world" || rec["error"] != nil {
		t.Fatalf("record = %v", rec)
	}
	list := brRows(t, h.Call("logpoint_list", map[string]any{"browser_id": bid, "tab_id": tid}))
	if len(list) != 1 || !strings.Contains(asStr(list[0]["url"]), "/logpoint.js") || asFloat(list[0]["line"]) != 2 || asFloat(list[0]["col"]) != 0 || list[0]["expr"] != "greeting" {
		t.Fatalf("logpoint_list = %v", list)
	}

	r = asMap(h.Call("logpoint_add", map[string]any{"browser_id": bid, "tab_id": tid, "url": jsURL, "line": 1, "col": 0, "expr": "noSuchLocal"}))
	if r["status"] != "planted" {
		t.Fatalf("logpoint_add = %v", r)
	}
	r = asMap(h.Call("logpoint_clear", map[string]any{"browser_id": bid, "tab_id": tid}))
	if r["status"] != "cleared" || !(asFloat(r["count"]) >= 0) {
		t.Fatalf("logpoint_clear = %v", r)
	}
	h.Eval(bid, tid, "String(window.__oddaLogpointFixture('world'))")
	rows = brRows(t, h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	var errs []map[string]any
	for _, x := range rows {
		if x["error"] != nil && x["error"] != "" {
			errs = append(errs, x)
		}
	}
	if len(errs) == 0 || errs[0]["value"] != nil || !strings.Contains(asStr(errs[0]["error"]), "ReferenceError") {
		t.Fatalf("error records = %v", errs)
	}

	h.Call("logpoint_clear", map[string]any{"browser_id": bid, "tab_id": tid})
	h.Eval(bid, tid, "String(window.__oddaLogpointFixture('first'))")
	h.Eval(bid, tid, "String(window.__oddaLogpointFixture('second'))")
	rows = brRows(t, h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	vals := 0
	for _, x := range rows {
		if v, _ := x["value"].(string); v == "hello first" || v == "hello second" {
			vals++
		}
	}
	if vals != 2 {
		t.Fatalf("expected two value records, got %v", rows)
	}

	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaLogpointFixture === 'function'")
	if rows := h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid}); len(asList(rows)) != 0 {
		t.Fatalf("records must be wiped on navigation: %v", rows)
	}
	h.Eval(bid, tid, "String(window.__oddaLogpointFixture('after-nav'))")
	rows = brRows(t, h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	found := false
	for _, x := range rows {
		if x["value"] == "hello after-nav" {
			found = true
		}
	}
	if !found {
		t.Fatalf("logpoint must re-bind after navigation: %v", rows)
	}
	list = brRows(t, h.Call("logpoint_list", map[string]any{"browser_id": bid, "tab_id": tid}))
	exprs := []string{}
	for _, lp := range list {
		exprs = append(exprs, asStr(lp["expr"]))
	}
	sort.Strings(exprs)
	if !brEqual(exprs, []string{"greeting", "noSuchLocal"}) {
		t.Fatalf("logpoint_list = %v", exprs)
	}

	var lpid string
	for _, lp := range list {
		if lp["expr"] == "noSuchLocal" {
			lpid = asStr(lp["id"])
		}
	}
	r = asMap(h.Call("logpoint_remove", map[string]any{"browser_id": bid, "tab_id": tid, "lp_id": lpid}))
	if r["status"] != "removed" || r["id"] != lpid {
		t.Fatalf("logpoint_remove = %v", r)
	}
	list = brRows(t, h.Call("logpoint_list", map[string]any{"browser_id": bid, "tab_id": tid}))
	if len(list) != 1 || list[0]["expr"] != "greeting" {
		t.Fatalf("logpoint_list after remove = %v", list)
	}

	h.Call("logpoint_clear", map[string]any{"browser_id": bid, "tab_id": tid})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaLogpointFixture === 'function'")
	h.Eval(bid, tid, "String(window.__oddaLogpointFixture('after-remove'))")
	rows = brRows(t, h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid}))
	afterRemove, withError := false, false
	for _, x := range rows {
		if x["value"] == "hello after-remove" {
			afterRemove = true
		}
		if e, _ := x["error"].(string); e != "" {
			withError = true
		}
	}
	if !afterRemove || withError {
		t.Fatalf("removed logpoint still records: %v", rows)
	}
}

func TestLogpointWarningsErrorsAndTabSession(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"logpoint.html", "logpoint.js"}, "")
	jsURL := fx.Base() + "/logpoint.js"
	url := fx.Base() + "/logpoint.html"
	bid, tid := h.OpenBrowser(url)
	h.WaitFor(bid, tid, "typeof window.__oddaLogpointFixture === 'function'")
	h.Call("logpoint_add", map[string]any{"browser_id": bid, "tab_id": tid, "url": jsURL, "line": 2, "col": 0, "expr": "greeting"})

	r := asMap(h.Call("logpoint_add", map[string]any{"browser_id": bid, "tab_id": tid, "url": fx.Base() + "/does-not-exist.js", "line": 0, "col": 0, "expr": "x"}))
	if r["status"] != "planted" {
		t.Fatalf("logpoint_add = %v", r)
	}
	if w, ok := r["warning"].(string); !ok || w == "" {
		t.Fatalf("warning = %v", r["warning"])
	}
	if got := h.CallErr("logpoint_add", map[string]any{"browser_id": bid, "tab_id": tid, "url": jsURL, "line": 2, "col": 0, "expr": "greeting"}); !strings.Contains(got, "A logpoint already exists at") {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("logpoint_remove", map[string]any{"browser_id": bid, "tab_id": tid, "lp_id": "lp-nope"}); !strings.Contains(got, "Logpoint lp-nope not found in tab "+strconv.Itoa(tid)+".") {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("logpoint_add", map[string]any{"browser_id": bid, "tab_id": 9999, "url": "http://x", "line": 0, "col": 0, "expr": "x"}); got != "Tab 9999 not found in browser "+bid+"." {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("logpoint_list", map[string]any{"browser_id": "zzzzz", "tab_id": tid}); got != "Browser zzzzz not found." {
		t.Fatalf("err = %q", got)
	}

	// See ADR-0004, ADR-0040.
	r = asMap(h.Call("tabs_open", map[string]any{"browser_id": bid, "url": url}))
	newTID := asInt(r["tab_id"])
	h.WaitFor(bid, newTID, "typeof window.__oddaLogpointFixture === 'function'")
	h.Call("tabs_close", map[string]any{"browser_id": bid, "tab_id": tid})
	if got := h.CallErr("logpoint_list", map[string]any{"browser_id": bid, "tab_id": tid}); got != "Tab "+strconv.Itoa(tid)+" not found in browser "+bid+"." {
		t.Fatalf("err = %q", got)
	}
	if rows := h.Call("logpoint_list", map[string]any{"browser_id": bid, "tab_id": newTID}); len(asList(rows)) != 0 {
		t.Fatalf("logpoints must not survive tab close: %v", rows)
	}
}

func TestLogpointSearchWhenStackBigIntAndAllNavigations(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"logpoint.html", "logpoint.js"}, "")
	url := fx.Base() + "/logpoint.html"
	bid, tid := h.OpenBrowser(url)
	h.WaitFor(bid, tid, "typeof window.__oddaLogpointFixture === 'function'")

	scripts := brRows(t, h.Call("scripts_list", map[string]any{"browser_id": bid, "tab_id": tid}))
	foundJS := false
	for _, s := range scripts {
		if strings.HasSuffix(asStr(s["url"]), "/logpoint.js") {
			foundJS = true
		}
		if strings.HasPrefix(asStr(s["url"]), "chrome-extension://") {
			t.Fatalf("scripts_list must exclude extensions by default: %v", scripts)
		}
	}
	if !foundJS {
		t.Fatalf("scripts_list missing logpoint.js: %v", scripts)
	}

	matches := brRows(t, h.Call("script_search", map[string]any{"browser_id": bid, "tab_id": tid, "query": "return greeting"}))
	if len(matches) != 1 {
		t.Fatalf("script_search = %v", matches)
	}
	jsURL := asStr(matches[0]["url"])
	line := asInt(matches[0]["line"])
	col := asInt(matches[0]["col"])

	if got := h.CallErr("logpoint_add", map[string]any{"browser_id": bid, "tab_id": tid, "url": jsURL, "line": line, "col": col, "expr": "a +"}); !strings.Contains(got, "invalid JavaScript expression") {
		t.Fatalf("syntax error expr must fail at install time: %q", got)
	}

	r := asMap(h.Call("logpoint_add", map[string]any{
		"browser_id": bid, "tab_id": tid, "url": jsURL, "line": line, "col": col,
		"expr": "({ greeting, big: 9007199254740993123n })", "when": "name === 'target'", "include_stack": true,
	}))
	if len(asList(r["resolved_locations"])) == 0 {
		t.Fatalf("expected resolved_locations: %v", r)
	}
	lpID := asStr(r["id"])

	h.Eval(bid, tid, "window.__oddaLogpointFixture('skip')")
	h.Eval(bid, tid, "window.__oddaLogpointFixture('target')")

	rows := brRows(t, h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid, "lp_id": lpID}))
	if len(rows) != 1 {
		t.Fatalf("when filter must record only target hit, got %v", rows)
	}
	val := asMap(rows[0]["value"])
	if val["greeting"] != "hello target" || asMap(val["big"])["type"] != "bigint" {
		t.Fatalf("record value = %v", val)
	}
	if len(asList(rows[0]["stack"])) == 0 {
		t.Fatalf("include_stack must capture stack: %v", rows[0])
	}

	h.Navigate(bid, tid, url+"?reload=1")
	h.WaitFor(bid, tid, "typeof window.__oddaLogpointFixture === 'function'")
	if cur := h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid}); len(asList(cur)) != 0 {
		t.Fatalf("default dump must scope to current page: %v", cur)
	}
	all := brRows(t, h.Call("logpoint_dump", map[string]any{"browser_id": bid, "tab_id": tid, "all_navigations": true, "lp_id": lpID}))
	if len(all) != 1 || asMap(all[0]["value"])["greeting"] != "hello target" {
		t.Fatalf("all_navigations must retain pre-navigation logpoint hit: %v", all)
	}
}
