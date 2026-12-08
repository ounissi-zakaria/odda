package e2e

import (
	"strconv"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0005.
func brFixtureCounts(t *testing.T, r map[string]any) []float64 {
	t.Helper()
	counts := []float64{}
	for _, s := range asList(r["scripts"]) {
		sm := asMap(s)
		if asStr(sm["url"]) == "" || !strings.Contains(asStr(sm["url"]), "coverage.html") {
			continue
		}
		for _, f := range asList(sm["functions"]) {
			for _, x := range asList(asMap(f)["ranges"]) {
				counts = append(counts, asFloat(asMap(x)["count"]))
			}
		}
	}
	return counts
}

func brMinMax(values []float64) (float64, float64) {
	lo, hi := values[0], values[0]
	for _, v := range values[1:] {
		if v < lo {
			lo = v
		}
		if v > hi {
			hi = v
		}
	}
	return lo, hi
}

func TestCoverageStartSnapshotStop(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"coverage.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/coverage.html")
	h.WaitFor(bid, tid, "typeof window.__oddaCoverageFixture === 'function'")

	r := asMap(h.Call("coverage_start", map[string]any{"browser_id": bid, "tab_id": tid}))
	if r["status"] != "recording" {
		t.Fatalf("coverage_start = %v", r)
	}
	if out := h.Eval(bid, tid, "String(window.__oddaCoverageFixture(true))"); out != "taken-branch" {
		t.Fatalf("fixture = %q", out)
	}
	r = asMap(h.Call("coverage_snapshot", map[string]any{"browser_id": bid, "tab_id": tid}))
	urls := []string{}
	for _, s := range asList(r["scripts"]) {
		if u := asStr(asMap(s)["url"]); u != "" {
			urls = append(urls, u)
		}
	}
	counts := brFixtureCounts(t, r)
	lo, hi := brMinMax(counts)
	coverageURL := false
	for _, u := range urls {
		coverageURL = coverageURL || strings.Contains(u, "coverage.html")
	}
	if !coverageURL || !(hi > 0) || lo != 0 {
		t.Fatalf("snapshot: urls=%v counts=%v", urls, counts)
	}

	h.Eval(bid, tid, "String(window.__oddaCoverageFixture(true))")
	r = asMap(h.Call("coverage_stop", map[string]any{"browser_id": bid, "tab_id": tid}))
	lo, hi = brMinMax(brFixtureCounts(t, r))
	if !(hi >= 2) || lo != 0 {
		t.Fatalf("stop counts = %v", brFixtureCounts(t, r))
	}
	if got := h.CallErr("coverage_stop", map[string]any{"browser_id": bid, "tab_id": tid}); got != "Tab "+strconv.Itoa(tid)+" is not recording coverage." {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("coverage_start", map[string]any{"browser_id": bid, "tab_id": 9999}); got != "Tab 9999 not found in browser "+bid+"." {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("coverage_start", map[string]any{"browser_id": "zzzzz", "tab_id": tid}); got != "Browser zzzzz not found." {
		t.Fatalf("err = %q", got)
	}
}

// See ADR-0005.
func TestCoveragePerTabAndSurvivesNavigation(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"coverage.html"}, "")
	url := fx.Base() + "/coverage.html"
	bid, tid := h.OpenBrowser(url)
	h.WaitFor(bid, tid, "typeof window.__oddaCoverageFixture === 'function'")

	r := asMap(h.Call("tabs_open", map[string]any{"browser_id": bid, "url": url}))
	tid2 := asInt(r["tab_id"])
	h.WaitFor(bid, tid2, "typeof window.__oddaCoverageFixture === 'function'")
	h.Call("coverage_start", map[string]any{"browser_id": bid, "tab_id": tid2})
	h.Eval(bid, tid2, "String(window.__oddaCoverageFixture(true))")
	r = asMap(h.Call("coverage_stop", map[string]any{"browser_id": bid, "tab_id": tid2}))
	lo, hi := brMinMax(brFixtureCounts(t, r))
	if !(hi >= 1) || lo != 0 {
		t.Fatalf("tab2 counts = %v", brFixtureCounts(t, r))
	}
	h.Call("tabs_close", map[string]any{"browser_id": bid, "tab_id": tid2})

	h.Call("coverage_start", map[string]any{"browser_id": bid, "tab_id": tid})
	h.Navigate(bid, tid, url)
	h.WaitFor(bid, tid, "typeof window.__oddaCoverageFixture === 'function'")
	r = asMap(h.Call("coverage_snapshot", map[string]any{"browser_id": bid, "tab_id": tid}))
	_, navMax := brMinMax(brFixtureCounts(t, r))
	if !(navMax > 0) {
		t.Fatalf("navigation snapshot counts = %v", brFixtureCounts(t, r))
	}
	h.Eval(bid, tid, "String(window.__oddaCoverageFixture(true))")
	r = asMap(h.Call("coverage_stop", map[string]any{"browser_id": bid, "tab_id": tid}))
	lo, hi = brMinMax(brFixtureCounts(t, r))
	if !(hi >= navMax) || lo != 0 {
		t.Fatalf("stop counts = %v (navigation max %v)", brFixtureCounts(t, r), navMax)
	}
}

func TestCoverageFilteringLinesDeltaAndPreNavDrain(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"coverage.html", "index.html"}, "")
	covURL := fx.Base() + "/coverage.html"
	idxURL := fx.Base() + "/index.html"
	bid, tid := h.OpenBrowser(covURL)
	h.WaitFor(bid, tid, "typeof window.__oddaCoverageFixture === 'function'")

	h.Call("coverage_start", map[string]any{"browser_id": bid, "tab_id": tid})
	h.Eval(bid, tid, "String(window.__oddaCoverageFixture(true))")

	snap := asMap(h.Call("coverage_snapshot", map[string]any{"browser_id": bid, "tab_id": tid, "only_executed": true, "with_lines": true}))
	for _, s := range asList(snap["scripts"]) {
		u := asStr(asMap(s)["url"])
		if u == "" || strings.HasPrefix(u, "chrome-extension://") {
			t.Fatalf("default coverage must exclude internal scripts: %q", u)
		}
	}
	var hasLines bool
	for _, s := range asList(snap["scripts"]) {
		if !strings.Contains(asStr(asMap(s)["url"]), "coverage.html") {
			continue
		}
		for _, f := range asList(asMap(s)["functions"]) {
			for _, rg := range asList(asMap(f)["ranges"]) {
				m := asMap(rg)
				if asFloat(m["count"]) == 0 {
					t.Fatalf("only_executed must exclude zero-count ranges: %v", m)
				}
				if _, ok := m["start_line"]; ok && asStr(m["snippet"]) != "" {
					hasLines = true
				}
			}
		}
	}
	if !hasLines {
		t.Fatalf("with_lines must attach start_line and snippet: %v", snap)
	}

	h.Eval(bid, tid, "String(window.__oddaCoverageFixture(false))")
	h.Navigate(bid, tid, idxURL)
	stop := asMap(h.Call("coverage_stop", map[string]any{"browser_id": bid, "tab_id": tid, "summary": true, "url_filter": "coverage.html"}))
	scripts := asList(stop["scripts"])
	if len(scripts) == 0 {
		t.Fatalf("pre-nav drain must preserve coverage.html across navigate: %v", stop)
	}
	sum := asMap(scripts[0])
	execFns := asList(sum["executed_functions"])
	if !(asFloat(sum["functions_executed"]) >= 1) || len(execFns) == 0 || !(asFloat(asMap(execFns[0])["count"]) >= 2) {
		t.Fatalf("summary = %v", sum)
	}
}
