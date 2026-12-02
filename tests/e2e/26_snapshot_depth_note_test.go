package e2e

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/browser"
	"github.com/ounissi-zakaria/odda/internal/testfix"
)

const brCappedTree = `- main [ref=e2]:
  - heading "Docs" [level=1] [ref=e3]
  - navigation [ref=e4]:
    - link "Home" [ref=e5] [cursor=pointer]:
      - /url: "#"
    - link "About" [ref=e6] [cursor=pointer]:
      - /url: "#"
  - generic [ref=e7]:
    - heading "Topics" [level=2] [ref=e8]
    - list [ref=e9]`

const brFullTree = `- main [ref=e2]:
  - heading "Docs" [level=1] [ref=e3]
  - navigation [ref=e4]:
    - link "Home" [ref=e5] [cursor=pointer]:
      - /url: "#"
    - link "About" [ref=e6] [cursor=pointer]:
      - /url: "#"
  - generic [ref=e7]:
    - heading "Topics" [level=2] [ref=e8]
    - list [ref=e9]:
      - listitem [ref=e10]:
        - button "Alpha" [ref=e11]
      - listitem [ref=e12]:
        - button "Beta" [ref=e13]`

// See ADR-0026.
func TestMaxContentDepthIgnoresPropLines(t *testing.T) {
	t.Parallel()
	if browser.MaxContentDepth(strings.Split(brCappedTree, "\n")) != 2 {
		t.Fatalf("capped depth = %d", browser.MaxContentDepth(strings.Split(brCappedTree, "\n")))
	}
	if browser.MaxContentDepth(strings.Split(brFullTree, "\n")) != 4 {
		t.Fatalf("full depth = %d", browser.MaxContentDepth(strings.Split(brFullTree, "\n")))
	}
	if browser.MaxContentDepth(strings.Split("- main [ref=e2]:\n  - /url: #", "\n")) != 0 {
		t.Fatal("property lines must not count as depth")
	}
}

// See ADR-0026.
func TestCappedTreeGetsBoundaryTagAndNote(t *testing.T) {
	t.Parallel()
	out := browser.AnnotateCappedSnapshot(brCappedTree, brFullTree, 2)
	lines := strings.Split(out, "\n")
	cappedLines := strings.Split(brCappedTree, "\n")
	if len(lines) != len(cappedLines)+2 {
		t.Fatalf("lines = %d", len(lines))
	}
	for i, l := range cappedLines {
		want := strings.Replace(l, "- list [ref=e9]", "- list [ref=e9] [deeper=2]", 1)
		if lines[i] != want {
			t.Fatalf("line %d = %q, want %q", i, lines[i], want)
		}
	}
	if lines[len(lines)-2] != "" {
		t.Fatalf("penultimate line = %q", lines[len(lines)-2])
	}
	if want := "[snapshot capped at depth 2 — tree is 4 levels deep, 4 lines hidden; raise depth to see everything, or page_find to search without the full tree]"; lines[len(lines)-1] != want {
		t.Fatalf("note = %q", lines[len(lines)-1])
	}
}

// See ADR-0026.
func TestBoundaryWithPropsKeepsColon(t *testing.T) {
	t.Parallel()
	capped := "- main [ref=e2]:\n" +
		"  - link \"Docs\" [ref=e5] [cursor=pointer]:\n" +
		"    - /url: \"/docs\""
	full := "- main [ref=e2]:\n" +
		"  - link \"Docs\" [ref=e5] [cursor=pointer]:\n" +
		"    - /url: \"/docs\"\n" +
		"    - text: \"Docs\"\n" +
		"    - text: \" updated\""
	out := browser.AnnotateCappedSnapshot(capped, full, 1)
	if !strings.Contains(out, "  - link \"Docs\" [ref=e5] [cursor=pointer] [deeper=1]:") {
		t.Fatalf("out = %q", out)
	}
	if !regexp.MustCompile(`tree is 2 levels deep, 2 lines hidden`).MatchString(out) {
		t.Fatalf("out = %q", out)
	}
}

// See ADR-0026.
func TestFalseAlarmAllLeavesStaysClean(t *testing.T) {
	t.Parallel()
	if out := browser.AnnotateCappedSnapshot(brCappedTree, brCappedTree, 2); out != brCappedTree {
		t.Fatalf("out = %q", out)
	}
}

