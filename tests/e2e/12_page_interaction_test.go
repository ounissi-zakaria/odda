package e2e

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/ounissi-zakaria/odda/internal/testfix"
)

const brInteractionReady = "document.getElementById('inner-frame').contentWindow.__oddaPageIframeLoaded === true"

// See ADR-0026, ADR-0039.
func TestPageSnapshotAndRefClicks(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-interaction.html", "page-interaction-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-interaction.html")
	h.WaitFor(bid, tid, brInteractionReady)

	snap := h.PageSnapshot(bid, tid)
	if !strings.Contains(snap, "[ref=e") || !strings.Contains(snap, "Click me") || !strings.Contains(snap, "Iframe button") {
		t.Fatalf("snapshot = %s", snap)
	}
	if lower := strings.ToLower(snap); !strings.Contains(lower, "textbox") && !strings.Contains(lower, "text") {
		t.Fatalf("snapshot lacks a textbox: %s", snap)
	}
	if !regexp.MustCompile(`\[ref=f\d+e\d+\]`).MatchString(snap) {
		t.Fatalf("snapshot lacks iframe refs: %s", snap)
	}

	ref := brPluckRef(t, snap, "Click me", `\[ref=(e\d+)\]`)
	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref}))
	if r["status"] != "clicked" || r["ref"] != ref {
		t.Fatalf("page_click = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('click-result').textContent"); out != "clicked" {
		t.Fatalf("click-result = %q", out)
	}

	iref := brPluckRef(t, snap, "Iframe button", `\[ref=(f\d+e\d+)\]`)
	r = asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": iref}))
	if r["status"] != "clicked" || r["ref"] != iref {
		t.Fatalf("page_click = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('inner-frame').contentWindow.document.getElementById('iframe-result').textContent"); out != "clicked in iframe" {
		t.Fatalf("iframe-result = %q", out)
	}
}

func TestPageCoordinateClickAndHover(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-interaction.html", "page-interaction-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-interaction.html")
	h.WaitFor(bid, tid, brInteractionReady)

	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "x": 100, "y": 330}))
	if r["status"] != "clicked" || asFloat(r["x"]) != 100 || asFloat(r["y"]) != 330 || r["target"] != "div#coord-click-target" {
		t.Fatalf("page_click = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('coord-click-result').textContent"); out != "coord clicked @ 100,330" {
		t.Fatalf("coord-click-result = %q", out)
	}

	r = asMap(h.Call("page_hover", map[string]any{"browser_id": bid, "tab_id": tid, "x": 250, "y": 330}))
	if r["status"] != "hovered" || asFloat(r["x"]) != 250 || asFloat(r["y"]) != 330 || r["target"] != "div#coord-hover-target" {
		t.Fatalf("page_hover = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('coord-hover-result').textContent"); out != "coord hovered @ 250,330" {
		t.Fatalf("coord-hover-result = %q", out)
	}

	xy := h.Eval(bid, tid, "(()=>{const r=document.getElementById('inner-frame').getBoundingClientRect();const b=document.getElementById('inner-frame').contentWindow.document.getElementById('iframe-coord-btn').getBoundingClientRect();return JSON.stringify([r.left+b.left+b.width/2, r.top+b.top+b.height/2])})()")
	coords := asList(brJSON(t, xy))
	r = asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "x": coords[0], "y": coords[1]}))
	if r["status"] != "clicked" {
		t.Fatalf("page_click = %v", r)
	}
	out := h.Eval(bid, tid, "document.getElementById('inner-frame').contentWindow.document.getElementById('iframe-result').textContent")
	if !regexp.MustCompile(`^coord in iframe @ 5\d*,11\d*$`).MatchString(out) {
		t.Fatalf("iframe coord result = %q", out)
	}

	r = asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "x": 700, "y": 10}))
	if r["status"] != "clicked" {
		t.Fatalf("page_click = %v", r)
	}
	out = h.Eval(bid, tid, "JSON.stringify([document.getElementById('coord-click-result').textContent, document.getElementById('coord-hover-result').textContent])")
	if !brEqual(brJSON(t, out), []any{"coord clicked @ 100,330", "coord hovered @ 250,330"}) {
		t.Fatalf("blank-area click changed results: %s", out)
	}
}

func TestPageCoordinateActionsReportTheElementTheyHit(t *testing.T) {
	t.Parallel()
	h := Start(t)
	page := `<!doctype html><body style="margin:0"><div id="box" class="a b" style="height:120px"></div><script>document.body.addEventListener('click', () => { window.hits = (window.hits || 0) + 1; })</script>`
	bid, tid := h.OpenBrowser("data:text/html," + url.PathEscape(page))
	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "x": 60, "y": 60}))
	if r["target"] != "div#box.a.b" {
		t.Fatalf("page_click = %v", r)
	}
	h.WaitFor(bid, tid, "window.hits === 1")
	r = asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "x": 60, "y": 600}))
	if r["target"] != "html" {
		t.Fatalf("click below the content = %v", r)
	}
	if out := h.Eval(bid, tid, "String(window.hits)"); out != "1" {
		t.Fatalf("a click on <html> reached body's listener: hits = %q", out)
	}
	r = asMap(h.Call("page_hover", map[string]any{"browser_id": bid, "tab_id": tid, "x": 60, "y": 60}))
	if r["target"] != "div#box.a.b" {
		t.Fatalf("page_hover = %v", r)
	}
}

