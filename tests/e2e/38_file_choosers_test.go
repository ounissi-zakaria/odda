package e2e

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fileChooserPageHTML = `<!doctype html>
<html>
<body style="margin:0">
  <input id="hidden-multi" type="file" accept="image/*" multiple style="display:none">
  <button id="btn-multi" type="button" onclick="document.getElementById('hidden-multi').click()">Upload photos</button>

  <input id="single-plain" type="file">

  <input id="single-txt" type="file" accept=".txt" style="display:none">
  <button id="btn-coord" type="button" style="position:fixed;left:40px;top:120px;width:120px;height:40px"
          onclick="document.getElementById('single-txt').click()">Coord upload</button>

  <button id="btn-confirm" type="button"
          onclick="if (window.confirm('Pick file?')) document.getElementById('single-txt').click()">Confirm upload</button>

  <div id="log"></div>
  <script>
    window.__events = [];
    for (const id of ['hidden-multi', 'single-plain', 'single-txt']) {
      const el = document.getElementById(id);
      el.addEventListener('change', () => {
        window.__events.push({ type: 'change', id, files: Array.from(el.files).map(f => f.name) });
      });
      el.addEventListener('cancel', () => {
        window.__events.push({ type: 'cancel', id });
      });
    }
  </script>
</body>
</html>`

