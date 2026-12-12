package browser

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/dynamic"
	"github.com/ounissi-zakaria/odda/internal/errs"
)

func (e *testEnv) mustErr(t *testing.T, want string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q", want)
	}
	if errs.IsAnticipated(err) && err.Error() == want {
		return
	}
	t.Fatalf("error = %q, want %q", err.Error(), want)
}

func openPage(t *testing.T) (*testEnv, string, *fakePage) {
	t.Helper()
	env := newEnv(t, config.Config{MaxBrowsers: 0, VNCBind: "127.0.0.1"}, true)
	bid := env.open(t, "")["browser_id"].(string)
	return env, bid, env.page(bid)
}

func TestTabsListReturnsWhenAPageTitleHangs(t *testing.T) {
	env, bid, page := openPage(t)
	page.mu.Lock()
	page.title, page.titleBlock = "wedged", make(chan struct{})
	page.mu.Unlock()
	if _, err := env.m.OpenTab(bid, nil); err != nil {
		t.Fatal(err)
	}
	inst := env.instance(bid)
	inst.mu.Lock()
	second := inst.tabs[2].(*fakePage)
	inst.mu.Unlock()
	second.mu.Lock()
	second.title = "healthy"
	second.mu.Unlock()
	start := time.Now()
	rows, err := env.m.ListTabs(&bid)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("tabs_list took %s with a wedged page", elapsed)
	}
	tabs := rows[0]["tabs"].([]map[string]any)
	if len(tabs) != 2 || tabs[0]["title"] != "" || tabs[1]["title"] != "healthy" {
		t.Fatalf("tabs %v", tabs)
	}
}

// See ADR-0022.
func TestNavigateTimeoutAndClosedErrors(t *testing.T) {
	env, bid, page := openPage(t)
	page.mu.Lock()
	page.gotoHook = func(url string, timeout time.Duration, waitUntil string) error {
		return &driverError{Name: "TimeoutError", Message: "Page.goto: Navigation timeout of 3000ms exceeded.\nCall log:\n  - navigating to \"http://slow/\", waiting until \"load\""}
	}
	page.mu.Unlock()
	_, err := env.m.Navigate(bid, 1, "http://slow/", 3*time.Second, "load")
	env.mustErr(t, "Failed to navigate: Page.goto: Navigation timeout of 3000ms exceeded.\nCall log:\n  - navigating to \"http://slow/\", waiting until \"load\" (wait-until `load`) For SPAs that don't fire `load`, use the `wait_for` tool with a JS expression after navigate to poll for a condition.", err)
	page.mu.Lock()
	page.gotoHook = func(url string, timeout time.Duration, waitUntil string) error {
		return errors.New("net::ERR_NAME_NOT_RESOLVED at http://x/")
	}
	page.mu.Unlock()
	_, err = env.m.Navigate(bid, 1, "http://x/", 0, "domcontentloaded")
	env.mustErr(t, "Failed to navigate: net::ERR_NAME_NOT_RESOLVED at http://x/", err)
	page.mu.Lock()
	page.gotoHook = func(url string, timeout time.Duration, waitUntil string) error {
		return errors.New("Target page, context or browser has been closed")
	}
	page.mu.Unlock()
	_, err = env.m.Navigate(bid, 1, "http://x/", 0, "load")
	env.mustErr(t, "Tab 1 closed during navigation.", err)
	if _, err := env.m.Eval(bid, 1, "1", 0); err == nil || err.Error() != "Tab 1 not found in browser "+bid+"." {
		t.Fatalf("a target-closed action must drop the tab: %v", err)
	}
}

