package e2e

// See ADR-0041, ADR-0061.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

const wsPageBody = `<!doctype html><html><body><script>
const ws = new WebSocket("{ws_url}");
ws.binaryType = "arraybuffer";
let seen = 0;
ws.onmessage = (e) => {
  seen += 1;
  if (seen === 2) {
    ws.send("c2s-ping");
    ws.send(new Uint8Array([0x00, 0x63, 0x6c, 0x61, 0xff, 0xfe]));
  }
  if (seen === 4) {
    ws.close(1000, "done");
  }
};
ws.onclose = () => { window.__wsDone = true; };
</script></body></html>`

const (
	serverHelloText  = "s2c-hello"
	serverHelloBytes = "\u0083\u00a4kind\u0000\u0001\u00fe\u00ffs2c-binary\u00ff"
	clientBytes      = "\u0000cla\u00ff\u00fe"
	wsCloseTimeout   = 10 * time.Second
)

type wsLine struct {
	From           string  `json:"from"`
	Opcode         string  `json:"opcode"`
	Content        string  `json:"content"`
	TS             float64 `json:"ts"`
	Injected       *bool   `json:"injected"`
	Type           string  `json:"type"`
	Code           float64 `json:"code"`
	Reason         string  `json:"reason"`
	ClosedByClient bool    `json:"closed_by_client"`
}

