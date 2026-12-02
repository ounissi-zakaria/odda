package e2e

// See ADR-0021.

import (
	"fmt"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestDefaultTerminatorCRLFInPathRejected(t *testing.T) {
	t.Parallel()
	h := Start(t)
	cert, key := e2efix.SelfSignedCert(t)
	echo := e2efix.EchoPathH2Server(t, cert, key)
	h.Call("request_new", map[string]any{"name": "smuggle-default", "host": "127.0.0.1", "port": echo.Port, "force": true})
	h.WriteRequest("smuggle-default", []byte(fmt.Sprintf("GET /foo\r\nX-Evil:yes HTTP/2\r\nHost: 127.0.0.1:%d\r\n\r\n", echo.Port)))
	err := h.CallErr("request_send", map[string]any{"name": "smuggle-default", "insecure": true, "timeout": 10})
	if !strings.Contains(err, "Invalid request line") {
		t.Fatalf("error %q", err)
	}
}

func TestCustomTerminatorPreservesCRLFIntoH2Frame(t *testing.T) {
	t.Parallel()
	h := Start(t)
	cert, key := e2efix.SelfSignedCert(t)
	echo := e2efix.EchoPathH2Server(t, cert, key)
	h.Call("request_new", map[string]any{"name": "h2smuggle", "host": "127.0.0.1", "port": echo.Port, "line_terminator": []int{0}, "force": true})
	if meta := readMetaJSON(t, h, "h2smuggle"); fmt.Sprint(meta["line_terminator"]) != "[0]" {
		t.Fatalf("meta %v", meta)
	}
	h.WriteRequest("h2smuggle", []byte(fmt.Sprintf("GET /foo\r\nX-Evil:yes HTTP/2\x00Host: 127.0.0.1:%d\x00\x00", echo.Port)))

	rec := asMap(h.Call("request_send", map[string]any{"name": "h2smuggle", "insecure": true, "timeout": 10}))
	if asFloat(rec["status_code"]) != 200 || rec["path"] != "/foo\r\nX-Evil:yes" {
		t.Fatalf("record %v", rec)
	}
	assertContains(t, "echoed body", flowFile(t, h, asStr(rec["id"]), "response_body.txt"), "/foo\r\nX-Evil:yes")
}

func TestH1IgnoresCustomTerminator(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.Call("request_new", map[string]any{"name": "h1-lt", "host": "127.0.0.1", "port": dyn.Port, "line_terminator": []int{0}, "force": true})
	h.WriteRequest("h1-lt", []byte(fmt.Sprintf("GET /a?body=h1-lt-ok&status=200 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))
	rec := asMap(h.Call("request_send", map[string]any{"name": "h1-lt", "insecure": true, "timeout": 10}))
	if asFloat(rec["status_code"]) != 200 {
		t.Fatalf("record %v", rec)
	}
	if body := flowFile(t, h, asStr(rec["id"]), "response_body.txt"); string(body) != "h1-lt-ok" {
		t.Fatalf("body %q", body)
	}
}
