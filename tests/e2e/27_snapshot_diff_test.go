package e2e

import (
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

const (
	brNoChanges  = "(no changes since previous snapshot)"
	brNoBaseline = "(no previous snapshot for this depth"
)

func brDiff(h *Harness, bid string, tid int, extra map[string]any) string {
	h.T.Helper()
	args := map[string]any{"browser_id": bid, "tab_id": tid, "diff": true}
	for k, v := range extra {
		args[k] = v
	}
	diff, ok := h.Call("page_snapshot", args).(string)
	if !ok {
		h.T.Fatalf("page_snapshot diff returned %v", diff)
	}
	return diff
}

func brLinesWith(text, needle string) []string {
	out := []string{}
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, needle) {
			out = append(out, l)
		}
	}
	return out
}

func brAllPrefixed(lines []string, prefix string) bool {
	for _, l := range lines {
		if !strings.HasPrefix(l, prefix) {
			return false
		}
	}
	return true
}

// See ADR-0026.
func TestFirstDiffAnnouncesFullTreeThenNoChangeSentinel(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-snapshot-diff.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-snapshot-diff.html")

	first := brDiff(h, bid, tid, nil)
	if !strings.HasPrefix(first, brNoBaseline) || !strings.Contains(first, "Diff target") || !strings.Contains(first, "alpha item") || !strings.Contains(first, "Add item") {
		t.Fatalf("first diff = %s", first)
	}
	if second := brDiff(h, bid, tid, nil); second != brNoChanges {
		t.Fatalf("second diff = %q", second)
	}
}

// See ADR-0026.
func TestDiffShowsChangeAndPlusRefIsActionable(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-snapshot-diff.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-snapshot-diff.html")

	full := h.PageSnapshot(bid, tid)
	addRef := brPluckRef(t, full, "Add item", `\[ref=(e\d+)\]`)
	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": addRef}))
	if r["status"] != "clicked" {
		t.Fatalf("page_click = %v", r)
	}

	diff := brDiff(h, bid, tid, nil)
	plus := brLinesWith(diff, "gamma action")
	if diff == brNoChanges || strings.Contains(diff, "alpha item") || strings.Contains(diff, "Rename heading") || !strings.HasPrefix(diff, "[1] ") || len(plus) == 0 || !brAllPrefixed(plus, "+ ") {
		t.Fatalf("diff = %s", diff)
	}

	ref := brPluckRef(t, diff, "gamma action", `\[ref=(e\d+)\]`)
	r = asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref}))
	if r["status"] != "clicked" {
		t.Fatalf("page_click = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('status').textContent"); out != "gamma clicked" {
		t.Fatalf("status = %q", out)
	}
}

// See ADR-0026.
func TestDiffReportsRemovalWithMinusLines(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-snapshot-diff.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-snapshot-diff.html")

	full := h.PageSnapshot(bid, tid)
	ref := brPluckRef(t, full, "Remove first item", `\[ref=(e\d+)\]`)
	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})

	diff := brDiff(h, bid, tid, nil)
	minus := brLinesWith(diff, "alpha item")
	if len(minus) == 0 || !brAllPrefixed(minus, "- ") || len(brLinesWith(diff, "gamma")) != 0 {
		t.Fatalf("diff = %s", diff)
	}
}

// See ADR-0026.
func TestNavigationWipesBaseline(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-snapshot-diff.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-snapshot-diff.html")

	h.PageSnapshot(bid, tid)
	h.Navigate(bid, tid, fx.Base()+"/page-snapshot-diff.html")
	diff := brDiff(h, bid, tid, nil)
	if !strings.HasPrefix(diff, brNoBaseline) || !strings.Contains(diff, "alpha item") {
		t.Fatalf("diff = %s", diff)
	}
}

// See ADR-0026.
func TestDepthShapesNeverCrossDiff(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-snapshot-diff.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-snapshot-diff.html")

	h.PageSnapshot(bid, tid)

	capped := brDiff(h, bid, tid, map[string]any{"depth": 2})
	if !strings.HasPrefix(capped, brNoBaseline) {
		t.Fatalf("capped = %s", capped)
	}
	if second := brDiff(h, bid, tid, map[string]any{"depth": 2}); second != brNoChanges {
		t.Fatalf("second = %q", second)
	}
	if plain := brDiff(h, bid, tid, nil); plain != brNoChanges {
		t.Fatalf("plain = %q", plain)
	}
}

// See ADR-0026, ADR-0028.
func TestScrollChurnsBoxesButNeverReadsAsChange(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-snapshot-diff.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-snapshot-diff.html")

	h.PageSnapshot(bid, tid)
	h.Eval(bid, tid, "window.scrollBy(0, 300)")

	if boxed := brDiff(h, bid, tid, map[string]any{"boxes": true}); boxed != brNoChanges {
		t.Fatalf("boxed = %q", boxed)
	}
	if plain := brDiff(h, bid, tid, nil); plain != brNoChanges {
		t.Fatalf("plain = %q", plain)
	}
}

// See ADR-0025, ADR-0026.
func TestPageFindNeverTouchesTheBaseline(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-snapshot-diff.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-snapshot-diff.html")

	full := h.PageSnapshot(bid, tid)
	ref := brPluckRef(t, full, "Add item", `\[ref=(e\d+)\]`)
	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})

	if found := brFind(t, h, bid, tid, map[string]any{"regex": "gamma action"}); !strings.Contains(found, "gamma action") {
		t.Fatalf("page_find = %s", found)
	}

	diff := brDiff(h, bid, tid, nil)
	if diff == brNoChanges || !strings.Contains(diff, "gamma action") {
		t.Fatalf("diff = %s", diff)
	}
}

// See ADR-0026.
func TestRenameIsAMinusPlusPair(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-snapshot-diff.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-snapshot-diff.html")

	full := h.PageSnapshot(bid, tid)
	ref := brPluckRef(t, full, "Rename heading", `\[ref=(e\d+)\]`)
	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})

	diff := brDiff(h, bid, tid, nil)
	minus, plus := brLinesWith(diff, "Diff target"), brLinesWith(diff, "Renamed heading")
	if len(minus) == 0 || !brAllPrefixed(minus, "- ") || len(plus) == 0 || !brAllPrefixed(plus, "+ ") {
		t.Fatalf("diff = %s", diff)
	}
}
