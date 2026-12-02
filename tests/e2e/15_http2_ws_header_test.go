package e2e

// See ADR-0012.

import (
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestWSPaddedH2HeaderDoesNot502(t *testing.T) {
	t.Parallel()
	h := Start(t)
	cert, key := e2efix.SelfSignedCert(t)
	srv := e2efix.WSHeaderH2Server(t, cert, key)
	proxy := h.ProxyURL()

	r := e2efix.Curl(t, srv.TLSBase()+"/?marker=ws-header-curl", proxy, "--http2", "-o", "/dev/null", "-w", "curl_status=%{http_code}")
	if !strings.HasSuffix(strings.TrimSpace(r.Stdout), "curl_status=200") {
		t.Fatalf("curl through proxy failed: %q %q", r.Stdout, r.Stderr)
	}

	rec := h.WaitFlow("ws-header-curl")
	if rec["status_code"] != float64(200) || rec["error"] != nil {
		t.Fatalf("curl flow %v", rec)
	}
	if got := flowText(t, h, asStr(rec["id"]), "response_headers"); !strings.Contains(got, "x-bad-header:  IE=Edge\r\n") {
		t.Fatalf("padded header not captured verbatim: %q", got)
	}

	bid, tid := h.OpenBrowser()
	nav := h.Navigate(bid, tid, srv.TLSBase()+"/?marker=ws-header-browser")
	if !strings.HasPrefix(asStr(nav["status"]), "Navigated to: ") {
		t.Fatalf("navigate: %v", nav)
	}

	rec = h.WaitFlow("ws-header-browser")
	if rec["status_code"] != float64(200) || rec["error"] != nil {
		t.Fatalf("browser flow %v", rec)
	}

	h.Call("browser_close", map[string]any{"browser_id": bid})
}
