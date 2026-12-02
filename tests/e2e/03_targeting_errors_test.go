package e2e

import (
	"regexp"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0030.
func TestNavigateErrorsOnUnknownBrowserID(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, _ := h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("navigate", map[string]any{"browser_id": "zzzzz", "tab_id": 1, "url": "http://x"})
	if err != "Browser zzzzz not found." {
		t.Fatalf("err = %q", err)
	}
	if !regexp.MustCompile(`^[a-z]{5}$`).MatchString(bid) {
		t.Fatalf("browser_id = %q", bid)
	}
}

func TestNavigateErrorsOnUnknownTabID(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, _ := h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("navigate", map[string]any{"browser_id": bid, "tab_id": 9999, "url": "http://x"})
	if err != "Tab 9999 not found in browser "+bid+"." {
		t.Fatalf("err = %q", err)
	}
}

func TestEvalErrorsOnUnknownTabID(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, _ := h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("eval", map[string]any{"browser_id": bid, "tab_id": 9999, "js": "1"})
	if err != "Tab 9999 not found in browser "+bid+"." {
		t.Fatalf("err = %q", err)
	}
}

func TestScreenshotErrorsOnUnknownBrowserID(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("screenshot", map[string]any{"browser_id": "zzzzz", "tab_id": 1})
	if err != "Browser zzzzz not found." {
		t.Fatalf("err = %q", err)
	}
}

func TestTabsOpenErrorsOnUnknownBrowserID(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("tabs_open", map[string]any{"browser_id": "zzzzz"})
	if err != "Browser zzzzz not found." {
		t.Fatalf("err = %q", err)
	}
}

func TestTabsCloseErrorsOnUnknownTabID(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	bid, _ := h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("tabs_close", map[string]any{"browser_id": bid, "tab_id": 9999})
	if err != "Tab 9999 not found in browser "+bid+"." {
		t.Fatalf("err = %q", err)
	}
}

func TestEventListenersErrorsOnUnknownBrowserID(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"index.html"}, "")
	h.OpenBrowser(fx.Base() + "/")
	err := h.CallErr("event_listeners", map[string]any{"browser_id": "zzzzz", "tab_id": 1})
	if err != "Browser zzzzz not found." {
		t.Fatalf("err = %q", err)
	}
}
