package e2e

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

func brSitePathname(t *testing.T, base, name string) string {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	return u.Path + "/" + name
}

func brPluckLabelRef(t *testing.T, snapshot, label string) string {
	t.Helper()
	return brPluckRef(t, snapshot, label, `\[ref=(\w+)\]`)
}

func brClickExpectDialog(h *Harness, bid string, tid int, ref string) any {
	h.T.Helper()
	return brCallWithinOK(h, 10*time.Second, "page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})
}

// See ADR-0022.
func TestTriggerRuleThreeTools(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/dialogs.html")

	ref := brPluckLabelRef(t, h.PageSnapshot(bid, tid), "Confirm me")
	r := brClickExpectDialog(h, bid, tid, ref)
	brExpectDialog(h, r, "confirm", "confirm-message", "", tid)
	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "dismiss"})

	raw, err := brCallWithin(h, 10*time.Second, "eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "(window.alert('alert-from-eval'), 42)"})
	if err != nil {
		t.Fatal(err)
	}
	if raw.IsError {
		t.Fatalf("eval errored: %s", texts(raw))
	}
	brExpectDialog(h, brUnwrap(raw), "alert", "alert-from-eval", "", tid)
	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept"})

	raw, err = brCallWithin(h, 10*time.Second, "wait_for", map[string]any{"browser_id": bid, "tab_id": tid, "expression": "(window.confirm('wait-for-message'), false)", "timeout": 3})
	if err != nil {
		t.Fatal(err)
	}
	if raw.IsError {
		t.Fatalf("wait_for errored: %s", texts(raw))
	}
	d := asMap(brUnwrap(raw))
	if asStr(asMap(d["dialog"])["message"]) != "wait-for-message" {
		t.Fatalf("wait_for = %v", d)
	}
	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "dismiss"})
}

// See ADR-0022.
func TestBlockingRejectsSameTabTools(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/dialogs.html")
	ref := brPluckLabelRef(t, h.PageSnapshot(bid, tid), "Confirm me")
	brClickExpectDialog(h, bid, tid, ref)

	expected := "Tab " + strconv.Itoa(tid) + " has an open confirm dialog ('confirm-message') — handle it with dialog_handle, then retry this call."
	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "1 + 1"}); got != expected {
		t.Fatalf("err = %q", got)
	}
	if got := h.CallErr("page_snapshot", map[string]any{"browser_id": bid, "tab_id": tid}); got != expected {
		t.Fatalf("err = %q", got)
	}

	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept"})
	if got := h.Eval(bid, tid, "1 + 1"); got != "2" {
		t.Fatalf("eval = %q", got)
	}
	if snap := h.PageSnapshot(bid, tid); !strings.Contains(snap, "Confirm me") {
		t.Fatalf("snapshot = %s", snap)
	}
	h.WaitFor(bid, tid, "window.__confirmResult === true", 5)
}

// See ADR-0022.
func TestDialogHandleSemantics(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/dialogs.html")
	h.Eval(bid, tid, "window.name = ''")

	ref := brPluckLabelRef(t, h.PageSnapshot(bid, tid), "Confirm me")
	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})
	r := h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept"})
	if !brEqual(r, map[string]any{"handled": true, "action": "accept", "tab_id": float64(tid)}) {
		t.Fatalf("dialog_handle = %v", r)
	}
	h.WaitFor(bid, tid, "window.__confirmResult === true", 5)

	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})
	r = h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "dismiss"})
	if !brEqual(r, map[string]any{"handled": true, "action": "dismiss", "tab_id": float64(tid)}) {
		t.Fatalf("dialog_handle = %v", r)
	}
	h.WaitFor(bid, tid, "window.__confirmResult === false", 5)

	ref = brPluckLabelRef(t, h.PageSnapshot(bid, tid), "Prompt me")
	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})
	r = h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept", "prompt_text": "typed-answer"})
	if !brEqual(r, map[string]any{"handled": true, "action": "accept", "tab_id": float64(tid)}) {
		t.Fatalf("dialog_handle = %v", r)
	}
	h.WaitFor(bid, tid, "window.__promptResult === 'typed-answer'", 5)

	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})
	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept"})
	h.WaitFor(bid, tid, "window.__promptResult === 'prefilled'", 5)

	h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})
	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "dismiss"})
	h.WaitFor(bid, tid, "window.__promptResult === null", 5)

	if got := h.CallErr("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept"}); got != "Tab "+strconv.Itoa(tid)+" in browser "+bid+" has no open dialog." {
		t.Fatalf("err = %q", got)
	}
}

