package e2e

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

func brFind(t *testing.T, h *Harness, bid string, tid int, args map[string]any) string {
	t.Helper()
	args["browser_id"] = bid
	args["tab_id"] = tid
	found, ok := h.Call("page_find", args).(string)
	if !ok {
		t.Fatalf("page_find returned %v", found)
	}
	return found
}

func brLines(s string) []string {
	return strings.Split(s, "\n")
}

// See ADR-0025, ADR-0039.
func TestPageFindReturnsMatchWithContextAndPath(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-find.html", "page-find-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-find.html")

	full := h.PageSnapshot(bid, tid)
	found := brFind(t, h, bid, tid, map[string]any{"regex": "Create account"})
	if !strings.Contains(found, "Create account") || !strings.HasPrefix(found, "[1] ") || !strings.Contains(found, "Deep username") || !strings.Contains(found, "Filler paragraph one") || strings.Contains(found, "Pricing overview") {
		t.Fatalf("page_find = %s", found)
	}
	if first := brLines(found)[0]; !strings.Contains(first, "Signup form") {
		t.Fatalf("first line = %q", first)
	}
	if len(brLines(found)) >= len(brLines(full))/2 {
		t.Fatalf("page_find returned %d of %d lines", len(brLines(found)), len(brLines(full)))
	}

	ref := brPluckRef(t, found, "Create account", `\[ref=(e\d+)\]`)
	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref}))
	if r["status"] != "clicked" {
		t.Fatalf("page_click = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('click-result').textContent"); out != "click result: account created" {
		t.Fatalf("click-result = %q", out)
	}
}

// See ADR-0025.
func TestPageFindSameNameMatchesGetDistinctPaths(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-find.html", "page-find-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-find.html")

	found := brFind(t, h, bid, tid, map[string]any{"regex": "Download report"})
	blocks := strings.Split(found, "\n\n")
	if len(blocks) != 2 {
		t.Fatalf("expected 2 windows, got %d: %q", len(blocks), found)
	}
	firsts := []string{brLines(blocks[0])[0], brLines(blocks[1])[0]}
	if !strings.HasPrefix(firsts[0], "[1] ") || !strings.HasPrefix(firsts[1], "[2] ") {
		t.Fatalf("window headers = %v", firsts)
	}
	paths := strings.Join(firsts, " | ")
	if !strings.Contains(paths, "primary") || !strings.Contains(paths, "Downloads") {
		t.Fatalf("paths = %v", firsts)
	}
	if !strings.Contains(firsts[0], "navigation") {
		t.Fatalf("first path = %q", firsts[0])
	}
	if !strings.Contains(blocks[0], "link") || !strings.Contains(blocks[1], "button") {
		t.Fatalf("windows = %q", found)
	}
}

// See ADR-0025.
func TestPageFindAdjacentMatchesCoalesceIntoOneWindow(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-find.html", "page-find-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-find.html")

	found := brFind(t, h, bid, tid, map[string]any{"regex": "[Ee]mail"})
	if blocks := strings.Split(found, "\n\n"); len(blocks) != 1 {
		t.Fatalf("adjacent matches must coalesce: %q", found)
	}
	if !strings.Contains(found, "Email address") || !strings.Contains(found, "Email confirmation") {
		t.Fatalf("page_find = %s", found)
	}
}

// See ADR-0025.
func TestPageFindRegexSemanticsAndNoMatch(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-find.html", "page-find-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-find.html")

	if strict := brFind(t, h, bid, tid, map[string]any{"regex": "EMAIL"}); strict != "No matches for /EMAIL/ in snapshot" {
		t.Fatalf("strict = %q", strict)
	}
	if insensitive := brFind(t, h, bid, tid, map[string]any{"regex": "(?i)email"}); !strings.Contains(insensitive, "Email address") {
		t.Fatalf("insensitive = %s", insensitive)
	}
}

// See ADR-0025.
func TestPageFindReachesIntoIframes(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-find.html", "page-find-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-find.html")
	h.WaitFor(bid, tid, "document.getElementById('find-inner-frame').contentWindow.__oddaPageFindIframeLoaded === true")

	found := brFind(t, h, bid, tid, map[string]any{"regex": "Iframe target"})
	iref := brPluckRef(t, found, "Iframe target", `\[ref=(f\d+e\d+)\]`)
	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": iref}))
	if r["status"] != "clicked" || r["ref"] != iref {
		t.Fatalf("page_click = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('find-inner-frame').contentWindow.document.getElementById('iframe-result').textContent"); out != "iframe result: clicked" {
		t.Fatalf("iframe-result = %q", out)
	}
}

// See ADR-0025, ADR-0026.
func TestPageSnapshotDepthCapsRenderButKeepsRefsAlive(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-find.html", "page-find-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-find.html")

	full := h.PageSnapshot(bid, tid)
	deepLine := ""
	for _, l := range brLines(full) {
		if strings.Contains(l, "Deep username") && strings.Contains(l, "[ref=") {
			deepLine = l
			break
		}
	}
	if deepLine == "" {
		t.Fatalf("no deep username line: %s", full)
	}
	deepRef := regexp.MustCompile(`\[ref=(e\d+)\]`).FindStringSubmatch(deepLine)[1]

	shallow, ok := h.Call("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid, "depth": 1}).(string)
	if !ok || shallow == "" || strings.Contains(shallow, "Deep username") {
		t.Fatalf("depth=1 snapshot = %q", shallow)
	}

	h.Call("page_fill", map[string]any{"browser_id": bid, "tab_id": tid, "ref": deepRef, "value": "alice"})
	if out := h.Eval(bid, tid, "document.getElementById('deep-username').value"); out != "alice" {
		t.Fatalf("deep-username = %q", out)
	}
}

// See ADR-0025, ADR-0028.
func TestPageFindBoxesFeedACoordinateClick(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-find.html", "page-find-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-find.html")

	found := brFind(t, h, bid, tid, map[string]any{"regex": "Fixed target", "boxes": true})
	line := ""
	for _, l := range brLines(found) {
		if strings.Contains(l, "Fixed target") {
			line = l
			break
		}
	}
	m := regexp.MustCompile(`\[box=(\d+(?:\.\d+)?),(\d+(?:\.\d+)?),(\d+(?:\.\d+)?),(\d+(?:\.\d+)?)\]`).FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("no [box=...] on match line: %q", line)
	}
	nums := make([]float64, 4)
	for i, g := range m[1:] {
		nums[i], _ = strconv.ParseFloat(g, 64)
	}
	x, y, w, hgt := nums[0], nums[1], nums[2], nums[3]
	if w != 100.0 || hgt != 50.0 {
		t.Fatalf("box = %v", nums)
	}
	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "x": x + w/2, "y": y + hgt/2}))
	if r["status"] != "clicked" {
		t.Fatalf("page_click = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('box-result').textContent"); out != "box result: clicked" {
		t.Fatalf("box-result = %q", out)
	}

	if plain := brFind(t, h, bid, tid, map[string]any{"regex": "Fixed target"}); strings.Contains(plain, "[box=") {
		t.Fatalf("plain page_find must not carry boxes: %s", plain)
	}
}

// See ADR-0025.
func TestPageFindInvalidRegexErrorsCleanly(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-find.html", "page-find-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-find.html")
	if err := h.CallErr("page_find", map[string]any{"browser_id": bid, "tab_id": tid, "regex": "([unclosed"}); !strings.HasPrefix(err, "Invalid regex:") {
		t.Fatalf("err = %q", err)
	}
}
