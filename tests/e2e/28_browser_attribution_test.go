package e2e

// See ADR-0050.

import (
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestTwoBrowsersAttributeToOwnTokens(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "hi")
	b1, t1 := h.OpenBrowser()
	b2, t2 := h.OpenBrowser()
	if b1 == b2 {
		t.Fatalf("two browsers share id %q", b1)
	}

	h.Navigate(b1, t1, fx.Base()+"/?marker=alpha-one")
	h.Navigate(b2, t2, fx.Base()+"/?marker=beta-two")
	r1 := h.WaitFlow("alpha-one")
	r2 := h.WaitFlow("beta-two")
	if r1["browser_id"] != b1 || r2["browser_id"] != b2 {
		t.Fatalf("attribution %v / %v", r1["browser_id"], r2["browser_id"])
	}
	h.Call("browser_close", map[string]any{"browser_id": b1})
	h.Call("browser_close", map[string]any{"browser_id": b2})
}

func TestHTTPSFlowsAttributeViaListener(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	bid, tid := h.OpenBrowser()
	h.Navigate(bid, tid, dyn.TLSBase()+"/?marker=https-attr")
	flow := h.WaitFlow("https-attr")
	if flow["browser_id"] != bid {
		t.Fatalf("https flow attributed to %v", flow["browser_id"])
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestNonBrowserTrafficAttributesToNull(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, "hi")
	proxy := h.ProxyURL()
	if !strings.HasPrefix(proxy, "http://127.0.0.1:") {
		t.Fatalf("proxy_url %q", proxy)
	}

	r := e2efix.Curl(t, fx.Base()+"/?marker=curl-only", proxy)
	if !strings.Contains(r.Stdout, "curl-only") && r.ExitCode != 0 {
		t.Fatalf("curl: %q %q", r.Stdout, r.Stderr)
	}

	flow := h.WaitFlow("curl-only")
	if flow["browser_id"] != nil {
		t.Fatalf("curl flow attributed to %v", flow["browser_id"])
	}
}

func TestNoSeedHostFlowsAreEverRecorded(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.OpenBrowser()
	if flows := h.FlowsWith("odda-seed.invalid"); len(flows) != 0 {
		t.Fatalf("seed-host flows recorded: %v", flows)
	}
}