// See ADR-0026.
func TestDriftDegradesToSilence(t *testing.T) {
	t.Parallel()
	drifted := strings.Replace(brFullTree, "- list [ref=e9]:", "- list [ref=e99]:", 1)
	if out := browser.AnnotateCappedSnapshot(brCappedTree, drifted, 2); out != brCappedTree {
		t.Fatalf("out = %q", out)
	}
}

// See ADR-0026, ADR-0028.
func TestBoxTagsAlignAcrossRenders(t *testing.T) {
	t.Parallel()
	boxed := []string{}
	for _, l := range strings.Split(brCappedTree, "\n") {
		if l != "" {
			l += " [box=8,21,1264,18]"
		}
		boxed = append(boxed, l)
	}
	out := browser.AnnotateCappedSnapshot(strings.Join(boxed, "\n"), brFullTree, 2)
	if !regexp.MustCompile(`- list \[ref=e9\] \[box=[^\]]*\] \[deeper=2\]`).MatchString(out) {
		t.Fatalf("out = %q", out)
	}
	if !strings.Contains(out, "[snapshot capped at depth 2 —") {
		t.Fatalf("out = %q", out)
	}
}

func brNoteRe(depth int) *regexp.Regexp {
	return regexp.MustCompile(`\[snapshot capped at depth ` + strconv.Itoa(depth) + ` — tree is \d+ levels deep, \d+ lines hidden; raise depth to see everything, or page_find to search without the full tree\]\z`)
}

func brRealDepth(h *Harness, bid string, tid int) int {
	h.T.Helper()
	full := h.PageSnapshot(bid, tid)
	return browser.MaxContentDepth(strings.Split(full, "\n"))
}

// See ADR-0026.
func TestDepthCappedSnapshotAnnouncesCap(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"snapshot-depth.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/snapshot-depth.html")
	real := brRealDepth(h, bid, tid)
	out := h.Call("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid, "depth": real - 2}).(string)
	if !regexp.MustCompile(`- list \[ref=e\d+\] \[deeper=2\]`).MatchString(out) {
		t.Fatalf("out = %s", out)
	}
	if !brNoteRe(real - 2).MatchString(out) {
		t.Fatalf("out = %s", out)
	}
	lines := strings.Split(out, "\n")
	if lines[len(lines)-2] != "" {
		t.Fatalf("penultimate line = %q", lines[len(lines)-2])
	}
}

// See ADR-0026.
func TestDepthFittingTreeStaysClean(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"snapshot-depth.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/snapshot-depth.html")
	real := brRealDepth(h, bid, tid)
	shallow := h.Call("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid, "depth": real + 5}).(string)
	uncapped := h.PageSnapshot(bid, tid)
	for _, out := range []string{shallow, uncapped} {
		if strings.Contains(out, "[deeper=") || strings.Contains(out, "[snapshot capped") {
			t.Fatalf("out = %s", out)
		}
	}
}

// See ADR-0026.
func TestDepthFalseAlarmLeavesAtCapStayClean(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"snapshot-depth.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/snapshot-depth.html")
	real := brRealDepth(h, bid, tid)
	out := h.Call("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid, "depth": real}).(string)
	if strings.Contains(out, "[deeper=") || strings.Contains(out, "[snapshot capped") || !strings.Contains(out, `- button "Alpha" [ref=e`) {
		t.Fatalf("out = %s", out)
	}
}

// See ADR-0026, ADR-0028.
func TestBoxesAndDepthCompose(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"snapshot-depth.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/snapshot-depth.html")
	real := brRealDepth(h, bid, tid)
	out := h.Call("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid, "depth": real - 2, "boxes": true}).(string)
	if !strings.Contains(out, "[box=") || !brNoteRe(real-2).MatchString(out) {
		t.Fatalf("out = %s", out)
	}
}

// See ADR-0026.
func TestBelowCapRefActionableAfterCappedSnapshot(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"snapshot-depth.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/snapshot-depth.html")
	full := h.PageSnapshot(bid, tid)
	alphaRef := brPluckRef(t, full, `button "Alpha"`, `\[ref=(e\d+)\]`)
	capped := h.Call("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid, "depth": 2}).(string)
	if strings.Contains(capped, "Alpha") || !brNoteRe(2).MatchString(capped) {
		t.Fatalf("capped = %s", capped)
	}
	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": alphaRef})
	if out := h.Eval(bid, tid, "document.getElementById('alpha-result').textContent"); out != "clicked" {
		t.Fatalf("alpha-result = %q", out)
	}
}