func TestNavigateAndEvalAndWaitFor(t *testing.T) {
	env, bid, page := openPage(t)
	page.mu.Lock()
	page.title = "Listener Test"
	page.evalHook = func(ctx context.Context, expr string) (any, error) {
		switch expr {
		case "document.title":
			return "Listener Test", nil
		case "({a: 1, b: [1, 2.5, true, null]})":
			return map[string]any{"a": float64(1), "b": []any{float64(1), 2.5, true, nil}}, nil
		case "throw":
			return nil, errors.New("Error: boom\n    at <anonymous>:1:1")
		}
		return nil, nil
	}
	page.mu.Unlock()
	r, err := env.m.Navigate(bid, 1, "http://site/", 7*time.Second, "commit")
	if err != nil || r["status"] != "Navigated to: http://site/" || len(r) != 1 {
		t.Fatalf("navigate = %v %v", r, err)
	}
	if v, err := env.m.Eval(bid, 1, "document.title", 0); err != nil || v != "Listener Test" {
		t.Fatalf("eval = %v %v", v, err)
	}
	_, err = env.m.Eval(bid, 1, "throw", 0)
	env.mustErr(t, "JavaScript error: Error: boom\n    at <anonymous>:1:1", err)
	page.mu.Lock()
	page.waitHook = func(fn string, timeout time.Duration) (any, error) {
		if fn != "async () => { try { const v = await (window.__ready); return v ? v : false; } catch (e) { return false; } }" {
			return nil, fmt.Errorf("unexpected fn %q", fn)
		}
		if timeout != 1500*time.Millisecond {
			return nil, fmt.Errorf("timeout %v", timeout)
		}
		return map[string]any{"ok": true, "n": float64(3)}, nil
	}
	page.mu.Unlock()
	v, err := env.m.WaitFor(bid, 1, "window.__ready", 1500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := v.(map[string]any); !ok || m["n"] != 3 || m["ok"] != true {
		t.Fatalf("wait_for value = %#v", v)
	}
	page.mu.Lock()
	page.waitHook = func(fn string, timeout time.Duration) (any, error) {
		return nil, errors.New("Timeout 2000ms exceeded.")
	}
	page.mu.Unlock()
	_, err = env.m.WaitFor(bid, 1, "window.__never__", 2*time.Second)
	env.mustErr(t, "Timeout after 2s waiting for expression to become truthy", err)
	page.mu.Lock()
	page.waitHook = func(fn string, timeout time.Duration) (any, error) {
		return nil, &driverError{Name: "TimeoutError", Message: "waiting for function"}
	}
	page.mu.Unlock()
	_, err = env.m.WaitFor(bid, 1, "window.__never__", time.Second)
	env.mustErr(t, "Timeout after 1s waiting for expression to become truthy", err)
}

// See ADR-0022.
func TestDialogTriggerRuleAndRejection(t *testing.T) {
	env, bid, page := openPage(t)
	page.mu.Lock()
	page.dialogOnGoto = &fakeDialogSpec{typ: "confirm", message: "confirm-message", defaultValue: ""}
	page.mu.Unlock()
	r, err := env.m.Navigate(bid, 1, "http://site/", 0, "load")
	if err != nil {
		t.Fatal(err)
	}
	dialog, ok := r["dialog"].(map[string]any)
	if !ok || len(r) != 1 || dialog["type"] != "confirm" || dialog["message"] != "confirm-message" || dialog["default_value"] != "" || dialog["tab_id"] != 1 {
		t.Fatalf("navigate result = %v", r)
	}
	expected := "Tab 1 has an open confirm dialog ('confirm-message') — handle it with dialog_handle, then retry this call."
	_, err = env.m.Eval(bid, 1, "1 + 1", 0)
	env.mustErr(t, expected, err)
	_, err = env.m.PageSnapshot(bid, 1, nil, false, false)
	env.mustErr(t, expected, err)
	_, err = env.m.PageFind(bid, 1, "x", false)
	env.mustErr(t, expected, err)
	_, _, err = env.m.Screenshot(bid, 1, nil, false)
	env.mustErr(t, expected, err)
	_, err = env.m.PageClick(bid, 1, "e1", time.Second)
	env.mustErr(t, expected, err)
	if got := env.instance(bid).openDialogs(); len(got) != 1 || got[0]["type"] != "confirm" || got[0]["tab_id"] != 1 || got[0]["message"] != "confirm-message" || got[0]["default_value"] != "" {
		t.Fatalf("open dialogs = %v", got)
	}
	r, err = env.m.HandleDialog(bid, 1, "accept", nil)
	if err != nil || r["handled"] != true || r["action"] != "accept" || r["tab_id"] != 1 || len(r) != 3 {
		t.Fatalf("dialog_handle = %v %v", r, err)
	}
	if accepted := page.acceptedList(); !containsString(accepted, "confirm-1:") {
		t.Fatalf("accepted = %v", accepted)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		page.mu.Lock()
		done := page.actions[len(page.actions)-1] == "eval 1 + 1"
		page.mu.Unlock()
		if done {
			break
		}
		_, err = env.m.Eval(bid, 1, "1 + 1", 0)
		if err != nil {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if v, err := env.m.Eval(bid, 1, "1 + 1", 0); err != nil || v != 2 {
		t.Fatalf("eval after handling = %v %v", v, err)
	}
	_, err = env.m.HandleDialog(bid, 1, "accept", nil)
	env.mustErr(t, fmt.Sprintf("Tab 1 in browser %s has no open dialog.", bid), err)
}

// See ADR-0022.
func TestDialogHandleSemantics(t *testing.T) {
	env, bid, page := openPage(t)
	open := func(spec fakeDialogSpec) {
		page.mu.Lock()
		page.dialogOnEval = &spec
		page.mu.Unlock()
		r, err := env.m.Eval(bid, 1, "(window.alert('x'), 42)", 0)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := r.(map[string]any)
		if d == nil || d["dialog"] == nil {
			t.Fatalf("eval must return the dialog note: %v", r)
		}
	}
	text := "typed-answer"
	open(fakeDialogSpec{typ: "prompt", message: "prompt-message", defaultValue: "prefilled"})
	r, err := env.m.HandleDialog(bid, 1, "accept", &text)
	if err != nil || r["action"] != "accept" {
		t.Fatalf("handle = %v %v", r, err)
	}
	if accepted := page.acceptedList(); !containsString(accepted, "prompt-1:typed-answer") {
		t.Fatalf("accepted = %v", accepted)
	}
	open(fakeDialogSpec{typ: "prompt", message: "prompt-message", defaultValue: "prefilled"})
	if _, err := env.m.HandleDialog(bid, 1, "accept", nil); err != nil {
		t.Fatal(err)
	}
	if accepted := page.acceptedList(); !containsString(accepted, "prompt-1:prefilled") {
		t.Fatalf("prompt without prompt_text must take the default: %v", accepted)
	}
	empty := ""
	open(fakeDialogSpec{typ: "prompt", message: "prompt-message", defaultValue: "prefilled"})
	if _, err := env.m.HandleDialog(bid, 1, "accept", &empty); err != nil {
		t.Fatal(err)
	}
	if accepted := page.acceptedList(); !containsString(accepted, "prompt-1:") {
		t.Fatalf("explicit empty prompt_text must be sent: %v", accepted)
	}
	open(fakeDialogSpec{typ: "alert", message: "alert-message", defaultValue: ""})
	if _, err := env.m.HandleDialog(bid, 1, "accept", &text); err != nil {
		t.Fatal(err)
	}
	if accepted := page.acceptedList(); !containsString(accepted, "alert-1:typed-answer") {
		t.Fatalf("prompt_text rides along for alerts like Python's dialog.accept(text): %v", accepted)
	}
	page.mu.Lock()
	page.dialogOnGoto = &fakeDialogSpec{typ: "beforeunload", message: "", defaultValue: ""}
	page.mu.Unlock()
	nav, err := env.m.Navigate(bid, 1, "http://next/", 0, "load")
	if err != nil {
		t.Fatal(err)
	}
	d := nav["dialog"].(map[string]any)
	if d["type"] != "beforeunload" || d["message"] != "" || d["default_value"] != "" {
		t.Fatalf("beforeunload note = %v", nav)
	}
	if _, err := env.m.HandleDialog(bid, 1, "dismiss", nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && env.instance(bid).rejectIfDialog(1) != nil {
		if _, err := env.m.HandleDialog(bid, 1, "dismiss", nil); err != nil && !errs.IsAnticipated(err) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := env.instance(bid).rejectIfDialog(1); err != nil {
		t.Fatalf("dialog still open: %v", err)
	}
	page.mu.Lock()
	dismissed := page.dismissed
	page.mu.Unlock()
	if dismissed < 1 {
		t.Fatalf("dismissed = %d", dismissed)
	}
}

// See ADR-0022.
func TestDialogUserCloseClearsAndUnblocks(t *testing.T) {
	env, bid, page := openPage(t)
	page.mu.Lock()
	page.dialogOnEval = &fakeDialogSpec{typ: "confirm", message: "confirm-message", defaultValue: ""}
	page.mu.Unlock()
	if _, err := env.m.Eval(bid, 1, "(window.confirm('confirm-message'), 1)", 0); err != nil {
		t.Fatal(err)
	}
	expected := "Tab 1 has an open confirm dialog ('confirm-message') — handle it with dialog_handle, then retry this call."
	_, err := env.m.Eval(bid, 1, "1 + 1", 0)
	env.mustErr(t, expected, err)
	page.userCloseDialog()
	inst := env.instance(bid)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		inst.mu.Lock()
		open := inst.dialogs[1] != nil
		inst.mu.Unlock()
		if !open {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	inst.mu.Lock()
	stillOpen := inst.dialogs[1] != nil
	inst.mu.Unlock()
	if stillOpen {
		t.Fatal("user close must clear odda's dialog state via the liveness probe")
	}
	if !containsString(page.acceptedList(), "confirm-1:") {
		t.Fatal("odda must purge the driver's stale dialog state best-effort")
	}
	_, err = env.m.HandleDialog(bid, 1, "accept", nil)
	env.mustErr(t, fmt.Sprintf("Tab 1 in browser %s has no open dialog.", bid), err)
	if v, err := env.m.Eval(bid, 1, "1 + 1", 0); err != nil || v != 2 {
		t.Fatalf("eval after user close = %v %v", v, err)
	}

	page.mu.Lock()
	page.dialogOnEval = &fakeDialogSpec{typ: "alert", message: "second", defaultValue: ""}
	page.mu.Unlock()
	if _, err := env.m.Eval(bid, 1, "(window.alert('second'), 1)", 0); err != nil {
		t.Fatal(err)
	}
	page.mu.Lock()
	page.acceptErr = errors.New("No dialog is showing")
	page.mu.Unlock()
	page.userCloseDialog()
	_, err = env.m.HandleDialog(bid, 1, "accept", nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if err.Error() != "Dialog on tab 1 was already closed (handled by the user or closed in the browser)." && err.Error() != fmt.Sprintf("Tab 1 in browser %s has no open dialog.", bid) {
		t.Fatalf("user-close race error = %q", err)
	}
}

// See ADR-0022, ADR-0040.
func TestTabsCloseReportsDialogAndTabsOpenOnloadDialog(t *testing.T) {
	env, bid, page := openPage(t)
	other, err := env.m.OpenTab(bid, strPtr("http://other/"))
	if err != nil {
		t.Fatal(err)
	}
	tidB := other["tab_id"].(int)
	ctx := env.drv.lastContext()
	ctx.mu.Lock()
	ctx.nextPage = func(p *fakePage) {
		p.dialogOnGoto = &fakeDialogSpec{typ: "alert", message: "onload-alert", defaultValue: ""}
	}
	ctx.mu.Unlock()
	r, err := env.m.OpenTab(bid, strPtr("http://onload-dialog/"))
	if err != nil {
		t.Fatal(err)
	}
	if r["browser_id"] != bid || len(r) != 2 {
		t.Fatalf("tabs_open = %v", r)
	}
	d := r["dialog"].(map[string]any)
	if d["type"] != "alert" || d["message"] != "onload-alert" || d["default_value"] != "" || d["tab_id"] != 3 {
		t.Fatalf("dialog note = %v", r)
	}
	page.mu.Lock()
	page.dialogOnEval = &fakeDialogSpec{typ: "prompt", message: "prompt-message", defaultValue: "typed"}
	page.mu.Unlock()
	if _, err := env.m.Eval(bid, 1, "(window.prompt('prompt-message'), 1)", 0); err != nil {
		t.Fatal(err)
	}
	r, err = env.m.CloseTab(bid, tidB)
	if err != nil || r["status"] != "closed" || r["tab_id"] != tidB {
		t.Fatalf("tabs_close = %v %v", r, err)
	}
	if _, has := r["closed_dialog"]; has {
		t.Fatalf("closing another tab must not report the dialog: %v", r)
	}
	r, err = env.m.CloseTab(bid, 1)
	if err != nil {
		t.Fatal(err)
	}
	if cd, _ := r["closed_dialog"].(map[string]any); cd == nil || cd["type"] != "prompt" || cd["message"] != "prompt-message" || len(cd) != 2 {
		t.Fatalf("closed_dialog = %v", r)
	}
	if _, has := r["browser_closed"]; has {
		t.Fatalf("other tabs remain open: %v", r)
	}
	r, err = env.m.CloseTab(bid, 3)
	if err != nil || r["browser_closed"] != true || r["closed_dialog"].(map[string]any)["type"] != "alert" {
		t.Fatalf("last tab close = %v %v", r, err)
	}
	if !env.drv.contexts[0].closed {
		t.Fatal("context must be closed")
	}
}

// See ADR-0022.
func TestDialogHandleOnClosedTab(t *testing.T) {
	env, bid, page := openPage(t)
	page.mu.Lock()
	page.dialogOnEval = &fakeDialogSpec{typ: "confirm", message: "m", defaultValue: ""}
	page.mu.Unlock()
	if _, err := env.m.Eval(bid, 1, "(window.confirm('m'), 1)", 0); err != nil {
		t.Fatal(err)
	}
	page.mu.Lock()
	page.acceptErr = errors.New("Target page, context or browser has been closed")
	page.mu.Unlock()
	_, err := env.m.HandleDialog(bid, 1, "accept", nil)
	env.mustErr(t, "Tab 1 closed while handling its dialog.", err)
	page.mu.Lock()
	page.acceptErr = errors.New("Cannot accept dialog which is already handled!")
	page.mu.Unlock()
	_, err = env.m.HandleDialog(bid, 1, "accept", nil)
	env.mustErr(t, "Dialog on tab 1 was already closed (handled by the user or closed in the browser).", err)
}

// See ADR-0026.
func TestPageSnapshotDiffBaselines(t *testing.T) {
	env, bid, page := openPage(t)
	tree := func(extra string) string {
		return `- main [ref=e2]:
  - heading "Diff target" [level=1] [ref=e3]
  - list [ref=e4]:
    - listitem [ref=e5]:
      - text: alpha item` + extra
	}
	page.setSnapshot("", tree(""), nil)
	first, err := env.m.PageSnapshot(bid, 1, nil, false, true)
	if err != nil || !strings.HasPrefix(first, "(no previous snapshot for this depth — full tree stored as diff baseline)\n- main [ref=e2]:") || !strings.Contains(first, "alpha item") {
		t.Fatalf("first diff = %q %v", first, err)
	}
	if second, _ := env.m.PageSnapshot(bid, 1, nil, false, true); second != "(no changes since previous snapshot)" {
		t.Fatalf("second diff = %q", second)
	}
	if found, err := env.m.PageFind(bid, 1, "alpha", false); err != nil || !strings.HasPrefix(found, "[1] main [ref=e2] > list [ref=e4] > listitem [ref=e5]\n") {
		t.Fatalf("find = %q %v", found, err)
	}
	if third, _ := env.m.PageSnapshot(bid, 1, nil, false, true); third != "(no changes since previous snapshot)" {
		t.Fatalf("page_find must never touch baselines: %q", third)
	}
	page.setSnapshot("", tree("\n    - listitem [ref=e9]:\n      - text: gamma item"), nil)
	diff, _ := env.m.PageSnapshot(bid, 1, nil, false, true)
	if diff != "[1] main [ref=e2] > list [ref=e4]\n+    - listitem [ref=e9]:\n+      - text: gamma item" {
		t.Fatalf("diff = %q", diff)
	}
	if boxed, _ := env.m.PageSnapshot(bid, 1, nil, true, true); boxed != "(no changes since previous snapshot)" {
		t.Fatalf("box churn must not read as change: %q", boxed)
	}
	if again, _ := env.m.PageSnapshot(bid, 1, nil, false, true); again != "(no changes since previous snapshot)" {
		t.Fatalf("plain = %q", again)
	}
	depth := 2
	page.setSnapshot(tree("\n    - listitem [ref=e9]:\n      - text: gamma item"), tree("\n    - listitem [ref=e9]:\n      - text: gamma item"), nil)
	capped, _ := env.m.PageSnapshot(bid, 1, &depth, false, true)
	if !strings.HasPrefix(capped, "(no previous snapshot for this depth") {
		t.Fatalf("depth-keyed baseline = %q", capped)
	}
	if capped2, _ := env.m.PageSnapshot(bid, 1, &depth, false, true); capped2 != "(no changes since previous snapshot)" {
		t.Fatalf("depth-keyed second diff = %q", capped2)
	}
	if plain, _ := env.m.PageSnapshot(bid, 1, nil, false, true); plain != "(no changes since previous snapshot)" {
		t.Fatalf("depth shapes must never cross: %q", plain)
	}
	page.emit("framenavigated", map[string]any{"parentFrame": map[string]any{"url": "u", "name": "f"}})
	if plain, _ := env.m.PageSnapshot(bid, 1, nil, false, true); !strings.HasPrefix(plain, "(no previous snapshot for this depth") {
		t.Fatalf("any frame navigation wipes baselines: %q", plain)
	}
	page.emit("framenavigated", map[string]any{"url": "http://site/", "parentFrame": nil})
	after, _ := env.m.PageSnapshot(bid, 1, nil, false, true)
	if !strings.HasPrefix(after, "(no previous snapshot for this depth") || !strings.Contains(after, "alpha item") {
		t.Fatalf("navigation must wipe baselines: %q", after)
	}
}

// See ADR-0025.
func TestPageSnapshotDepthCap(t *testing.T) {
	env, bid, page := openPage(t)
	page.setSnapshot(cappedTree, fullTree, nil)
	one := 1
	if got, _ := env.m.PageSnapshot(bid, 1, &one, false, false); got != AnnotateCappedSnapshot(cappedTree, fullTree, 1) || !strings.Contains(got, "[deeper=1]:") {
		t.Fatalf("depth 1 = %q", got)
	}
	two := 2
	got, _ := env.m.PageSnapshot(bid, 1, &two, true, false)
	if !strings.Contains(got, "- list [ref=e9] [deeper=2]") || !strings.HasSuffix(got, "[snapshot capped at depth 2 — tree is 4 levels deep, 4 lines hidden; raise depth to see everything, or page_find to search without the full tree]") {
		t.Fatalf("capped = %q", got)
	}
	ten := 10
	if got, _ := env.m.PageSnapshot(bid, 1, &ten, false, false); got != fullTree {
		t.Fatalf("fitting depth = %q", got)
	}
	zero := 0
	if got, _ := env.m.PageSnapshot(bid, 1, &zero, false, false); got != fullTree {
		t.Fatalf("depth 0 = %q", got)
	}
	page.setSnapshot(cappedTree, fullTree, errors.New("renderer crashed mid-probe"))
	if got, _ := env.m.PageSnapshot(bid, 1, &two, false, false); got != cappedTree {
		t.Fatalf("probe failing must degrade to the capped render: %q", got)
	}
	page.setSnapshot("", fullTree, errors.New("renderer gone"))
	_, err := env.m.PageSnapshot(bid, 1, nil, false, false)
	env.mustErr(t, "Snapshot error: renderer gone", err)
	page.setSnapshot("", fullTree, errors.New("Target page, context or browser has been closed"))
	_, err = env.m.PageSnapshot(bid, 1, nil, false, false)
	env.mustErr(t, "Tab 1 closed during snapshot.", err)
	_, err = env.m.PageFind(bid, 1, "[unclosed", false)
	if err == nil || !strings.HasPrefix(err.Error(), "Invalid regex:") {
		t.Fatalf("invalid regex = %v", err)
	}
	var pe *errs.ToolParamError
	if !asParam(err, &pe) {
		t.Fatalf("invalid regex must be a param error: %T", err)
	}
}

// See ADR-0052.
func TestPageFindRidesRegexp2ForLookbehindAndBackreference(t *testing.T) {
	env, bid, page := openPage(t)
	page.setSnapshot("", `- main [ref=e2]:
  - heading "Diff target" [level=1] [ref=e3]
  - list [ref=e4]:
    - listitem [ref=e5]:
      - text: token=alpha
    - listitem [ref=e6]:
      - text: echo echo repeated`, nil)
	for _, c := range []struct{ name, regex, want string }{
		{"lookbehind", `(?<=token=)alpha`, "[1] main [ref=e2] > list [ref=e4] > listitem [ref=e5]\n"},
		{"negated lookbehind", `(?<!token=)alpha`, "No matches for /(?<!token=)alpha/ in snapshot"},
		{"backreference", `(echo) \1`, "[1] main [ref=e2] > list [ref=e4] > listitem [ref=e6]\n"},
		{"backreference that does not repeat", `(alpha) \1`, "No matches for /(alpha) \\1/ in snapshot"},
	} {
		found, err := env.m.PageFind(bid, 1, c.regex, false)
		if err != nil || !strings.HasPrefix(found, c.want) {
			t.Errorf("%s: page_find = %q, %v; want prefix %q", c.name, found, err, c.want)
		}
	}
}

func asParam(err error, target **errs.ToolParamError) bool {
	for err != nil {
		if p, ok := err.(*errs.ToolParamError); ok {
			*target = p
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// See ADR-0028.
func TestScreenshotPathsAndAnnotation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	env, bid, page := openPage(t)
	target := filepath.Join(tmp, "nested", "dir", "shot.jpeg")
	path, legend, err := env.m.Screenshot(bid, 1, &target, false)
	if err != nil || path != target || legend != "" {
		t.Fatalf("screenshot = %q %q %v", path, legend, err)
	}
	data, _ := os.ReadFile(target)
	if string(data) != string(tinyJPEG()) {
		t.Fatal("the driver's JPEG bytes must land in the output file")
	}
	path, legend, err = env.m.Screenshot(bid, 1, nil, false)
	if err != nil || !strings.HasPrefix(path, filepath.Join(tmp, "screenshot_")) || !strings.HasSuffix(path, ".jpeg") || legend != "" {
		t.Fatalf("default path = %q %q %v", path, legend, err)
	}
	page.setSnapshot("", "- button \"Go\" [ref=e3] [box=100,80,120,40]\n- input \"Query\" [ref=e4] [box=300,200,200,32]", nil)
	page.mu.Lock()
	page.pngBytes = blankPNG(320, 240)
	page.mu.Unlock()
	annotated := filepath.Join(tmp, "annotated.jpeg")
	path, legend, err = env.m.Screenshot(bid, 1, &annotated, true)
	if err != nil || path != annotated || legend != "n,ref,x,y,w,h\n1,e3,100,80,120,40\n2,e4,300,200,200,32" {
		t.Fatalf("annotate = %q %q %v", path, legend, err)
	}
	img := decodeJPEG(t, annotated)
	if img.Bounds() != image.Rect(0, 0, 320, 240) || !magentaish(img.At(100, 80).RGBA()) || !magentaish(img.At(300, 200).RGBA()) || magentaish(img.At(150, 100).RGBA()) {
		t.Fatalf("annotated image bounds %v", img.Bounds())
	}
	page.mu.Lock()
	page.window["__dsf__"] = 2.0
	page.mu.Unlock()
	_, legend, err = env.m.Screenshot(bid, 1, strPtr(filepath.Join(tmp, "dsf.jpeg")), true)
	if err != nil || legend != "n,ref,x,y,w,h\n1,e3,100,80,120,40\n2,e4,300,200,200,32" {
		t.Fatalf("dsf legend = %q %v", legend, err)
	}
	page.setSnapshot("", "", errors.New("renderer gone"))
	_, _, err = env.m.Screenshot(bid, 1, strPtr(filepath.Join(tmp, "err.jpeg")), true)
	env.mustErr(t, "Screenshot error: renderer gone", err)
	_, _, err = env.m.Screenshot("zzzzz", 1, nil, false)
	env.mustErr(t, "Browser zzzzz not found.", err)
}

func TestPageInteraction(t *testing.T) {
	env, bid, page := openPage(t)
	r, err := env.m.PageClick(bid, 1, "e7", 5*time.Second)
	if err != nil || r["status"] != "clicked" || r["ref"] != "e7" || len(r) != 2 {
		t.Fatalf("page_click = %v %v", r, err)
	}
	page.hitTarget = "html"
	r, err = env.m.PageClickCoords(bid, 1, 100, 330)
	if err != nil || r["status"] != "clicked" || r["x"] != float64(100) || r["y"] != float64(330) || r["target"] != "html" {
		t.Fatalf("coord click = %v %v", r, err)
	}
	r, err = env.m.PageHoverCoords(bid, 1, 250, 330)
	if err != nil || r["status"] != "hovered" || r["x"] != float64(250) || r["y"] != float64(330) || r["target"] != "html" {
		t.Fatalf("coord hover = %v %v", r, err)
	}
	page.mu.Lock()
	mouse := append([][2]float64{}, page.mouse...)
	page.mu.Unlock()
	if !reflectPair(mouse, [][2]float64{{100, 330}, {250, 330}}) {
		t.Fatalf("mouse = %v", mouse)
	}
	r, err = env.m.PageFill(bid, 1, "e2", "hello", time.Second)
	if err != nil || r["status"] != "filled" || r["ref"] != "e2" {
		t.Fatalf("fill = %v %v", r, err)
	}
	r, err = env.m.PageHover(bid, 1, "e3", time.Second)
	if err != nil || r["status"] != "hovered" {
		t.Fatalf("hover = %v %v", r, err)
	}
	r, err = env.m.PageUpload(bid, 1, "e4", []string{"/tmp/a.txt", "/tmp/b.txt"}, time.Second)
	if err != nil || r["status"] != "uploaded" || r["files"] == nil || len(r["files"].([]string)) != 2 {
		t.Fatalf("upload = %v %v", r, err)
	}
	page.mu.Lock()
	actions := append([]string{}, page.actions...)
	page.mu.Unlock()
	if !reflectStrings(actions, []string{"element click e7", "hit 100, 330", "click", "hit 250, 330", "move", "element fill e2 hello", "element hover e3", "element upload e4"}) {
		t.Fatalf("actions = %v", actions)
	}
	page.mu.Lock()
	page.elementErr = &driverError{Name: "TimeoutError", Message: "Timeout 5000ms exceeded.\nCall log:\n  - waiting for locator(\"aria-ref=e99\")"}
	page.mu.Unlock()
	_, err = env.m.PageClick(bid, 1, "e99", 5*time.Second)
	env.mustErr(t, "ref e99 did not resolve or become actionable within 5s (the element may have been removed, or it may be disabled or covered by an overlay; take a new snapshot if stale)", err)
	page.mu.Lock()
	page.elementErr = errors.New("Element is not visible")
	page.mu.Unlock()
	_, err = env.m.PageFill(bid, 1, "e1", "x", time.Second)
	env.mustErr(t, "Fill error: Element is not visible", err)
	page.mu.Lock()
	page.mouseErr = errors.New("Element is not visible")
	page.mu.Unlock()
	_, err = env.m.PageClickCoords(bid, 1, 1, 1)
	env.mustErr(t, "Click error: Element is not visible", err)
	_, err = env.m.PageHoverCoords(bid, 1, 1, 1)
	env.mustErr(t, "Hover error: Element is not visible", err)
	page.mu.Lock()
	page.mouseErr = errors.New("Target page, context or browser has been closed")
	page.mu.Unlock()
	_, err = env.m.PageClickCoords(bid, 1, 1, 1)
	env.mustErr(t, "Tab 1 closed during click.", err)
}

func containsString(items []string, want string) bool {
	for _, it := range items {
		if it == want {
			return true
		}
	}
	return false
}

func reflectPair(a, b [][2]float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestCookies(t *testing.T) {
	env, bid, _ := openPage(t)
	ctx := env.drv.lastContext()
	_, err := env.m.CookiesSet(bid, []map[string]any{
		{"name": "odda_sess", "value": "abc", "domain": "127.0.0.1", "path": "/", "httpOnly": true, "expires": -1},
		{"name": "odda_pref", "value": "dark", "url": "https://127.0.0.1:8443/", "secure": true, "sameSite": "Lax"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx.mu.Lock()
	added := append([]Cookie{}, ctx.added...)
	ctx.mu.Unlock()
	if len(added) != 2 || !added[0].HTTPOnly || added[0].Expires != -1 || added[1].URL != "https://127.0.0.1:8443/" || !added[1].Secure || added[1].SameSite != "Lax" {
		t.Fatalf("added = %+v", added)
	}
	jar, err := env.m.CookiesList(bid, "")
	if err != nil || len(jar) != 2 || jar[0]["name"] != "odda_sess" || jar[0]["httpOnly"] != true || jar[0]["expires"] != float64(-1) || jar[0]["domain"] != "127.0.0.1" || jar[1]["secure"] != true || jar[1]["sameSite"] != "Lax" {
		t.Fatalf("cookies_list = %v %v", jar, err)
	}
	for _, key := range []string{"name", "value", "domain", "path", "expires", "httpOnly", "secure", "sameSite"} {
		if _, has := jar[0][key]; !has {
			t.Errorf("cookies_list row lacks %s: %v", key, jar[0])
		}
	}
	ctx.mu.Lock()
	ctx.cookies = append(ctx.cookies, Cookie{Name: "odda_a", Value: "1", Domain: "127.0.0.1", Path: "/"}, Cookie{Name: "odda_b", Value: "2", Domain: "127.0.0.1", Path: "/"}, Cookie{Name: "odda_c", Value: "3", Domain: "127.0.0.1", Path: "/other"})
	ctx.mu.Unlock()
	name := "odda_b"
	r, err := env.m.CookiesClear(bid, &name, nil, nil)
	if err != nil || r["cleared"] != 1 {
		t.Fatalf("cookies_clear = %v %v", r, err)
	}
	ctx.mu.Lock()
	opts := ctx.clearCalls[len(ctx.clearCalls)-1]
	ctx.mu.Unlock()
	if opts != (ClearCookiesOptions{Name: "odda_b"}) {
		t.Fatalf("clear options = %+v", opts)
	}
	r, err = env.m.CookiesClear(bid, nil, nil, nil)
	if err != nil || r["cleared"] != 4 {
		t.Fatalf("cookies_clear all = %v %v", r, err)
	}
	r, err = env.m.CookiesSet(bid, []map[string]any{{"name": "x", "value": "y"}})
	if err != nil || r["set"] != 1 {
		t.Fatalf("cookies_set = %v %v", r, err)
	}
	ctx.cookieErr = errors.New("jar locked")
	_, err = env.m.CookiesList(bid, "")
	env.mustErr(t, "Failed to list cookies: jar locked", err)
	_, err = env.m.CookiesClear(bid, nil, nil, nil)
	env.mustErr(t, "Failed to clear cookies: jar locked", err)
	_, err = env.m.CookiesSet(bid, nil)
	env.mustErr(t, "Failed to set cookies: jar locked", err)
}

// See ADR-0005.
func TestCoverageLifecycle(t *testing.T) {
	env, bid, page := openPage(t)
	inst := env.instance(bid)
	cdp := env.waitForCDP(inst, 1)
	_, err := env.m.CoverageSnapshot(bid, 1, dynamic.CoverageOptions{})
	env.mustErr(t, "Tab 1 is not recording coverage.", err)
	raw := map[string]any{"result": []any{
		map[string]any{"scriptId": "1", "url": "http://h/coverage.html", "functions": []any{
			map[string]any{"functionName": "f", "ranges": []any{
				map[string]any{"startOffset": float64(0), "endOffset": float64(10), "count": float64(1)},
				map[string]any{"startOffset": float64(2), "endOffset": float64(5), "count": float64(0)},
			}},
		}},
		map[string]any{"scriptId": "9", "functions": []any{
			map[string]any{"functionName": "g", "ranges": []any{map[string]any{"startOffset": float64(0), "endOffset": float64(4), "count": float64(2)}}},
		}},
		map[string]any{"scriptId": "10", "url": "chrome-extension://ext/content.js", "functions": []any{
			map[string]any{"functionName": "internal", "ranges": []any{map[string]any{"startOffset": float64(0), "endOffset": float64(4), "count": float64(1)}}},
		}},
	}}
	cdp.emit("Debugger.scriptParsed", map[string]any{"scriptId": "9", "url": "http://h/inline.js"})
	cdp.mu.Lock()
	cdp.responses = map[string]func(map[string]any) (map[string]any, error){
		"Profiler.takePreciseCoverage": func(map[string]any) (map[string]any, error) { return raw, nil },
	}
	cdp.mu.Unlock()
	r, err := env.m.CoverageStart(bid, 1)
	if err != nil || r["status"] != "recording" {
		t.Fatalf("coverage_start = %v %v", r, err)
	}
	_, err = env.m.CoverageStart(bid, 1)
	env.mustErr(t, "Tab 1 is already recording coverage.", err)
	if !reflectStrings(cdp.calls(), []string{"Debugger.enable", "Profiler.enable", "Profiler.start", "Profiler.startPreciseCoverage"}) {
		t.Fatalf("cdp calls = %v", cdp.calls())
	}
	snap, err := env.m.CoverageSnapshot(bid, 1, dynamic.CoverageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	scripts := snap["scripts"].([]any)
	if len(scripts) != 2 || scripts[1].(map[string]any)["url"] != "http://h/inline.js" {
		t.Fatalf("snapshot = %v", snap)
	}
	ranges := scripts[0].(map[string]any)["functions"].([]any)[0].(map[string]any)["ranges"].([]any)
	if ranges[0].(map[string]any)["count"] != 1 || ranges[1].(map[string]any)["count"] != 0 {
		t.Fatalf("ranges = %v", ranges)
	}
	page.emit("framenavigated", map[string]any{"url": "http://h/coverage.html", "parentFrame": nil})
	stop, err := env.m.CoverageStop(bid, 1, dynamic.CoverageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fn := stop["scripts"].([]any)[0].(map[string]any)["functions"].([]any)[0].(map[string]any)
	if fn["ranges"].([]any)[0].(map[string]any)["count"] != 2 {
		t.Fatalf("counts must accumulate across the window: %v", stop)
	}
	_, err = env.m.CoverageStop(bid, 1, dynamic.CoverageOptions{})
	env.mustErr(t, "Tab 1 is not recording coverage.", err)
	if calls := cdp.calls(); !reflectStrings(calls[len(calls)-3:], []string{"Profiler.stopPreciseCoverage", "Profiler.stop", "Profiler.disable"}) {
		t.Fatalf("cdp calls = %v", calls)
	}
}

// See ADR-0004.
func TestLogpoints(t *testing.T) {
	env, bid, page := openPage(t)
	inst := env.instance(bid)
	cdp := env.waitForCDP(inst, 1)
	page.mu.Lock()
	page.window["__oddaLogpoint"] = []any{map[string]any{"logpoint": "lp-1", "value": "hello world"}}
	page.mu.Unlock()
	r, err := env.m.LogpointAdd(bid, 1, dynamic.LogpointAddOptions{URL: "http://h/logpoint.js", Line: 2, Col: 0, Expr: "greeting"})
	if err != nil || r["status"] != "planted" || r["id"] != "lp-1" || r["cdp_id"] != "" || r["line"] != 2 || r["col"] != 0 || r["expr"] != "greeting" {
		t.Fatalf("logpoint_add = %v %v", r, err)
	}
	if w, has := r["warning"]; !has || w != "No loaded script matches url 'http://h/logpoint.js'; the logpoint will not record until a script at that URL is loaded." {
		t.Fatalf("warning = %v", r)
	}
	params := cdp.paramsFor("Debugger.setBreakpointByUrl")
	if params["url"] != "http://h/logpoint.js" || params["lineNumber"] != 2 || params["columnNumber"] != 0 || !strings.HasPrefix(params["condition"].(string), "(function(){\n  var __oddaMeta = {\"logpoint\": \"lp-1\", \"url\": \"http://h/logpoint.js\", \"line\": 2, \"col\": 0};\n") {
		t.Fatalf("setBreakpointByUrl params = %v", params)
	}
	_, err = env.m.LogpointAdd(bid, 1, dynamic.LogpointAddOptions{URL: "http://h/logpoint.js", Line: 2, Col: 0, Expr: "other"})
	env.mustErr(t, "A logpoint already exists at http://h/logpoint.js:2:0 (id=lp-1); remove it first.", err)
	cdp.emit("Debugger.scriptParsed", map[string]any{"scriptId": "5", "url": "http://h/logpoint.js"})
	cdp.mu.Lock()
	cdp.responses = map[string]func(map[string]any) (map[string]any, error){
		"Debugger.setBreakpointByUrl": func(map[string]any) (map[string]any, error) { return map[string]any{"breakpointId": "1:2:0:0"}, nil },
	}
	cdp.mu.Unlock()
	r, err = env.m.LogpointAdd(bid, 1, dynamic.LogpointAddOptions{URL: "http://h/logpoint.js", Line: 1, Col: 0, Expr: "noSuchLocal"})
	if err != nil || r["cdp_id"] != "1:2:0:0" || r["id"] != "lp-2" {
		t.Fatalf("second logpoint = %v %v", r, err)
	}
	if _, has := r["warning"]; has {
		t.Fatalf("a loaded script must silence the warning: %v", r)
	}
	list, _ := env.m.LogpointList(bid, 1)
	if len(list) != 2 || list[1]["id"] != "lp-2" || list[1]["url"] != "http://h/logpoint.js" || list[1]["line"] != 1 || list[1]["col"] != 0 || list[1]["expr"] != "noSuchLocal" || len(list[1]) != 5 {
		t.Fatalf("logpoint_list = %v", list)
	}
	rawDump, _ := env.m.LogpointDump(bid, 1, DumpOptions{})
	dump := rawDump.([]map[string]any)
	if len(dump) != 1 || dump[0]["value"] != "hello world" {
		t.Fatalf("logpoint_dump = %v", dump)
	}
	cleared, _ := env.m.LogpointClear(bid, 1)
	if cleared["status"] != "cleared" || cleared["count"] != 1 {
		t.Fatalf("logpoint_clear = %v", cleared)
	}
	_, err = env.m.LogpointRemove(bid, 1, "lp-nope")
	env.mustErr(t, "Logpoint lp-nope not found in tab 1.", err)
	r, err = env.m.LogpointRemove(bid, 1, "lp-2")
	if err != nil || r["status"] != "removed" || r["id"] != "lp-2" || len(r) != 2 {
		t.Fatalf("logpoint_remove = %v %v", r, err)
	}
	if calls := cdp.calls(); calls[len(calls)-1] != "Debugger.removeBreakpoint" {
		t.Fatalf("removeBreakpoint not sent: %v", calls)
	}
	list, _ = env.m.LogpointList(bid, 1)
	if len(list) != 1 || list[0]["id"] != "lp-1" {
		t.Fatalf("after remove = %v", list)
	}
	if _, err := env.m.OpenTab(bid, strPtr("")); err != nil {
		t.Fatal(err)
	}
	if _, err := env.m.CloseTab(bid, 1); err != nil {
		t.Fatal(err)
	}
	_, err = env.m.LogpointList(bid, 1)
	env.mustErr(t, fmt.Sprintf("Tab 1 not found in browser %s.", bid), err)
}

// See ADR-0010.
func TestWrapsAndUserscripts(t *testing.T) {
	env, bid, page := openPage(t)
	r, err := env.m.WrapCallsAdd(bid, "jp", "JSON.parse")
	if err != nil || r["name"] != "jp" || r["type"] != "call" || r["expr"] != "JSON.parse" || r["size"].(int) <= 0 {
		t.Fatalf("wrap_calls_add = %v %v", r, err)
	}
	script, err := os.ReadFile(filepath.Join(dynamic.UserscriptsDir(env.dataDir, bid), "__odda-wrap__jp", "script.js"))
	if err != nil || !strings.Contains(string(script), "// odda-wrap ") {
		t.Fatalf("wrap userscript = %q %v", script, err)
	}
	content, _ := os.ReadFile(filepath.Join(dynamic.ExtensionDir(env.dataDir, bid), "content.js"))
	if !strings.Contains(string(content), "// === userscript: __odda-wrap__jp ===") || !strings.Contains(string(content), "// === default userscript: logpoint-helpers.js ===") {
		t.Fatalf("content.js = %q", content)
	}
	r, err = env.m.WrapAccessAdd(bid, "ih", "HTMLElement.prototype.innerHTML")
	if err != nil || r["type"] != "access" {
		t.Fatalf("wrap_access_add = %v %v", r, err)
	}
	browserCDP := env.drv.lastContext().browserCDP
	if calls := browserCDP.calls(); !reflectStrings(calls, []string{"Extensions.loadUnpacked", "Extensions.uninstall", "Extensions.loadUnpacked", "Extensions.uninstall", "Extensions.loadUnpacked"}) {
		t.Fatalf("extension lifecycle = %v", calls)
	}
	if !reflectStrings(browserCDP.loadedPaths, []string{dynamic.ExtensionDir(env.dataDir, bid), dynamic.ExtensionDir(env.dataDir, bid), dynamic.ExtensionDir(env.dataDir, bid)}) {
		t.Fatalf("loaded paths = %v", browserCDP.loadedPaths)
	}
	list, err := env.m.WrapList(bid)
	if err != nil || len(list) != 2 || list[0]["name"] != "ih" || list[0]["type"] != "access" || list[1]["expr"] != "JSON.parse" || len(list[0]) != 3 {
		t.Fatalf("wrap_list = %v %v", list, err)
	}
	page.mu.Lock()
	page.window["__oddaWrap"] = []any{
		map[string]any{"wrap": "jp", "type": "call", "args": []any{float64(1)}, "ret": nil},
		map[string]any{"wrap": "ih", "type": "access", "args": []any{}, "ret": map[string]any{"type": "function"}},
	}
	page.mu.Unlock()
	rawDump, _ := env.m.WrapDump(bid, 1, DumpOptions{})
	dump := rawDump.([]map[string]any)
	if len(dump) != 2 || dump[0]["args"].([]any)[0] != 1 {
		t.Fatalf("wrap_dump = %v", dump)
	}
	rawDump, _ = env.m.WrapDump(bid, 1, DumpOptions{Filter: "ih"})
	dump = rawDump.([]map[string]any)
	if len(dump) != 1 || dump[0]["wrap"] != "ih" {
		t.Fatalf("wrap_dump filtered = %v", dump)
	}
	cleared, _ := env.m.WrapClear(bid, 1)
	if cleared["status"] != "cleared" || cleared["count"] != 2 {
		t.Fatalf("wrap_clear = %v", cleared)
	}
	if rawDump, _ = env.m.WrapDump(bid, 1, DumpOptions{}); len(rawDump.([]map[string]any)) != 0 {
		t.Fatalf("wrap_dump after clear = %v", rawDump)
	}
	if cleared, _ = env.m.WrapClear(bid, 1); cleared["count"] != 0 {
		t.Fatalf("wrap_clear on empty = %v", cleared)
	}
	page.mu.Lock()
	page.window["__oddaWrap"] = "not a list"
	page.mu.Unlock()
	if rawDump, _ = env.m.WrapDump(bid, 1, DumpOptions{}); len(rawDump.([]map[string]any)) != 0 {
		t.Fatalf("non-list wrap state must read as empty: %v", rawDump)
	}
	delete(page.window, "__oddaWrap")
	if cleared, _ = env.m.WrapClear(bid, 1); cleared["count"] != 0 {
		t.Fatalf("undefined wrap state must read as 0: %v", cleared)
	}
	r, err = env.m.WrapRemove(bid, "jp")
	if err != nil || r["name"] != "jp" || r["removed"] != true {
		t.Fatalf("wrap_remove = %v %v", r, err)
	}
	_, err = env.m.WrapRemove(bid, "no-such-wrap")
	env.mustErr(t, "Wrap 'no-such-wrap' not found", err)

	other := env.open(t, "")["browser_id"].(string)
	if list, _ := env.m.WrapList(other); len(list) != 0 {
		t.Fatalf("wraps leaked across browsers: %v", list)
	}
	r, err = env.m.UserscriptInstall(bid, "helper", "window.__x = 1;\n")
	if err != nil || r["name"] != "helper" || r["size"] != 16 || r["extension_id"] != "ext-5" || len(r) != 3 {
		t.Fatalf("userscript_install = %v %v", r, err)
	}
	r, err = env.m.UserscriptInstall(other, "helper", "window.__x = 2;\n")
	if err != nil || r["extension_id"] != "ext-2" {
		t.Fatalf("userscript_install other = %v %v", r, err)
	}
	names := map[string]bool{}
	for _, s := range env.m.UserscriptList(bid) {
		names[s["name"].(string)] = true
	}
	if !names["helper"] || names["__odda-wrap__ih"] || names["jp"] || len(env.m.UserscriptList(bid)) != 1 {
		t.Fatalf("userscript_list = %v", env.m.UserscriptList(bid))
	}
	r, err = env.m.UserscriptRemove(bid, "helper")
	if err != nil || r["name"] != "helper" || r["removed"] != true || r["extension_id"] != "ext-6" {
		t.Fatalf("userscript_remove = %v %v", r, err)
	}
	_, err = env.m.UserscriptRemove(bid, "helper")
	env.mustErr(t, "Userscript 'helper' not found", err)
	if got := env.m.UserscriptList(strings.ToUpper(bid)); len(got) != 0 {
		t.Fatalf("userscript_list lower-cases the id: %v", got)
	}
}

func TestEventListeners(t *testing.T) {
	env, bid, _ := openPage(t)
	inst := env.instance(bid)
	cdp := env.waitForCDP(inst, 1)
	cdp.emit("Debugger.scriptParsed", map[string]any{"scriptId": "7", "url": "http://h/app.js"})
	n := 0
	cdp.mu.Lock()
	cdp.responses = map[string]func(map[string]any) (map[string]any, error){
		"Runtime.evaluate": func(params map[string]any) (map[string]any, error) {
			n++
			return map[string]any{"result": map[string]any{"objectId": fmt.Sprintf("obj-%d", n)}}, nil
		},
		"DOMDebugger.getEventListeners": func(map[string]any) (map[string]any, error) {
			return map[string]any{"listeners": []any{
				map[string]any{"type": "resize", "scriptId": "7", "lineNumber": float64(12), "columnNumber": float64(3)},
				map[string]any{"type": "scroll", "scriptId": "404", "lineNumber": nil, "columnNumber": nil},
			}}, nil
		},
	}
	cdp.mu.Unlock()
	rows, err := env.m.EventListeners(bid, 1)
	if err != nil || len(rows) != 4 {
		t.Fatalf("event_listeners = %v %v", rows, err)
	}
	first := rows[0]
	if first["type"] != "resize" || first["element_tag"] != "window" || first["line_number"] != 12 || first["column_number"] != 3 || first["script_url"] != "http://h/app.js" || len(first) != 5 {
		t.Fatalf("row = %v", first)
	}
	if rows[1]["script_url"] != nil || rows[1]["line_number"] != nil || rows[3]["element_tag"] != "document" {
		t.Fatalf("rows = %v", rows)
	}
	cdp.mu.Lock()
	params := append([]map[string]any{}, cdp.params...)
	cdp.mu.Unlock()
	if params[1]["expression"] != "window" || params[1]["includeCommandLineAPI"] != true || params[3]["expression"] != "document" {
		t.Fatalf("cdp params = %v", params)
	}
}

func TestDynamicHistoryFreshnessPaginationAndPreNavDrain(t *testing.T) {
	env, bid, page := openPage(t)
	inst := env.instance(bid)
	cdp := env.waitForCDP(inst, 1)

	inst.mu.Lock()
	inst.appendRecordLocked(inst.wrapHistory, 1, "doc-1", "http://h/login", map[string]any{
		"_id": "r1", "wrap": "fetch", "type": "call", "ret": map[string]any{"type": "promise", "state": "fulfilled"},
	})
	inst.mu.Unlock()

	page.mu.Lock()
	page.window["__oddaDocID"] = "doc-2"
	page.window["__oddaWrap"] = []any{
		map[string]any{"_id": "r2", "wrap": "atob", "type": "call", "ret": "a"},
		map[string]any{"_id": "r3", "wrap": "atob", "type": "call", "ret": "b"},
	}
	page.mu.Unlock()

	all, err := env.m.WrapDump(bid, 1, DumpOptions{AllNavigations: true})
	allRows := all.([]map[string]any)
	if err != nil || len(allRows) != 3 || allRows[0]["page_url"] != "http://h/login" {
		t.Fatalf("all_navigations wrap_dump = %v %v", all, err)
	}

	page.mu.Lock()
	page.window["__oddaWrap"] = append(page.window["__oddaWrap"].([]any),
		map[string]any{"_id": "r4", "wrap": "atob", "type": "call", "ret": "c"},
	)
	page.mu.Unlock()
	cur, err := env.m.WrapDump(bid, 1, DumpOptions{})
	if err != nil || len(cur.([]map[string]any)) != 3 || cur.([]map[string]any)[2]["ret"] != "c" {
		t.Fatalf("default wrap_dump after all_navigations must stay fresh: %v %v", cur, err)
	}
	tailed, err := env.m.WrapDump(bid, 1, DumpOptions{Tail: 1})
	if err != nil || len(tailed.([]map[string]any)) != 1 || tailed.([]map[string]any)[0]["ret"] != "c" {
		t.Fatalf("tail wrap_dump = %v %v", tailed, err)
	}
	sum, err := env.m.WrapDump(bid, 1, DumpOptions{AllNavigations: true, Summary: true})
	if err != nil || sum.(map[string]any)["total"] != 4 {
		t.Fatalf("summary wrap_dump = %v %v", sum, err)
	}

	calls := 0
	cdp.mu.Lock()
	cdp.responses = map[string]func(map[string]any) (map[string]any, error){
		"Debugger.getScriptSource": func(params map[string]any) (map[string]any, error) {
			if params["scriptId"] == "1" {
				return map[string]any{"scriptSource": "function fn1() { return 1; }"}, nil
			}
			return map[string]any{"scriptSource": "function fn2() { return 2; }"}, nil
		},
		"Profiler.takePreciseCoverage": func(map[string]any) (map[string]any, error) {
			calls++
			if calls == 1 {
				return map[string]any{"result": []any{
					map[string]any{"scriptId": "1", "url": "http://h/page1.js", "functions": []any{
						map[string]any{"functionName": "fn1", "ranges": []any{map[string]any{"startOffset": float64(0), "endOffset": float64(28), "count": float64(1)}}},
					}},
				}}, nil
			}
			return map[string]any{"result": []any{
				map[string]any{"scriptId": "2", "url": "http://h/page2.js", "functions": []any{
					map[string]any{"functionName": "fn2", "ranges": []any{map[string]any{"startOffset": float64(0), "endOffset": float64(28), "count": float64(1)}}},
				}},
			}}, nil
		},
	}
	cdp.mu.Unlock()
	if _, err := env.m.CoverageStart(bid, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := env.m.Navigate(bid, 1, "http://h/page2", time.Second, "load"); err != nil {
		t.Fatal(err)
	}
	stop, err := env.m.CoverageStop(bid, 1, dynamic.CoverageOptions{WithLines: true})
	if err != nil {
		t.Fatal(err)
	}
	scripts := stop["scripts"].([]any)
	if len(scripts) != 2 {
		t.Fatalf("pre-navigation drain must preserve page1.js across navigate: %v", stop)
	}
	p1Range := scripts[0].(map[string]any)["functions"].([]any)[0].(map[string]any)["ranges"].([]any)[0].(map[string]any)
	if p1Range["snippet"] == nil || p1Range["start_line"] != 0 {
		t.Fatalf("pre-nav cached source must resolve lines/snippets after navigate: %v", p1Range)
	}
}

func TestConcurrentToolCallsKeepInstanceConsistent(t *testing.T) {
	env, bid, _ := openPage(t)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 4 {
			case 0:
				_, _ = env.m.Eval(bid, 1, "1", 0)
			case 1:
				_, _ = env.m.PageSnapshot(bid, 1, nil, false, true)
			case 2:
				_, _ = env.m.OpenTab(bid, strPtr(""))
			case 3:
				_, _ = env.m.ListTabs(strPtr(bid))
			}
		}(i)
	}
	wg.Wait()
	rows, _ := env.m.ListTabs(strPtr(bid))
	if n := len(rows[0]["tabs"].([]map[string]any)); n != 5 {
		t.Fatalf("tabs = %d", n)
	}
}

func TestEvalDeadline(t *testing.T) {
	env, bid, page := openPage(t)
	page.mu.Lock()
	page.evalHook = func(ctx context.Context, expr string) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	page.mu.Unlock()
	_, err := env.m.Eval(bid, 1, "new Promise(() => {})", 1500*time.Millisecond)
	env.mustErr(t, "Timeout after 1.5s waiting for the expression to finish (it may still be running in the page)", err)
}

func TestFileChooserLifecycleAndTriggers(t *testing.T) {
	env, bid, page := openPage(t)

	_, err := env.m.PageUpload(bid, 1, "", []string{"/tmp/a.txt"}, time.Second)
	env.mustErr(t, "Tab 1 has no pending file chooser — pass ref to upload to a file input directly, or click the upload trigger first.", err)

	page.mu.Lock()
	page.fcOnClick = &fakeFileChooserSpec{id: "fc1", multiple: true, accept: "image/*"}
	page.mu.Unlock()
	r, err := env.m.PageClick(bid, 1, "e5", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	fc, ok := r["file_chooser"].(map[string]any)
	if !ok || r["status"] != "clicked" || r["ref"] != "e5" || fc["multiple"] != true || fc["accept"] != "image/*" {
		t.Fatalf("page_click = %v", r)
	}

	if v, err := env.m.Eval(bid, 1, "1 + 1", time.Second); err != nil || v != 2 {
		t.Fatalf("pending file chooser must be non-blocking: eval = %v %v", v, err)
	}

	r, err = env.m.PageUpload(bid, 1, "", []string{"/tmp/a.png", "/tmp/b.png"}, time.Second)
	if err != nil || r["status"] != "uploaded" || len(r["files"].([]string)) != 2 {
		t.Fatalf("page_upload = %v %v", r, err)
	}
	if _, hasRef := r["ref"]; hasRef {
		t.Fatalf("pending upload must not include ref: %v", r)
	}
	page.mu.Lock()
	uploads := append([]string{}, page.fcUploads...)
	page.mu.Unlock()
	if !reflectStrings(uploads, []string{"fc1:/tmp/a.png,/tmp/b.png"}) {
		t.Fatalf("fcUploads = %v", uploads)
	}

	_, err = env.m.PageUpload(bid, 1, "", []string{"/tmp/a.png"}, time.Second)
	env.mustErr(t, "Tab 1 has no pending file chooser — pass ref to upload to a file input directly, or click the upload trigger first.", err)

	page.mu.Lock()
	page.hitTarget = "button#upload"
	page.fcOnMouseClick = &fakeFileChooserSpec{id: "fc2", multiple: false}
	page.mu.Unlock()
	r, err = env.m.PageClickCoords(bid, 1, 50, 60)
	if err != nil {
		t.Fatal(err)
	}
	fc, ok = r["file_chooser"].(map[string]any)
	if !ok || r["status"] != "clicked" || fc["multiple"] != false {
		t.Fatalf("coord click = %v", r)
	}
	if _, hasAccept := fc["accept"]; hasAccept {
		t.Fatalf("empty accept must be omitted: %v", fc)
	}

	r, err = env.m.PageUpload(bid, 1, "", []string{}, time.Second)
	if err != nil || r["status"] != "cancelled" {
		t.Fatalf("cancel upload = %v %v", r, err)
	}
	page.mu.Lock()
	cancels := append([]string{}, page.fcCancels...)
	page.mu.Unlock()
	if !reflectStrings(cancels, []string{"fc2"}) {
		t.Fatalf("fcCancels = %v", cancels)
	}

	page.mu.Lock()
	page.fcOnEval = &fakeFileChooserSpec{id: "fc3", multiple: false, accept: ".pdf"}
	page.mu.Unlock()
	ev, err := env.m.Eval(bid, 1, "1 + 1", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	evMap, ok := ev.(map[string]any)
	if !ok || evMap["result"] != 2 {
		t.Fatalf("eval with file_chooser = %#v", ev)
	}
	fc, ok = evMap["file_chooser"].(map[string]any)
	if !ok || fc["multiple"] != false || fc["accept"] != ".pdf" {
		t.Fatalf("eval file_chooser = %#v", evMap)
	}

	page.mu.Lock()
	page.dialogOnEval = &fakeDialogSpec{typ: "confirm", message: "Upload?"}
	page.fcOnDialogAccept = &fakeFileChooserSpec{id: "fc4", multiple: true}
	page.mu.Unlock()
	if _, err := env.m.Eval(bid, 1, "ask()", time.Second); err != nil {
		t.Fatal(err)
	}
	dr, err := env.m.HandleDialog(bid, 1, "accept", nil)
	if err != nil {
		t.Fatal(err)
	}
	fc, ok = dr["file_chooser"].(map[string]any)
	if !ok || dr["handled"] != true || fc["multiple"] != true {
		t.Fatalf("dialog_handle = %v", dr)
	}
	if _, err := env.m.PageUpload(bid, 1, "", []string{"/tmp/c.txt"}, time.Second); err != nil {
		t.Fatal(err)
	}
	page.mu.Lock()
	uploads = append([]string{}, page.fcUploads...)
	page.mu.Unlock()
	if !reflectStrings(uploads, []string{"fc1:/tmp/a.png,/tmp/b.png", "fc4:/tmp/c.txt"}) {
		t.Fatalf("replacement upload = %v", uploads)
	}
}

func TestFileChooserErrorsAndNavigationClear(t *testing.T) {
	env, bid, page := openPage(t)

	page.mu.Lock()
	page.fcOnClick = &fakeFileChooserSpec{id: "fc1", multiple: false}
	page.mu.Unlock()
	if _, err := env.m.PageClick(bid, 1, "e1", time.Second); err != nil {
		t.Fatal(err)
	}

	page.mu.Lock()
	page.fcSetErr = errors.New("ENOENT: no such file")
	page.mu.Unlock()
	_, err := env.m.PageUpload(bid, 1, "", []string{"/nope"}, time.Second)
	env.mustErr(t, "Upload error: ENOENT: no such file", err)

	page.mu.Lock()
	page.fcSetErr = nil
	page.mu.Unlock()
	if _, err := env.m.PageUpload(bid, 1, "", []string{"/ok"}, time.Second); err != nil {
		t.Fatalf("recoverable error must keep pending chooser for retry: %v", err)
	}

	page.mu.Lock()
	page.fcOnClick = &fakeFileChooserSpec{id: "fc2", multiple: false}
	page.mu.Unlock()
	if _, err := env.m.PageClick(bid, 1, "e1", time.Second); err != nil {
		t.Fatal(err)
	}
	page.mu.Lock()
	page.fcSetErr = &driverError{Name: "DetachedFileChooserError", Message: "File chooser input is no longer connected to the DOM"}
	page.mu.Unlock()
	_, err = env.m.PageUpload(bid, 1, "", []string{"/ok"}, time.Second)
	env.mustErr(t, "The pending file chooser's file input is no longer in the DOM — click the upload trigger again or pass ref directly.", err)

	page.mu.Lock()
	page.fcSetErr = nil
	page.mu.Unlock()
	_, err = env.m.PageUpload(bid, 1, "", []string{"/ok"}, time.Second)
	env.mustErr(t, "Tab 1 has no pending file chooser — pass ref to upload to a file input directly, or click the upload trigger first.", err)

	page.mu.Lock()
	page.fcOnClick = &fakeFileChooserSpec{id: "fc3", multiple: false}
	page.mu.Unlock()
	if _, err := env.m.PageClick(bid, 1, "e1", time.Second); err != nil {
		t.Fatal(err)
	}
	page.emit("framenavigated", map[string]any{"url": "https://sub.test/", "parentFrame": map[string]any{"url": "https://main.test/"}})
	page.emit("framenavigated", map[string]any{"url": "https://next.test/", "parentFrame": nil})
	_, err = env.m.PageUpload(bid, 1, "", []string{"/ok"}, time.Second)
	env.mustErr(t, "Tab 1 has no pending file chooser — pass ref to upload to a file input directly, or click the upload trigger first.", err)

	page.mu.Lock()
	page.fcOnClick = &fakeFileChooserSpec{id: "fc4", multiple: false}
	page.fcCancelErr = errors.New("driver broken")
	page.mu.Unlock()
	if _, err := env.m.PageClick(bid, 1, "e1", time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := env.m.PageUpload(bid, 1, "", []string{}, time.Second); err == nil || err.Error() != "driver broken" {
		t.Fatalf("unexpected cancel error must propagate, got %v", err)
	}

	page.mu.Lock()
	page.fcCancelErr = nil
	page.dialogOnCancel = &fakeDialogSpec{typ: "alert", message: "Cancelled!"}
	page.mu.Unlock()
	r, err := env.m.PageUpload(bid, 1, "", []string{}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if dlg, ok := r["dialog"].(map[string]any); !ok || dlg["message"] != "Cancelled!" {
		t.Fatalf("cancel opening dialog must return dialog note: %v", r)
	}
}
