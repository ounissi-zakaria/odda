package e2e

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0019.

func TestRequestNewCreatesEmptyRequestAndMeta(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	sc := asMap(h.Call("request_new", map[string]any{"name": "h1-test", "host": "127.0.0.1", "port": dyn.Port}))
	if sc["scheme"] != "https" || sc["host"] != "127.0.0.1" || asInt(sc["port"]) != dyn.Port {
		t.Fatalf("request_new %v", sc)
	}
	d := filepath.Join(h.DataDir, "requests", "h1-test")
	fi, err := os.Stat(filepath.Join(d, "request"))
	if err != nil || fi.Size() != 0 {
		t.Fatalf("request file: %v size %d", err, fi.Size())
	}
	if _, err := os.Stat(filepath.Join(d, "meta.json")); err != nil {
		t.Fatalf("meta.json: %v", err)
	}
}

func TestSendH1RecordsFlow(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.Call("request_new", map[string]any{"name": "h1-test", "host": "127.0.0.1", "port": dyn.Port})
	h.WriteRequest("h1-test", []byte(fmt.Sprintf(
		"GET /a?body=h1-send-test&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nAccept: */*\r\n\r\n", dyn.Port)))

	sc := asMap(h.Call("request_send", map[string]any{"name": "h1-test", "insecure": true, "timeout": 10}))
	if asFloat(sc["status_code"]) != 200 || sc["error"] != nil {
		t.Fatalf("request_send %v", sc)
	}
	fid := asStr(sc["id"])
	if body := flowFile(t, h, fid, "response_body.json"); string(body) != "h1-send-test" {
		t.Fatalf("body %q", body)
	}
	if stored := flowFile(t, h, fid, "request"); !bytes.Contains(stored, []byte("HTTP/1.1")) {
		t.Fatalf("stored request %q", stored)
	}
	rec := h.FlowRecord(fid)
	if rec["scheme"] != "https" || asInt(rec["port"]) != dyn.Port {
		t.Fatalf("flow record %v", rec)
	}
}
