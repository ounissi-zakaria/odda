package request

// See ADR-0061.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/testfix"
	"github.com/ounissi-zakaria/odda/internal/ws"
)

func wsUpgradeBytes(host string, port int, path string) []byte {
	return []byte(fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Extensions: permessage-deflate; client_max_window_bits\r\n\r\n",
		path, host, port,
	))
}

func readWSJSONL(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad ws.jsonl line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func waitWSCount(t *testing.T, path string, want int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		lines := readWSJSONL(t, path)
		if len(lines) >= want {
			return lines
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected %d lines in %s, got %v", want, path, readWSJSONL(t, path))
	return nil
}

func TestSendUpgradesWebSocketAndStreams(t *testing.T) {
	plain := testfix.WSEchoPlain(t)
	dyn := testfix.DynServer(t)
	cases := []struct {
		name   string
		scheme string
		port   int
		wsPref string
	}{
		{"plain", "http", plain.Port, "ws://127.0.0.1:" + strconv.Itoa(plain.Port) + "/ws?direct=plain"},
		{"tls", "https", dyn.Port, "wss://127.0.0.1:" + strconv.Itoa(dyn.Port) + "/ws?direct=tls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWriter(t)
			reg := ws.New(w)
			t.Cleanup(reg.Close)

			port := tc.port
			if _, err := New(w, "wsreq", "127.0.0.1", tc.scheme, &port, crlf, false); err != nil {
				t.Fatal(err)
			}
			writeRequest(t, w, "wsreq", wsUpgradeBytes("127.0.0.1", port, "/ws?direct="+tc.name))

			res, err := Send(w, "wsreq", SendOptions{Timeout: 5, Insecure: true, WS: reg})
			if err != nil {
				t.Fatal(err)
			}
			if res["status_code"] != 101 || res["ws"] != true || res["browser_id"] != nil || res["error"] != nil {
				t.Fatalf("send result %v", res)
			}
			flowID := res["id"].(string)

			list := reg.List()
			if len(list) != 1 || list[0]["flow_id"] != flowID || list[0]["kind"] != ws.KindDirect || list[0]["browser_id"] != nil || list[0]["url"] != tc.wsPref {
				t.Fatalf("ws list %v", list)
			}

			wsFile := w.WSFilePath(flowID)
			waitWSCount(t, wsFile, 2)

			ctx := context.Background()
			if _, err := reg.Send(ctx, flowID, "text", []byte("direct-hello")); err != nil {
				t.Fatal(err)
			}
			binPayload := []byte{0x00, 0x6f, 0x64, 0xff}
			if _, err := reg.Send(ctx, flowID, "binary", binPayload); err != nil {
				t.Fatal(err)
			}

			lines := waitWSCount(t, wsFile, 6)
			if lines[0]["from"] != "server" || lines[0]["content"] != "s2c-hello" {
				t.Fatalf("first server msg %v", lines[0])
			}
			var sawText, sawBin, sawTextEcho, sawBinEcho bool
			for _, l := range lines {
				if l["from"] == "client" && l["opcode"] == "text" && l["content"] == "direct-hello" && l["injected"] == true {
					sawText = true
				}
				if l["from"] == "client" && l["opcode"] == "binary" && l["content"] == flowstore.Latin1Decode(binPayload) && l["injected"] == true {
					sawBin = true
				}
				if l["from"] == "server" && l["opcode"] == "text" && l["content"] == "direct-hello" {
					sawTextEcho = true
				}
				if l["from"] == "server" && l["opcode"] == "binary" && l["content"] == flowstore.Latin1Decode(binPayload) {
					sawBinEcho = true
				}
			}
			if !sawText || !sawBin || !sawTextEcho || !sawBinEcho {
				t.Fatalf("unexpected sidecar lines: %v", lines)
			}

			if _, err := reg.CloseSocket(ctx, flowID, 1000, "done"); err != nil {
				t.Fatal(err)
			}
			if len(reg.List()) != 0 {
				t.Fatalf("expected empty list after close, got %v", reg.List())
			}
			lines = readWSJSONL(t, wsFile)
			last := lines[len(lines)-1]
			if last["type"] != "close" || last["code"] != float64(1000) || last["reason"] != "done" || last["closed_by_client"] != true {
				t.Fatalf("close line %v", last)
			}
		})
	}
}

func TestSendNonWebSocket101DoesNotUpgradeOrHang(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				for {
					line, err := br.ReadString('\n')
					if err != nil || line == "\r\n" {
						break
					}
				}
				_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: h2c\r\n\r\n"))
				time.Sleep(5 * time.Second)
			}(c)
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	w := newWriter(t)
	reg := ws.New(w)
	t.Cleanup(reg.Close)

	if _, err := New(w, "h2creq", "127.0.0.1", "http", &port, crlf, false); err != nil {
		t.Fatal(err)
	}
	writeRequest(t, w, "h2creq", []byte(fmt.Sprintf("GET / HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: Upgrade\r\nUpgrade: h2c\r\n\r\n", port)))

	res, err := Send(w, "h2creq", SendOptions{Timeout: 2, WS: reg})
	if err != nil {
		t.Fatal(err)
	}
	if res["status_code"] != 101 || res["error"] != nil {
		t.Fatalf("result %v", res)
	}
	if _, hasWS := res["ws"]; hasWS {
		t.Fatalf("non-WS 101 should not set ws:true: %v", res)
	}
	if len(reg.List()) != 0 {
		t.Fatalf("non-WS 101 should not register live socket: %v", reg.List())
	}
}

func TestSendRepeatAndMultiNameDoNotUpgradeWebSocket(t *testing.T) {
	plain := testfix.WSEchoPlain(t)
	w := newWriter(t)
	reg := ws.New(w)
	t.Cleanup(reg.Close)

	port := plain.Port
	if _, err := New(w, "wsr", "127.0.0.1", "http", &port, crlf, false); err != nil {
		t.Fatal(err)
	}
	writeRequest(t, w, "wsr", wsUpgradeBytes("127.0.0.1", port, "/ws?mode=repeat"))

	rep, err := SendRepeat(w, "wsr", 2, SendOptions{Timeout: 5, WS: reg})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep) != 2 {
		t.Fatalf("repeat %v", rep)
	}
	for _, item := range rep {
		m := rec(t, item)
		if m["status_code"] != 101 {
			t.Fatalf("repeat item %v", m)
		}
		if _, hasWS := m["ws"]; hasWS {
			t.Fatalf("repeat should not upgrade ws: %v", m)
		}
	}
	if len(reg.List()) != 0 {
		t.Fatalf("repeat should not leave live sockets: %v", reg.List())
	}

	if _, err := New(w, "wsr2", "127.0.0.1", "http", &port, crlf, false); err != nil {
		t.Fatal(err)
	}
	writeRequest(t, w, "wsr2", wsUpgradeBytes("127.0.0.1", port, "/ws?mode=multi"))
	multi, err := SendMultiName(w, []string{"wsr", "wsr2"}, SendOptions{Timeout: 2, WS: reg}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(multi) != 2 {
		t.Fatalf("multi %v", multi)
	}
	first := rec(t, multi[0])
	if first["status_code"] != 101 {
		t.Fatalf("multi first %v", first)
	}
	if _, hasWS := first["ws"]; hasWS {
		t.Fatalf("multi should not upgrade ws: %v", first)
	}
	if len(reg.List()) != 0 {
		t.Fatalf("multi should not leave live sockets: %v", reg.List())
	}
}
