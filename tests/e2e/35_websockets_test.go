package e2e

// See ADR-0041.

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
	Type           string  `json:"type"`
	Code           float64 `json:"code"`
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
