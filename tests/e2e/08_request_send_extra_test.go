package e2e

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0021.

func assertContains(t *testing.T, what string, b []byte, sub string) {
	t.Helper()
	if !bytes.Contains(b, []byte(sub)) {
		t.Fatalf("%s %q does not contain %q", what, b, sub)
	}
}

func TestH2NegotiatedWhenRequestLineSaysHTTP2(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.Call("request_new", map[string]any{"name": "h2-test", "host": "127.0.0.1", "port": dyn.Port})
	h.WriteRequest("h2-test", []byte(
		"GET /a?body=h2-send-test&status=200&header=Content-Type:application/json HTTP/2\r\nuser-agent: odda-test\r\naccept: */*\r\n\r\n"))

	sc := asMap(h.Call("request_send", map[string]any{"name": "h2-test", "insecure": true, "timeout": 10}))
	if asFloat(sc["status_code"]) != 200 {
		t.Fatalf("request_send %v", sc)
	}
	fid := asStr(sc["id"])
	assertContains(t, "body", flowFile(t, h, fid, "response_body.json"), "h2-send-test")
	assertContains(t, "response headers", flowFile(t, h, fid, "response_headers"), "HTTP/2")
}

func TestFixContentLengthPreservesCRLFAfterCL(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.Call("request_new", map[string]any{"name": "cl-crlf", "host": "127.0.0.1", "port": dyn.Port})
	raw := []byte(fmt.Sprintf(
		"POST /a?body=cl-crlf-ok&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/json\r\nContent-Length: 999\r\nX-Order: trailing\r\nConnection: close\r\n\r\npostbody", dyn.Port))
	h.WriteRequest("cl-crlf", raw)

	sc := asMap(h.Call("request_send", map[string]any{"name": "cl-crlf", "fix_content_length": true, "insecure": true, "timeout": 10}))
	if asFloat(sc["status_code"]) != 200 {
		t.Fatalf("request_send %v", sc)
	}
	assertContains(t, "wire", flowFile(t, h, asStr(sc["id"]), "request"), "Content-Length: 8\r\nX-Order: trailing\r\n")
	editable, err := os.ReadFile(filepath.Join(h.DataDir, "requests", "cl-crlf", "request"))
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, "editable request", editable, "Content-Length: 999")
}

func TestFixContentLengthRewritesLFTerminatedRequest(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.Call("request_new", map[string]any{"name": "cl-lf", "host": "127.0.0.1", "port": dyn.Port})
	h.WriteRequest("cl-lf", []byte(fmt.Sprintf(
		"POST /a?body=cl-lf-ok&status=200&header=Content-Type:application/json HTTP/1.1\nHost: 127.0.0.1:%d\nContent-Length: 999\nX-Order: trailing\n\npostbody", dyn.Port)))

	sc := asMap(h.Call("request_send", map[string]any{"name": "cl-lf", "fix_content_length": true, "insecure": true, "timeout": 10}))
	if asFloat(sc["status_code"]) != 200 {
		t.Fatalf("request_send %v", sc)
	}
	fid := asStr(sc["id"])
	assertContains(t, "wire", flowFile(t, h, fid, "request"), "Content-Length: 8\nX-Order: trailing\n")
	assertContains(t, "body", flowFile(t, h, fid, "response_body.json"), "cl-lf-ok")

	h.WriteRequest("cl-lf", []byte(fmt.Sprintf(
		"POST /a?body=cl-lf-added-ok&status=200&header=Content-Type:application/json HTTP/1.1\nHost: 127.0.0.1:%d\nContent-Type: text/plain\n\npostbody", dyn.Port)))
	sc = asMap(h.Call("request_send", map[string]any{"name": "cl-lf", "fix_content_length": true, "insecure": true, "timeout": 10}))
	if asFloat(sc["status_code"]) != 200 {
		t.Fatalf("request_send %v", sc)
	}
	fid = asStr(sc["id"])
	assertContains(t, "wire", flowFile(t, h, fid, "request"), "Content-Type: text/plain\nContent-Length: 8\n\npostbody")
	assertContains(t, "body", flowFile(t, h, fid, "response_body.json"), "cl-lf-added-ok")
}