func waitWSClose(t *testing.T, h *Harness, flowID string) []wsLine {
	t.Helper()
	path := filepath.Join(h.DataDir, "flows", flowID, "ws.jsonl")
	deadline := time.Now().Add(wsCloseTimeout)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			var lines []wsLine
			closed := false
			for _, raw := range strings.Split(string(data), "\n") {
				if raw == "" {
					continue
				}
				var l wsLine
				if err := json.Unmarshal([]byte(raw), &l); err != nil {
					t.Fatalf("ws.jsonl line %q: %v", raw, err)
				}
				lines = append(lines, l)
				if l.Type == "close" {
					closed = true
				}
			}
			if closed {
				return lines
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no close record in %s after %s", path, wsCloseTimeout)
	return nil
}

func wsKey(l wsLine) string { return l.Opcode + " " + l.Content }

func runWSLeg(t *testing.T, h *Harness, body, marker string) {
	t.Helper()
	fx := e2efix.FixtureSite(t, []string{"index.html"}, body)
	bid, tid := h.OpenBrowser(fx.Base() + "/")
	h.WaitFor(bid, tid, "window.__wsDone === true")

	rec := h.WaitFlow(marker)
	if rec["status_code"] != float64(101) || rec["ws"] != true || rec["error"] != nil {
		t.Fatalf("flow %v", rec)
	}

	lines := waitWSClose(t, h, asStr(rec["id"]))

	var clients, servers []wsLine
	for _, l := range lines {
		switch l.From {
		case "client":
			clients = append(clients, l)
		case "server":
			servers = append(servers, l)
		}
	}
	if len(servers) < 2 || wsKey(servers[0]) != "text "+serverHelloText || wsKey(servers[1]) != "binary "+serverHelloBytes {
		t.Fatalf("server hello %v", servers)
	}
	var rest []string
	for _, l := range servers[2:] {
		rest = append(rest, wsKey(l))
	}
	if len(rest) != 2 || rest[0] != "text c2s-ping" || rest[1] != "binary "+clientBytes {
		t.Fatalf("server echo %v", rest)
	}
	var sent []string
	for _, l := range clients {
		sent = append(sent, wsKey(l))
	}
	if len(sent) != 2 || sent[0] != "text c2s-ping" || sent[1] != "binary "+clientBytes {
		t.Fatalf("client frames %v", sent)
	}
	for _, l := range lines[:len(lines)-1] {
		if !(l.TS > 0) {
			t.Fatalf("message line without timestamp: %+v", l)
		}
	}
	closeLine := lines[len(lines)-1]
	if closeLine.Type != "close" || closeLine.Code != 1000 || !closeLine.ClosedByClient {
		t.Fatalf("close record %+v", closeLine)
	}

	h.Call("browser_close", map[string]any{"browser_id": bid})
}

func TestWSSCapture(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := e2efix.DynServer(t)
	body := strings.Replace(wsPageBody, "{ws_url}", "wss://127.0.0.1:"+strconv.Itoa(srv.Port)+"/ws?marker-ws-e2e-wss=1", 1)
	runWSLeg(t, h, body, "marker-ws-e2e-wss")
}

func TestWSPlainCapture(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := e2efix.WSEchoPlain(t)
	body := strings.Replace(wsPageBody, "{ws_url}", "ws://127.0.0.1:"+strconv.Itoa(srv.Port)+"/ws?marker-ws-e2e-plain=1", 1)
	runWSLeg(t, h, body, "marker-ws-e2e-plain")
}

const wsKeepOpenPageBody = `<!doctype html><html><body><script>
window.__msgs = [];
window.__closed = null;
const ws = new WebSocket("{ws_url}");
ws.binaryType = "arraybuffer";
ws.onmessage = (e) => {
  if (typeof e.data === "string") {
    window.__msgs.push({opcode: "text", data: e.data});
  } else {
    window.__msgs.push({opcode: "binary", data: Array.from(new Uint8Array(e.data))});
  }
  if (window.__msgs.length === 2) {
    ws.send("from-browser");
  }
};
ws.onclose = (e) => { window.__closed = {code: e.code, reason: e.reason}; };
</script></body></html>`

func waitWSList(t *testing.T, h *Harness, want int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(wsCloseTimeout)
	for time.Now().Before(deadline) {
		raw := asList(h.Call("ws_list", map[string]any{}))
		if len(raw) == want {
			out := make([]map[string]any, len(raw))
			for i, item := range raw {
				out[i] = asMap(item)
			}
			return out
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("ws_list never reached %d entries: %v", want, h.Call("ws_list", map[string]any{}))
	return nil
}

func waitWSLineCount(t *testing.T, path string, want int) []wsLine {
	t.Helper()
	deadline := time.Now().Add(wsCloseTimeout)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			var lines []wsLine
			for _, raw := range strings.Split(string(data), "\n") {
				if raw == "" {
					continue
				}
				var l wsLine
				if err := json.Unmarshal([]byte(raw), &l); err != nil {
					t.Fatalf("ws.jsonl line %q: %v", raw, err)
				}
				lines = append(lines, l)
			}
			if len(lines) >= want {
				return lines
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("expected at least %d lines in %s", want, path)
	return nil
}

func TestWSInjectIntoProxiedBrowserSocket(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := e2efix.DynServer(t)
	wsURL := "wss://127.0.0.1:" + strconv.Itoa(srv.Port) + "/ws?marker-ws-inject=1"
	body := strings.Replace(wsKeepOpenPageBody, "{ws_url}", wsURL, 1)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, body)

	bid, tid := h.OpenBrowser(fx.Base() + "/")
	defer h.Call("browser_close", map[string]any{"browser_id": bid})
	h.WaitFor(bid, tid, "window.__msgs.length >= 3")

	list := waitWSList(t, h, 1)
	if list[0]["kind"] != "proxied" || list[0]["browser_id"] != bid || list[0]["url"] != wsURL {
		t.Fatalf("ws_list %v", list)
	}
	flowID := asStr(list[0]["flow_id"])
	wsFile := asStr(list[0]["ws_file"])

	binFile := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(binFile, []byte{0xde, 0xad, 0xbe, 0xef}, 0o644); err != nil {
		t.Fatal(err)
	}

	r1 := asMap(h.Call("ws_send", map[string]any{"flow_id": flowID, "content": "from-agent"}))
	if r1["flow_id"] != flowID || r1["opcode"] != "text" || r1["bytes"] != float64(10) || r1["ws_file"] != wsFile {
		t.Fatalf("ws_send text %v", r1)
	}
	r2 := asMap(h.Call("ws_send", map[string]any{"flow_id": flowID, "opcode": "binary", "content": "\u0000ab\u00ff"}))
	if r2["opcode"] != "binary" || r2["bytes"] != float64(4) {
		t.Fatalf("ws_send inline binary %v", r2)
	}
	r3 := asMap(h.Call("ws_send", map[string]any{"flow_id": flowID, "opcode": "binary", "file": binFile}))
	if r3["opcode"] != "binary" || r3["bytes"] != float64(4) {
		t.Fatalf("ws_send file binary %v", r3)
	}

	h.WaitFor(bid, tid, "window.__msgs.length >= 6")

	closeRes := asMap(h.Call("ws_close", map[string]any{"flow_id": flowID, "code": 4001, "reason": "agent-cut"}))
	if closeRes["code"] != float64(4001) || closeRes["reason"] != "agent-cut" || closeRes["ws_file"] != wsFile {
		t.Fatalf("ws_close %v", closeRes)
	}
	waitWSList(t, h, 0)
	h.WaitFor(bid, tid, "window.__closed !== null && window.__closed.code === 4001 && window.__closed.reason === 'agent-cut'")

	lines := waitWSClose(t, h, flowID)
	var browserFound, agentText, agentInlineBin, agentFileBin bool
	for _, l := range lines {
		if l.From == "client" && l.Content == "from-browser" {
			if l.Injected != nil {
				t.Fatalf("browser message must not carry injected: %+v", l)
			}
			browserFound = true
		}
		if l.From == "client" && l.Opcode == "text" && l.Content == "from-agent" && l.Injected != nil && *l.Injected {
			agentText = true
		}
		if l.From == "client" && l.Opcode == "binary" && l.Content == "\u0000ab\u00ff" && l.Injected != nil && *l.Injected {
			agentInlineBin = true
		}
		if l.From == "client" && l.Opcode == "binary" && l.Content == "\u00de\u00ad\u00be\u00ef" && l.Injected != nil && *l.Injected {
			agentFileBin = true
		}
		if l.From == "server" && l.Injected != nil {
			t.Fatalf("server message must not carry injected: %+v", l)
		}
	}
	if !browserFound || !agentText || !agentInlineBin || !agentFileBin {
		t.Fatalf("missing expected lines: browser=%v text=%v inlineBin=%v fileBin=%v lines=%+v", browserFound, agentText, agentInlineBin, agentFileBin, lines)
	}
	last := lines[len(lines)-1]
	if last.Type != "close" || last.Code != 4001 || last.Reason != "agent-cut" || !last.ClosedByClient {
		t.Fatalf("close line %+v", last)
	}
}

func TestWSDirectViaRequestCloneAndSend(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := e2efix.DynServer(t)
	wsURL := "wss://127.0.0.1:" + strconv.Itoa(srv.Port) + "/ws?marker-ws-clone=1"
	body := strings.Replace(wsPageBody, "{ws_url}", wsURL, 1)
	fx := e2efix.FixtureSite(t, []string{"index.html"}, body)

	bid, tid := h.OpenBrowser(fx.Base() + "/")
	h.WaitFor(bid, tid, "window.__wsDone === true")
	h.Call("browser_close", map[string]any{"browser_id": bid})

	orig := h.WaitFlow("marker-ws-clone")
	origID := asStr(orig["id"])
	waitWSClose(t, h, origID)
	waitWSList(t, h, 0)

	h.Call("request_clone", map[string]any{"flow_id": origID, "name": "ws-replay"})
	sent := asMap(h.Call("request_send", map[string]any{"name": "ws-replay", "insecure": true}))
	if sent["status_code"] != float64(101) || sent["ws"] != true || sent["browser_id"] != nil || sent["error"] != nil {
		t.Fatalf("request_send ws %v", sent)
	}
	directID := asStr(sent["id"])

	list := waitWSList(t, h, 1)
	if list[0]["flow_id"] != directID || list[0]["kind"] != "direct" || list[0]["browser_id"] != nil || list[0]["url"] != wsURL {
		t.Fatalf("ws_list direct %v", list)
	}
	wsFile := asStr(list[0]["ws_file"])
	waitWSLineCount(t, wsFile, 2)

	h.Call("ws_send", map[string]any{"flow_id": directID, "content": "direct-probe"})
	lines := waitWSLineCount(t, wsFile, 4)
	var sawInjected, sawEcho bool
	for _, l := range lines {
		if l.From == "client" && l.Content == "direct-probe" && l.Injected != nil && *l.Injected {
			sawInjected = true
		}
		if l.From == "server" && l.Content == "direct-probe" {
			sawEcho = true
		}
	}
	if !sawInjected || !sawEcho {
		t.Fatalf("direct sidecar %+v", lines)
	}

	h.Call("ws_close", map[string]any{"flow_id": directID})
	waitWSList(t, h, 0)
	closed := waitWSClose(t, h, directID)
	last := closed[len(closed)-1]
	if last.Type != "close" || last.Code != 1000 || !last.ClosedByClient {
		t.Fatalf("direct close %+v", last)
	}
}

func TestWSDirectSealsOnSessionShutdown(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := e2efix.WSEchoPlain(t)
	h.Call("request_new", map[string]any{"name": "ws-plain", "host": "127.0.0.1", "protocol": "http", "port": srv.Port})
	reqPath := filepath.Join(h.DataDir, "requests", "ws-plain", "request")
	raw := "GET /ws?direct=shutdown HTTP/1.1\r\nHost: 127.0.0.1:" + strconv.Itoa(srv.Port) + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if err := os.WriteFile(reqPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	sent := asMap(h.Call("request_send", map[string]any{"name": "ws-plain"}))
	if sent["status_code"] != float64(101) || sent["ws"] != true {
		t.Fatalf("request_send %v", sent)
	}
	flowID := asStr(sent["id"])
	waitWSLineCount(t, filepath.Join(h.DataDir, "flows", flowID, "ws.jsonl"), 2)

	h.Shutdown()
	lines := waitWSClose(t, h, flowID)
	if lines[len(lines)-1].Type != "close" {
		t.Fatalf("expected close record on shutdown: %+v", lines)
	}
}

func TestWSToolValidationErrors(t *testing.T) {
	t.Parallel()
	h := Start(t)
	if err := h.CallErr("ws_send", map[string]any{"flow_id": "00001"}); !strings.Contains(err, "Provide content") {
		t.Fatalf("missing payload: %q", err)
	}
	if err := h.CallErr("ws_send", map[string]any{"flow_id": "00001", "content": "a", "file": "/tmp/x"}); !strings.Contains(err, "not both") {
		t.Fatalf("both payload: %q", err)
	}
	if err := h.CallErr("ws_send", map[string]any{"flow_id": "00001", "content": "a", "opcode": "ping"}); !strings.Contains(err, "opcode must be") {
		t.Fatalf("bad opcode: %q", err)
	}
	if err := h.CallErr("ws_send", map[string]any{"flow_id": "00001", "content": "\u0100", "opcode": "binary"}); !strings.Contains(err, "latin-1") {
		t.Fatalf("non-latin1: %q", err)
	}
	if err := h.CallErr("ws_send", map[string]any{"flow_id": "99999", "content": "hi"}); !strings.Contains(err, "not open") {
		t.Fatalf("unknown flow: %q", err)
	}
	if err := h.CallErr("ws_close", map[string]any{"flow_id": "99999"}); !strings.Contains(err, "not open") {
		t.Fatalf("close unknown flow: %q", err)
	}
	if err := h.CallErr("ws_close", map[string]any{"flow_id": "99999", "code": 1005}); !strings.Contains(err, "invalid WebSocket close code") {
		t.Fatalf("close bad code: %q", err)
	}
}
