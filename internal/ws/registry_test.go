package ws

// See ADR-0061.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
)

func startEchoServer(t *testing.T, onClose func(websocket.CloseError)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		_ = c.Write(r.Context(), websocket.MessageText, []byte("hello"))
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				if onClose != nil {
					var ce websocket.CloseError
					if ceCode := websocket.CloseStatus(err); ceCode != -1 {
						ce.Code = ceCode
						onClose(ce)
					}
				}
				return
			}
			_ = c.Write(r.Context(), typ, data)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func readWSLines(t *testing.T, path string) []map[string]any {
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

func waitWSLines(t *testing.T, path string, want int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		lines := readWSLines(t, path)
		if len(lines) >= want {
			return lines
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected at least %d lines in %s, got %v", want, path, readWSLines(t, path))
	return nil
}

func TestDirectSocketLifecycleSendAndClose(t *testing.T) {
	var closeMu sync.Mutex
	var gotClose websocket.CloseError
	srv := startEchoServer(t, func(ce websocket.CloseError) {
		closeMu.Lock()
		gotClose = ce
		closeMu.Unlock()
	})
	w := flowstore.NewWriter(t.TempDir())
	w.Init()
	reg := New(w)
	t.Cleanup(reg.Close)

	flowID, err := w.AllocFlowID()
	if err != nil {
		t.Fatal(err)
	}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/chat"
	conn, _, err := websocket.Dial(context.Background(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg.AttachDirect(flowID, wsURL, conn)

	list := reg.List()
	if len(list) != 1 || list[0]["flow_id"] != flowID || list[0]["kind"] != KindDirect || list[0]["browser_id"] != nil || list[0]["url"] != wsURL {
		t.Fatalf("list %v", list)
	}

	wsFile := w.WSFilePath(flowID)
	waitWSLines(t, wsFile, 1)

	res, err := reg.Send(context.Background(), flowID, "text", []byte("ping"))
	if err != nil {
		t.Fatal(err)
	}
	if res["flow_id"] != flowID || res["opcode"] != "text" || res["bytes"] != 4 || res["ws_file"] != wsFile {
		t.Fatalf("send result %v", res)
	}
	bin := []byte{0x00, 0x61, 0xff}
	if _, err := reg.Send(context.Background(), flowID, "binary", bin); err != nil {
		t.Fatal(err)
	}

	lines := waitWSLines(t, wsFile, 5)
	if lines[0]["from"] != "server" || lines[0]["content"] != "hello" {
		t.Fatalf("line 0 %v", lines[0])
	}
	if _, has := lines[0]["injected"]; has {
		t.Fatalf("server line should not have injected: %v", lines[0])
	}
	var foundText, foundBin bool
	for _, l := range lines {
		if l["from"] == "client" && l["opcode"] == "text" && l["content"] == "ping" && l["injected"] == true {
			foundText = true
		}
		if l["from"] == "client" && l["opcode"] == "binary" && l["content"] == "\u0000a\u00ff" && l["injected"] == true {
			foundBin = true
		}
	}
	if !foundText || !foundBin {
		t.Fatalf("missing injected lines in %v", lines)
	}

	closeRes, err := reg.CloseSocket(context.Background(), flowID, 4001, "bye")
	if err != nil {
		t.Fatal(err)
	}
	if closeRes["code"] != 4001 || closeRes["reason"] != "bye" || closeRes["ws_file"] != wsFile {
		t.Fatalf("close result %v", closeRes)
	}
	if len(reg.List()) != 0 {
		t.Fatalf("expected empty list after close, got %v", reg.List())
	}
	lines = readWSLines(t, wsFile)
	last := lines[len(lines)-1]
	if last["type"] != "close" || last["code"] != float64(4001) || last["reason"] != "bye" || last["closed_by_client"] != true {
		t.Fatalf("close line %v", last)
	}
	fi, err := os.Stat(wsFile)
	if err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("expected sealed 0444 ws.jsonl, got %v %v", fi, err)
	}
	closeMu.Lock()
	code := gotClose.Code
	closeMu.Unlock()
	if code != 4001 {
		t.Fatalf("server saw close code %v", code)
	}
}

func TestRegistryValidationAndErrors(t *testing.T) {
	w := flowstore.NewWriter(t.TempDir())
	w.Init()
	reg := New(w)
	defer reg.Close()

	if _, err := reg.Send(context.Background(), "99999", "text", []byte("x")); !errs.IsAnticipated(err) {
		t.Fatalf("expected anticipated error, got %v", err)
	}
	if _, err := reg.Send(context.Background(), "99999", "bogus", []byte("x")); !errs.IsAnticipated(err) {
		t.Fatalf("expected anticipated error, got %v", err)
	}
	if _, err := reg.CloseSocket(context.Background(), "99999", 1000, ""); !errs.IsAnticipated(err) {
		t.Fatalf("expected anticipated error, got %v", err)
	}
	if _, err := reg.CloseSocket(context.Background(), "99999", 1005, ""); !errs.IsAnticipated(err) {
		t.Fatalf("expected anticipated error for 1005, got %v", err)
	}
	if _, err := reg.CloseSocket(context.Background(), "99999", 1000, strings.Repeat("a", 124)); !errs.IsAnticipated(err) {
		t.Fatalf("expected anticipated error for long reason, got %v", err)
	}
}

func TestRegistryCloseSealsDirectSockets(t *testing.T) {
	srv := startEchoServer(t, nil)
	w := flowstore.NewWriter(t.TempDir())
	w.Init()
	reg := New(w)
	flowID, err := w.AllocFlowID()
	if err != nil {
		t.Fatal(err)
	}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/shutdown"
	conn, _, err := websocket.Dial(context.Background(), wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg.AttachDirect(flowID, wsURL, conn)
	wsFile := w.WSFilePath(flowID)
	waitWSLines(t, wsFile, 1)

	reg.Close()
	if len(reg.List()) != 0 {
		t.Fatalf("expected empty list after reg.Close()")
	}
	lines := readWSLines(t, wsFile)
	last := lines[len(lines)-1]
	if last["type"] != "close" {
		t.Fatalf("expected close record after reg.Close(), got %v", last)
	}
}