// See ADR-0064.
func TestFileChooserHiddenInputButtonAndUpload(t *testing.T) {
	t.Parallel()
	h := Start(t)
	bid, tid := h.OpenBrowser("data:text/html," + url.PathEscape(fileChooserPageHTML))

	snap := h.PageSnapshot(bid, tid)
	btnRef := brPluckLabelRef(t, snap, "Upload photos")
	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": btnRef}))
	fc := asMap(r["file_chooser"])
	if r["status"] != "clicked" || r["ref"] != btnRef || fc["multiple"] != true || fc["accept"] != "image/*" {
		t.Fatalf("page_click on hidden-input trigger = %v", r)
	}

	if got := h.Eval(bid, tid, "1 + 1"); got != "2" {
		t.Fatalf("pending file chooser must be non-blocking: eval = %q", got)
	}

	dir := t.TempDir()
	f1 := filepath.Join(dir, "one.png")
	f2 := filepath.Join(dir, "two.png")
	if err := os.WriteFile(f1, []byte("png1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("png2"), 0o644); err != nil {
		t.Fatal(err)
	}

	ur := asMap(h.Call("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{f1, f2}}))
	if ur["status"] != "uploaded" {
		t.Fatalf("page_upload = %v", ur)
	}
	if _, hasRef := ur["ref"]; hasRef {
		t.Fatalf("pending chooser upload must omit ref: %v", ur)
	}
	evJSON := h.Eval(bid, tid, "JSON.stringify(window.__events)")
	if !strings.Contains(evJSON, `"hidden-multi"`) || !strings.Contains(evJSON, `"one.png"`) || !strings.Contains(evJSON, `"two.png"`) {
		t.Fatalf("events = %s", evJSON)
	}

	if got := h.CallErr("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{f1}}); !strings.Contains(got, "has no pending file chooser") {
		t.Fatalf("second upload err = %q", got)
	}

	plainRef := brPluckLabelRef(t, snap, "Choose File")
	r = asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": plainRef}))
	fc = asMap(r["file_chooser"])
	if r["status"] != "clicked" || fc["multiple"] != false {
		t.Fatalf("direct file input click = %v", r)
	}
	if _, hasAccept := fc["accept"]; hasAccept {
		t.Fatalf("empty accept must be omitted: %v", fc)
	}
}

// See ADR-0064.
func TestFileChooserCoordClickEvalDialogAndCancel(t *testing.T) {
	t.Parallel()
	h := Start(t)
	bid, tid := h.OpenBrowser("data:text/html," + url.PathEscape(fileChooserPageHTML))

	dir := t.TempDir()
	txt := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(txt, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "x": 80, "y": 140}))
	fc := asMap(r["file_chooser"])
	if r["status"] != "clicked" || fc["multiple"] != false || fc["accept"] != ".txt" {
		t.Fatalf("coord click = %v", r)
	}
	cr := asMap(h.Call("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{}}))
	if cr["status"] != "cancelled" {
		t.Fatalf("cancel = %v", cr)
	}
	evJSON := h.Eval(bid, tid, "JSON.stringify(window.__events)")
	if !strings.Contains(evJSON, `{"type":"cancel","id":"single-txt"}`) || strings.Contains(evJSON, `"change"`) {
		t.Fatalf("cancel events = %s", evJSON)
	}

	ev := asMap(h.Call("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "document.getElementById('single-txt').click(); 'ok'"}))
	fc = asMap(ev["file_chooser"])
	if ev["result"] != "ok" || fc["multiple"] != false || fc["accept"] != ".txt" {
		t.Fatalf("eval triggering file chooser = %v", ev)
	}
	h.Call("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{txt}})
	evJSON = h.Eval(bid, tid, "JSON.stringify(window.__events)")
	if !strings.Contains(evJSON, `"note.txt"`) {
		t.Fatalf("eval upload events = %s", evJSON)
	}

	snap := h.PageSnapshot(bid, tid)
	confirmRef := brPluckLabelRef(t, snap, "Confirm upload")
	brClickExpectDialog(h, bid, tid, confirmRef)
	dr := asMap(h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept"}))
	fc = asMap(dr["file_chooser"])
	if dr["handled"] != true || fc["multiple"] != false || fc["accept"] != ".txt" {
		t.Fatalf("dialog_handle triggering file chooser = %v", dr)
	}
	h.Call("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{txt}})
}

// See ADR-0064.
func TestFileChooserReplacementRetryDetachedAndNavigation(t *testing.T) {
	t.Parallel()
	h := Start(t)
	bid, tid := h.OpenBrowser("data:text/html," + url.PathEscape(fileChooserPageHTML))

	dir := t.TempDir()
	f1 := filepath.Join(dir, "a.txt")
	f2 := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(f1, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}

	snap := h.PageSnapshot(bid, tid)
	multiRef := brPluckLabelRef(t, snap, "Upload photos")
	coordRef := brPluckLabelRef(t, snap, "Coord upload")

	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": multiRef})
	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": coordRef})

	if got := h.CallErr("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{f1, f2}}); !strings.Contains(strings.ToLower(got), "multiple") {
		t.Fatalf("non-multiple error = %q", got)
	}
	if got := h.CallErr("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{filepath.Join(dir, "missing.txt")}}); !strings.Contains(got, "ENOENT") {
		t.Fatalf("missing file error = %q", got)
	}
	h.Call("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{f1}})

	evJSON := h.Eval(bid, tid, "JSON.stringify(window.__events)")
	if strings.Contains(evJSON, `"cancel"`) || strings.Contains(evJSON, `"hidden-multi"`) || !strings.Contains(evJSON, `"single-txt"`) {
		t.Fatalf("replacement + retry events = %s", evJSON)
	}

	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": coordRef})
	h.Call("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "document.getElementById('single-txt').remove()"})
	if got := h.CallErr("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{f1}}); !strings.Contains(got, "no longer in the DOM") {
		t.Fatalf("detached input error = %q", got)
	}
	if got := h.CallErr("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{f1}}); !strings.Contains(got, "has no pending file chooser") {
		t.Fatalf("post-detached error = %q", got)
	}

	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": multiRef})
	h.Call("navigate", map[string]any{"browser_id": bid, "tab_id": tid, "url": "data:text/html,<h1>done</h1>"})
	if got := h.CallErr("page_upload", map[string]any{"browser_id": bid, "tab_id": tid, "files": []string{f1}}); !strings.Contains(got, "has no pending file chooser") {
		t.Fatalf("post-navigation error = %q", got)
	}

	opened := asMap(h.Call("tabs_open", map[string]any{"browser_id": bid, "url": "data:text/html," + url.PathEscape(fileChooserPageHTML)}))
	tid2 := int(asFloat(opened["tab_id"]))
	snap2 := h.PageSnapshot(bid, tid2)
	if got := h.Call("eval", map[string]any{"browser_id": bid, "tab_id": tid2, "js": "1 + 1", "timeout": 0.18}); asFloat(got) != 2 {
		t.Fatalf("short-timeout eval must not fail during settle wait: %v", got)
	}
	btn2 := brPluckLabelRef(t, snap2, "Coord upload")
	r2 := asMap(h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid2, "ref": btn2}))
	if asMap(r2["file_chooser"])["accept"] != ".txt" {
		t.Fatalf("tabs_open file chooser = %v", r2)
	}
	h.Call("page_upload", map[string]any{"browser_id": bid, "tab_id": tid2, "files": []string{f1}})
}