// See ADR-0022.
func TestUserCloseClearsAndUnblocks(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/dialogs.html")
	cdp, err := h.state.Browsers.TabCDPSession(bid, tid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cdp.Send("Page.enable", nil); err != nil {
		t.Fatal(err)
	}

	ref := brPluckLabelRef(t, h.PageSnapshot(bid, tid), "Confirm me")
	brClickExpectDialog(h, bid, tid, ref)

	if got := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "1 + 1"}); !strings.HasPrefix(got, "Tab "+strconv.Itoa(tid)+" has an open confirm dialog") {
		t.Fatalf("err = %q", got)
	}

	if _, err := cdp.Send("Page.handleJavaScriptDialog", map[string]any{"accept": true}); err != nil {
		t.Fatal(err)
	}

	got := h.CallErr("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept"})
	if got != "Dialog on tab "+strconv.Itoa(tid)+" was already closed (handled by the user or closed in the browser)." && got != "Tab "+strconv.Itoa(tid)+" in browser "+bid+" has no open dialog." {
		t.Fatalf("err = %q", got)
	}

	for attempt := 0; ; attempt++ {
		raw, err := h.CallRaw("eval", map[string]any{"browser_id": bid, "tab_id": tid, "js": "1 + 1"})
		if err != nil {
			t.Fatal(err)
		}
		if !raw.IsError {
			if brText(raw, 0) != "2" {
				t.Fatalf("eval = %q", brText(raw, 0))
			}
			break
		}
		if !strings.Contains(brText(raw, 0), "has an open confirm dialog") {
			t.Fatalf("eval rejected for another reason: %s", brText(raw, 0))
		}
		if attempt >= 199 {
			t.Fatalf("eval still rejected after the user closed the dialog: %s", brText(raw, 0))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if snap := h.PageSnapshot(bid, tid); !strings.Contains(snap, "Confirm me") {
		t.Fatalf("snapshot = %s", snap)
	}
	h.WaitFor(bid, tid, "window.__confirmResult === true", 5)
}

// See ADR-0022.
func TestTabsCloseReportsDialog(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/dialogs.html")
	tidB := asInt(asMap(h.Call("tabs_open", map[string]any{"browser_id": bid, "url": fx.Base() + "/index.html"}))["tab_id"])

	ref := brPluckLabelRef(t, h.PageSnapshot(bid, tid), "Prompt me")
	brClickExpectDialog(h, bid, tid, ref)

	r := asMap(h.Call("tabs_close", map[string]any{"browser_id": bid, "tab_id": tidB}))
	if _, has := r["closed_dialog"]; has || r["status"] != "closed" {
		t.Fatalf("tabs_close = %v", r)
	}

	r = asMap(h.Call("tabs_close", map[string]any{"browser_id": bid, "tab_id": tid}))
	if !brEqual(r["closed_dialog"], map[string]any{"type": "prompt", "message": "prompt-message"}) {
		t.Fatalf("tabs_close = %v", r)
	}
}

// See ADR-0022.
func TestBeforeunloadDialogOnNavigate(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/dialogs.html")

	arm := func() {
		t.Helper()
		ref := brPluckLabelRef(t, h.PageSnapshot(bid, tid), "Arm beforeunload")
		h.Call("page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})
		h.WaitFor(bid, tid, "window.__armed === true", 5)
	}
	navigate := func() map[string]any {
		t.Helper()
		url := fx.Base() + "/index.html"
		raw, err := brCallWithin(h, 10*time.Second, "navigate", map[string]any{"browser_id": bid, "tab_id": tid, "url": url})
		if err != nil {
			t.Fatal(err)
		}
		if raw.IsError {
			t.Fatalf("navigate errored: %s", texts(raw))
		}
		return asMap(brUnwrap(raw))
	}

	arm()
	r := navigate()
	brExpectDialog(h, r, "beforeunload", "", "", tid)

	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "accept"})
	h.WaitFor(bid, tid, "location.pathname === '"+brSitePathname(t, fx.Base(), "index.html")+"'", 5)

	h.Navigate(bid, tid, fx.Base()+"/dialogs.html")
	arm()
	r = navigate()
	if asStr(asMap(r["dialog"])["type"]) != "beforeunload" {
		t.Fatalf("navigate = %v", r)
	}
	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid, "action": "dismiss"})
	h.WaitFor(bid, tid, "location.pathname === '"+brSitePathname(t, fx.Base(), "dialogs.html")+"'", 5)
}

// See ADR-0022.
func TestTabsOpenOnloadDialogReturnsDetails(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html", "dialogs.html", "onload-dialog.html"}, "")
	bid, tid := h.OpenBrowser(fx.Base() + "/index.html")

	r := brCallWithinOK(h, 10*time.Second, "tabs_open", map[string]any{"browser_id": bid, "url": fx.Base() + "/onload-dialog.html"})
	brExpectDialog(h, r, "alert", "onload-alert", "", tid+1)
	h.Call("dialog_handle", map[string]any{"browser_id": bid, "tab_id": tid + 1, "action": "accept"})
	h.WaitFor(bid, tid+1, "location.pathname === '"+brSitePathname(t, fx.Base(), "onload-dialog.html")+"'", 5)
}
