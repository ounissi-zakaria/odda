package e2e

// See ADR-0050.

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

const dnsFailure = "Name or service not known"

func deadPage(markerHost string) string {
	return "<!doctype html><html><head>" +
		"<script src=\"https://" + markerHost + "/b.js\"></script>" +
		"</head><body>test34</body></html>"
}

func TestHTTPSDNSFailureConnectLandsErrorFlow(t *testing.T) {
	t.Parallel()
	host := "t34-https-dead.invalid"
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, deadPage(host))
	bid, tid := h.OpenBrowser()
	h.Navigate(bid, tid, fx.Base())

	flow := h.WaitFlow(host)
	if flow["status_code"] != nil || !strings.Contains(asStr(flow["error"]), dnsFailure) {
		t.Fatalf("flow %v", flow)
	}
	if flow["browser_id"] != bid || flow["method"] != "CONNECT" || flow["scheme"] != "https" || flow["host"] != host || flow["port"] != float64(443) {
		t.Fatalf("flow %v", flow)
	}

	flowID := asStr(flow["id"])
	request := flowFile(t, h, flowID, "request")
	if !strings.HasPrefix(string(request), "CONNECT "+host+":443 HTTP/1.1\r\n") {
		t.Fatalf("request file %q", request)
	}
	var meta map[string]any
	if err := json.Unmarshal(flowFile(t, h, flowID, "meta.json"), &meta); err != nil {
		t.Fatalf("meta.json: %v", err)
	}
	if meta["scheme"] != "https" || meta["host"] != host || meta["port"] != float64(443) || len(meta) != 3 {
		t.Fatalf("meta %v", meta)
	}
	if err := flowText(t, h, flowID, "error"); !strings.Contains(err, dnsFailure) {
		t.Fatalf("error file %q", err)
	}

	if n := len(h.FlowsWith(host)); n != 1 {
		t.Fatalf("%d flows for %s", n, host)
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestHTTPSConnectRefusedErrorIsDistinguishable(t *testing.T) {
	t.Parallel()
	h := Start(t)
	e2efix.Curl(t, "https://127.0.0.1:1/x.js", h.ProxyURL(), "-o", "/dev/null", "-k", "-w", "%{http_code}")

	flow := h.WaitFlow("127.0.0.1:1")
	if flow["status_code"] != nil || !strings.Contains(asStr(flow["error"]), "Connect call failed") {
		t.Fatalf("flow %v", flow)
	}
	if strings.Contains(asStr(flow["error"]), dnsFailure) || flow["scheme"] != "https" {
		t.Fatalf("flow %v", flow)
	}
}

const ruleDangling = `const DNS = compile_pattern("Name or service not known");

RULES = [{
  id: "user.test34-dangling",
  severity: "medium",
  title: "test34 dangling host over https",
  scan(view) {
    const record = view.record;
    if (!view.is_browser) return [];
    const error = record.error || "";
    if (!DNS.search(error)) return [];
    const host = record.host || "?";
    return [{
      rule_id: "user.test34-dangling",
      flow_id: String(record.id),
      severity: "medium",
      title: "test34 dangling host over https",
      evidence: [{where: "request", offset: 0, detail: "CONNECT https://" + host + " failed: " + error}],
    }];
  },
}];
`

func TestRequestSideRuleFiresOnHTTPSErrorFlow(t *testing.T) {
	t.Parallel()
	host := "t34-rule-dead.invalid"
	h := Start(t)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, deadPage(host))
	h.Call("rule_install", map[string]any{"name": "test34-dangling", "source": ruleDangling})
	bid, tid := h.OpenBrowser()
	h.Navigate(bid, tid, fx.Base())

	flow := h.WaitFlow(host)
	finding := h.WaitFinding(asStr(flow["id"]))
	if finding["rule_id"] != "user.test34-dangling" || finding["severity"] != "medium" {
		t.Fatalf("finding %v", finding)
	}
	if detail := asStr(asMap(asList(finding["evidence"])[0])["detail"]); !strings.Contains(detail, host) {
		t.Fatalf("evidence %v", finding["evidence"])
	}
	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestSuccessfulConnectWritesNoExtraFlow(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	r := e2efix.Curl(t, dyn.TLSBase()+"/a?body=t34-ok&status=200&marker=t34-tunnel-ok", h.ProxyURL(), "-o", "/dev/null", "-k", "-w", "%{http_code}")
	if r.Stdout != "200" {
		t.Fatalf("curl: %q %q", r.Stdout, r.Stderr)
	}

	flow := h.WaitFlow("t34-tunnel-ok")
	if flow["method"] != "GET" || flow["status_code"] != float64(200) {
		t.Fatalf("flow %v", flow)
	}
	for _, rec := range h.FlowsWith("127.0.0.1:" + strconv.Itoa(dyn.Port)) {
		if rec["method"] == "CONNECT" {
			t.Fatalf("tunnel record leaked: %v", rec)
		}
	}
}

func TestCleartextHTTPDNSFailureUnchanged(t *testing.T) {
	t.Parallel()
	h := Start(t)
	e2efix.Curl(t, "http://t34-plain-dead.invalid/a.js?marker=t34-plain", h.ProxyURL(), "-o", "/dev/null", "-w", "%{http_code}")

	flow := h.WaitFlow("t34-plain")
	if flow["status_code"] != nil || !strings.Contains(asStr(flow["error"]), dnsFailure) {
		t.Fatalf("flow %v", flow)
	}
	if flow["method"] != "GET" || flow["scheme"] != "http" {
		t.Fatalf("flow %v", flow)
	}
	if n := len(h.FlowsWith("t34-plain-dead.invalid")); n != 1 {
		t.Fatalf("%d flows", n)
	}
}

func TestBenignConnectCancelWritesNoFlow(t *testing.T) {
	t.Parallel()
	h := Start(t)
	proxy := h.ProxyURL()
	host := "10.255.255.1"

	before := h.FlowCount()
	port, err := strconv.Atoi(proxy[strings.LastIndex(proxy, ":")+1:])
	if err != nil {
		t.Fatalf("proxy_url %q", proxy)
	}
	s, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	s.Write([]byte("CONNECT " + host + ":443 HTTP/1.1\r\nHost: " + host + ":443\r\n\r\n"))
	time.Sleep(400 * time.Millisecond)
	s.Close()

	time.Sleep(3 * time.Second)
	if flows := h.FlowsWith(host); len(flows) != 0 {
		t.Fatalf("cancelled CONNECT recorded: %v", flows)
	}
	if h.FlowCount() != before {
		t.Fatalf("flow count %d -> %d", before, h.FlowCount())
	}
	if _, err := os.Stat(filepath.Join(h.DataDir, "flows")); err == nil {
		entries, _ := os.ReadDir(filepath.Join(h.DataDir, "flows"))
		for _, e := range entries {
			if strings.Contains(e.Name(), host) {
				t.Fatalf("flow dir for cancelled CONNECT: %s", e.Name())
			}
		}
	}
}