func TestFixContentLengthPreservesCRLFOnH2Path(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.Call("request_new", map[string]any{"name": "cl-h2", "host": "127.0.0.1", "port": dyn.Port})
	h.WriteRequest("cl-h2", []byte(fmt.Sprintf(
		"POST /a?body=cl-h2-ok&status=200&header=Content-Type:application/json HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/json\r\nContent-Length: 999\r\nX-Order: trailing\r\n\r\nh2body", dyn.Port)))

	sc := asMap(h.Call("request_send", map[string]any{"name": "cl-h2", "fix_content_length": true, "insecure": true, "timeout": 10}))
	if asFloat(sc["status_code"]) != 200 {
		t.Fatalf("request_send %v", sc)
	}
	assertContains(t, "wire", flowFile(t, h, asStr(sc["id"]), "request"), "Content-Length: 6\r\nX-Order: trailing\r\n")
}

func TestGzipResponseIsDecoded(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	h.Call("request_new", map[string]any{"name": "gzip-test", "host": "127.0.0.1", "port": dyn.Port})
	h.WriteRequest("gzip-test", []byte(fmt.Sprintf(
		"GET /a?body=gzip-decoded-ok&status=200&header=Content-Type:application/json&gzip=1 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))

	sc := asMap(h.Call("request_send", map[string]any{"name": "gzip-test", "insecure": true, "timeout": 10}))
	if asFloat(sc["status_code"]) != 200 {
		t.Fatalf("request_send %v", sc)
	}
	assertContains(t, "body", flowFile(t, h, asStr(sc["id"]), "response_body.json"), "gzip-decoded-ok")
}

func TestTLSFailureIsErrorFlowNotToolError(t *testing.T) {
	t.Parallel()
	h := StartStrict(t)
	dyn := e2efix.DynServer(t)
	h.Call("request_new", map[string]any{"name": "insecure-test", "host": "127.0.0.1", "port": dyn.Port})
	h.WriteRequest("insecure-test", []byte(fmt.Sprintf("GET / HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))

	r, err := h.CallRaw("request_send", map[string]any{"name": "insecure-test", "timeout": 5})
	if err != nil {
		t.Fatal(err)
	}
	if r.IsError {
		t.Fatalf("request_send errored: %s", texts(r))
	}
	sc := resultOf(t, r)
	if sc["status_code"] != nil {
		t.Fatalf("status %v", sc["status_code"])
	}
	errMsg, _ := sc["error"].(string)
	if errMsg == "" {
		t.Fatalf("error %v", sc["error"])
	}

	sc = asMap(h.Call("request_send", map[string]any{"name": "insecure-test", "insecure": true, "timeout": 5}))
	if asFloat(sc["status_code"]) != 200 {
		t.Fatalf("insecure send %v", sc)
	}

	h.WriteProjectConfig("insecure = true\n")
	h.ReloadConfig()
	sc = asMap(h.Call("request_send", map[string]any{"name": "insecure-test", "timeout": 5}))
	if asFloat(sc["status_code"]) != 200 {
		t.Fatalf("inherited insecure send %v", sc)
	}
	sc = asMap(h.Call("request_send", map[string]any{"name": "insecure-test", "insecure": false, "timeout": 5}))
	if sc["status_code"] != nil || asStr(sc["error"]) == "" {
		t.Fatalf("explicit insecure=false override did not fail TLS: %v", sc)
	}
}

func TestConnectionCloseWithoutResponseIsErrorFlow(t *testing.T) {
	t.Parallel()
	h := Start(t)
	srv := e2efix.CloseWithoutResponseServer(t)
	h.Call("request_new", map[string]any{"name": "close-no-resp", "host": "127.0.0.1", "port": srv.Port, "protocol": "http"})
	h.WriteRequest("close-no-resp", []byte("GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"))

	sc := asMap(h.Call("request_send", map[string]any{"name": "close-no-resp", "timeout": 5}))
	if sc["status_code"] != nil {
		t.Fatalf("status %v", sc["status_code"])
	}
	errMsg, _ := sc["error"].(string)
	if !strings.Contains(errMsg, "connection closed") {
		t.Fatalf("error %q", errMsg)
	}
}

func TestEmptyRequestFileIsRejected(t *testing.T) {
	t.Parallel()
	h := Start(t)
	h.Call("request_new", map[string]any{"name": "empty-test", "host": "127.0.0.1"})
	err := h.CallErr("request_send", map[string]any{"name": "empty-test", "timeout": 5})
	if !strings.Contains(err, "Request file is empty") {
		t.Fatalf("error %q", err)
	}
}