// See ADR-0039.
func TestPageTargetingArgumentErrors(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-interaction.html", "page-interaction-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-interaction.html")

	if got := h.CallErr("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": "e1", "x": 10, "y": 10}); got != "Provide either x/y or ref, not both" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "x": 10}); got != "Provide both x and y for coordinate mode" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("page_hover", map[string]any{"browser_id": bid, "tab_id": tid}); got != "Provide either ref or x/y coordinates" {
		t.Fatalf("err = %q", got)
	}
}

func TestPageFillHoverUploadAndStaleRef(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"page-interaction.html", "page-interaction-inner.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/page-interaction.html")
	h.WaitFor(bid, tid, brInteractionReady)
	snap := h.PageSnapshot(bid, tid)

	tref := brPluckRef(t, snap, "Type here", `\[ref=(e\d+)\]`)
	r := asMap(h.Call("page_fill", map[string]any{"browser_id": bid, "tab_id": tid, "ref": tref, "value": "hello"}))
	if r["status"] != "filled" || r["ref"] != tref {
		t.Fatalf("page_fill = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('text-result').textContent"); out != "hello" {
		t.Fatalf("text-result = %q", out)
	}
	h.Call("page_fill", map[string]any{"browser_id": bid, "tab_id": tid, "ref": tref, "value": "world"})
	if out := h.Eval(bid, tid, "document.getElementById('text-input').value"); out != "world" {
		t.Fatalf("text-input = %q", out)
	}

	aref := brPluckRef(t, snap, "Paste here", `\[ref=(e\d+)\]`)
	payload := "<b>line1</b>\n<i>line2</i>\n<p>line3</p>"
	payloadFile := filepath.Join(t.TempDir(), "fill-payload.html")
	if err := os.WriteFile(payloadFile, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	r = asMap(h.Call("page_fill", map[string]any{"browser_id": bid, "tab_id": tid, "ref": aref, "file": payloadFile}))
	if r["status"] != "filled" || r["ref"] != aref {
		t.Fatalf("page_fill = %v", r)
	}
	out := h.Eval(bid, tid, "JSON.stringify(document.getElementById('area-input').value)")
	if !brEqual(brJSON(t, out), payload) {
		t.Fatalf("area-input = %s", out)
	}

	if got := h.CallErr("page_fill", map[string]any{"browser_id": bid, "tab_id": tid, "ref": aref, "value": "x", "file": payloadFile}); got != "Provide either value or file, not both" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("page_fill", map[string]any{"browser_id": bid, "tab_id": tid, "ref": aref}); got != "Provide value <string> or file <path>" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("page_fill", map[string]any{"browser_id": bid, "tab_id": tid, "ref": aref, "file": filepath.Join(t.TempDir(), "no-such.html")}); !strings.HasPrefix(got, "File not found:") {
		t.Fatalf("err = %q", got)
	}

	href := brPluckRef(t, snap, "Hover me", `\[ref=(e\d+)\]`)
	r = asMap(h.Call("page_hover", map[string]any{"browser_id": bid, "tab_id": tid, "ref": href}))
	if r["status"] != "hovered" || r["ref"] != href {
		t.Fatalf("page_hover = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('hover-result').textContent"); out != "hovered" {
		t.Fatalf("hover-result = %q", out)
	}

	h.Eval(bid, tid, "document.getElementById('file-input').setAttribute('aria-label', 'Upload files'); 'ok'")
	snap = h.PageSnapshot(bid, tid)
	ufref := brPluckRef(t, snap, "Upload files", `\[ref=(e\d+)\]`)
	up := filepath.Join(t.TempDir(), "upload-test.txt")
	if err := os.WriteFile(up, []byte("test file content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = asMap(h.Call("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ufref, "files": []any{up}}))
	files := asList(r["files"])
	if r["status"] != "uploaded" || r["ref"] != ufref || len(files) != 1 || !strings.Contains(asStr(files[0]), "upload-test.txt") {
		t.Fatalf("page_upload = %v", r)
	}
	if out := h.Eval(bid, tid, "document.getElementById('upload-result').textContent"); !strings.Contains(out, "upload-test.txt") {
		t.Fatalf("upload-result = %q", out)
	}

	h.Navigate(bid, tid, "about:blank")
	if got := h.CallErr("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": href, "timeout": 2}); !strings.Contains(got, "did not resolve or become actionable within") {
		t.Fatalf("err = %q", got)
	}

	if got := h.CallErr("page_click", map[string]any{"browser_id": bid, "tab_id": 9999, "ref": "e1"}); got != "Tab 9999 not found in browser "+bid+"." {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("page_fill", map[string]any{"browser_id": "zzzzz", "tab_id": tid, "ref": "e1", "value": "x"}); got != "Browser zzzzz not found." {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("page_snapshot", map[string]any{"browser_id": bid, "tab_id": 9999}); got != "Tab 9999 not found in browser "+bid+"." {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("page_snapshot", map[string]any{"browser_id": "zzzzz", "tab_id": tid}); got != "Browser zzzzz not found." {
		t.Fatalf("err = %q", got)
	}
}

// See ADR-0028, ADR-0029.
func TestScreenshotAnnotateDrawsRefBoxes(t *testing.T) {
	t.Parallel()
	body := `<button id="go" style="position:absolute;left:100px;top:80px;width:120px;height:40px;">Go</button>` +
		`<input id="q" aria-label="Query" style="position:absolute;left:300px;top:200px;width:200px;height:32px;">`
	h := Start(t)
	fx := testfix.FixtureSite(t, nil, body)
	bid, tid := h.OpenBrowser(fx.Base() + "/")

	plainR, err := h.CallRaw("screenshot", map[string]any{"browser_id": bid, "tab_id": tid})
	if err != nil {
		t.Fatal(err)
	}
	if plainR.IsError || !brEqual(brContentTypes(plainR), []string{"text", "image"}) {
		t.Fatalf("plain screenshot: %v %s", brContentTypes(plainR), texts(plainR))
	}
	plain := brText(plainR, 0)
	if !strings.HasSuffix(plain, ".jpeg") {
		t.Fatalf("path = %q", plain)
	}
	if brMagentaAt(brDecodeJPEG(t, plain), 100, 80) {
		t.Fatalf("plain screenshot must not be annotated: %s", plain)
	}

	r, err := h.CallRaw("screenshot", map[string]any{"browser_id": bid, "tab_id": tid, "annotate": true})
	if err != nil {
		t.Fatal(err)
	}
	if r.IsError || !brEqual(brContentTypes(r), []string{"text", "text", "image"}) {
		t.Fatalf("annotated screenshot: %v %s", brContentTypes(r), texts(r))
	}
	shot, legend := brText(r, 0), brText(r, 1)
	if !strings.HasSuffix(shot, ".jpeg") {
		t.Fatalf("path = %q", shot)
	}
	shotBytes, err := os.ReadFile(shot)
	if err != nil {
		t.Fatal(err)
	}
	if img := r.Content[2].(*mcp.ImageContent); !bytes.Equal(shotBytes, img.Data) {
		t.Fatalf("image block does not match %s", shot)
	}

	snap := h.Call("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid, "boxes": true}).(string)
	boxRe := regexp.MustCompile(`\[ref=((?:f\d+)?e\d+)\] \[box=(-?\d+),(-?\d+),(-?\d+),(-?\d+)\]`)
	snapBoxes := map[string][]int{}
	for _, line := range strings.Split(snap, "\n") {
		if m := boxRe.FindStringSubmatch(line); m != nil {
			box := []int{}
			for _, g := range m[2:] {
				n, _ := strconv.Atoi(g)
				box = append(box, n)
			}
			snapBoxes[m[1]] = box
		}
	}
	buttonRef := brPluckRef(t, snap, "Go", `\[ref=(e\d+)\]`)
	inputRef := brPluckRef(t, snap, "Query", `\[ref=(e\d+)\]`)

	header, rows := brReadCSV(t, legend)
	sortedHeader := append([]string(nil), header...)
	sort.Strings(sortedHeader)
	if !brEqual(sortedHeader, []string{"h", "n", "ref", "w", "x", "y"}) {
		t.Fatalf("legend header = %v", header)
	}
	byRef := map[string]map[string]string{}
	nums := []int{}
	for _, row := range rows {
		byRef[row["ref"]] = row
		n, _ := strconv.Atoi(row["n"])
		nums = append(nums, n)
	}
	if _, ok := byRef[buttonRef]; !ok {
		t.Fatalf("button ref %s missing from legend: %s", buttonRef, legend)
	}
	if _, ok := byRef[inputRef]; !ok {
		t.Fatalf("input ref %s missing from legend: %s", inputRef, legend)
	}
	sort.Ints(nums)
	for i, n := range nums {
		if n != i+1 {
			t.Fatalf("legend numbers = %v", nums)
		}
	}
	for _, ref := range []string{buttonRef, inputRef} {
		row := byRef[ref]
		box := []int{}
		for _, k := range []string{"x", "y", "w", "h"} {
			n, _ := strconv.Atoi(row[k])
			box = append(box, n)
		}
		if !brEqual(box, snapBoxes[ref]) {
			t.Fatalf("legend box %v != snapshot box %v for %s", box, snapBoxes[ref], ref)
		}
	}

	img := brDecodeJPEG(t, shot)
	if !brMagentaAt(img, 100, 80) {
		t.Fatalf("button box stroke missing at (100, 80): %s", shot)
	}
	if !brMagentaAt(img, 300, 200) {
		t.Fatalf("input box stroke missing at (300, 200): %s", shot)
	}
	if !brHasChip(img, 100, 80) {
		t.Fatalf("marker chip missing near (100, 80): %s", shot)
	}
}
