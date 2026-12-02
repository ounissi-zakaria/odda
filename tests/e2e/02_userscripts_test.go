package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

const brHelperSource = "if (!window.__usHelperRan__) window.__usHelperRan__ = 0;\nwindow.__usHelperRan__ += 1;\n"

func TestUserscriptInstallSourceAndFileModes(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	r := asMap(h.Call("userscript_install", map[string]any{"browser_id": bid, "name": "helper", "source": brHelperSource}))
	if r["name"] != "helper" || !(asFloat(r["size"]) > 0) {
		t.Fatalf("userscript_install = %v", r)
	}
	usFile := filepath.Join(t.TempDir(), "us_file.js")
	if err := os.WriteFile(usFile, []byte("window.__usFromFile__ = 'file-ran';"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = asMap(h.Call("userscript_install", map[string]any{"browser_id": bid, "name": "fromfile", "file": usFile}))
	if r["name"] != "fromfile" || !(asFloat(r["size"]) > 0) {
		t.Fatalf("userscript_install = %v", r)
	}
	h.Navigate(bid, tid, fx.Base()+"/")
	if v := h.WaitFor(bid, tid, "window.__usFromFile__", 5); v != "file-ran" {
		t.Fatalf("wait_for = %q", v)
	}
	names := map[string]bool{}
	for _, s := range brRows(t, h.Call("userscript_list", map[string]any{"browser_id": bid})) {
		names[asStr(s["name"])] = true
	}
	if !names["helper"] || !names["fromfile"] {
		t.Fatalf("userscript_list = %v", names)
	}
}

func TestUserscriptInstallValidationErrors(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, _ := h.OpenBrowser(fx.Base() + "/")
	usFile := filepath.Join(t.TempDir(), "us_file.js")
	if err := os.WriteFile(usFile, []byte("window.__x__ = 1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := h.CallErr("userscript_install", map[string]any{"browser_id": bid, "name": "both", "file": usFile, "source": "1"}); got != "Provide either file or source, not both" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("userscript_install", map[string]any{"browser_id": bid, "name": "neither"}); got != "Provide file <path> or source <js>" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("userscript_install", map[string]any{"browser_id": bid, "name": "missing", "file": filepath.Join(t.TempDir(), "no-such.js")}); !regexp.MustCompile(`^File not found:`).MatchString(got) {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("userscript_install", map[string]any{"browser_id": bid, "name": "empty", "source": "   "}); got != "source is empty" {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("userscript_install", map[string]any{"browser_id": "zzzzz", "name": "x", "source": "1"}); got != "Browser zzzzz not found." {
		t.Fatalf("err = %q", got)
	}
	if r := h.Call("userscript_list", map[string]any{"browser_id": "zzzzz"}); len(asList(r)) != 0 {
		t.Fatalf("userscript_list = %v", r)
	}
}

func TestUserscriptRunsOnEveryNavigation(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	h.Call("userscript_install", map[string]any{"browser_id": bid, "name": "helper", "source": brHelperSource})
	for range 2 {
		h.Navigate(bid, tid, fx.Base()+"/")
		if v := h.Eval(bid, tid, "String(window.__usHelperRan__)"); v != "1" {
			t.Fatalf("helper ran %s times", v)
		}
	}
}

func TestUserscriptRemoveStopsInjection(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	usFile := filepath.Join(t.TempDir(), "us_file.js")
	if err := os.WriteFile(usFile, []byte("window.__usFromFile__ = 'file-ran';"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.Call("userscript_install", map[string]any{"browser_id": bid, "name": "fromfile", "file": usFile})
	r := asMap(h.Call("userscript_remove", map[string]any{"browser_id": bid, "name": "fromfile"}))
	if r["name"] != "fromfile" || r["removed"] != true {
		t.Fatalf("userscript_remove = %v", r)
	}
	if id, ok := r["extension_id"].(string); !ok || id == "" {
		t.Fatalf("extension_id = %v", r["extension_id"])
	}
	h.Navigate(bid, tid, fx.Base()+"/")
	if v := h.Eval(bid, tid, "typeof window.__usFromFile__"); v != "undefined" {
		t.Fatalf("removed userscript still runs: %q", v)
	}
	if got := h.CallErr("userscript_remove", map[string]any{"browser_id": bid, "name": "no-such"}); got != "Userscript 'no-such' not found" {
		t.Fatalf("err = %q", got)
	}
}
