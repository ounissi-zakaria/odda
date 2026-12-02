package e2e

// See ADR-0019.

import (
	"fmt"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func requestNew(t *testing.T, h *Harness, name string, port int, extra map[string]any) {
	t.Helper()
	args := map[string]any{"name": name, "host": "127.0.0.1", "port": port, "force": true}
	for k, v := range extra {
		args[k] = v
	}
	h.Call("request_new", args)
}

func sendNames(t *testing.T, h *Harness, args map[string]any) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	for _, v := range asList(h.Call("request_send", args)) {
		out = append(out, asMap(v))
	}
	return out
}
func TestMultinameSequentialTwoRecords(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for n, body := range map[string]string{"pipe-a": "pipe-a-ok", "pipe-b": "pipe-b-ok"} {
		requestNew(t, h, n, dyn.Port, nil)
		h.WriteRequest(n, []byte(fmt.Sprintf("GET /a?body=%s&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", body, dyn.Port)))
	}
	recs := sendNames(t, h, map[string]any{"names": []string{"pipe-a", "pipe-b"}, "insecure": true, "timeout": 10})
	if len(recs) != 2 || recs[0]["id"] == recs[1]["id"] {
		t.Fatalf("records %v", recs)
	}
	for i, r := range recs {
		if asFloat(r["status_code"]) != 200 {
			t.Fatalf("record %d: %v", i, r)
		}
	}
	for i, body := range []string{"pipe-a-ok", "pipe-b-ok"} {
		if got := flowFile(t, h, asStr(recs[i]["id"]), "response_body.json"); string(got) != body {
			t.Fatalf("record %d body %q, want %q", i, got, body)
		}
	}
}

func TestSingleNameStaysADict(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	requestNew(t, h, "pipe-a", dyn.Port, nil)
	h.WriteRequest("pipe-a", []byte(fmt.Sprintf("GET /a?body=pipe-a-ok&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", dyn.Port)))
	if _, ok := h.Call("request_send", map[string]any{"name": "pipe-a", "insecure": true, "timeout": 10}).(map[string]any); !ok {
		t.Fatal("single-name send must return one object")
	}
}

func TestPipeliningTwoRecords(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for _, n := range []string{"pipe-a", "pipe-b"} {
		requestNew(t, h, n, dyn.Port, nil)
		h.WriteRequest(n, []byte(fmt.Sprintf("GET /a?body=%s-ok&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", n, dyn.Port)))
	}
	recs := sendNames(t, h, map[string]any{"names": []string{"pipe-a", "pipe-b"}, "pipelining": true, "insecure": true, "timeout": 10})
	if len(recs) != 2 {
		t.Fatalf("records %v", recs)
	}
	for i, r := range recs {
		if asFloat(r["status_code"]) != 200 {
			t.Fatalf("record %d: %v", i, r)
		}
	}
}

func TestPipelineRejections(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for _, n := range []string{"pipe-a", "h2-in-pipe", "bare-body"} {
		requestNew(t, h, n, dyn.Port, nil)
	}
	h.WriteRequest("pipe-a", []byte(fmt.Sprintf("GET /a?body=pipe-a-ok HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", dyn.Port)))
	h.WriteRequest("h2-in-pipe", []byte(fmt.Sprintf("GET /a?body=h2-no HTTP/2\r\nHost: 127.0.0.1:%d\r\n\r\n", dyn.Port)))
	h.WriteRequest("bare-body", []byte(fmt.Sprintf("POST / HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\nhello", dyn.Port)))

	err := h.CallErr("request_send", map[string]any{"names": []string{"pipe-a", "pipe-a"}, "fix_content_length": true, "insecure": true})
	if !strings.Contains(err, "smuggling") {
		t.Errorf("fix-content-length rejection: %q", err)
	}
	err = h.CallErr("request_send", map[string]any{"names": []string{"pipe-a", "h2-in-pipe"}, "insecure": true, "timeout": 10})
	if !strings.Contains(err, "mix") {
		t.Errorf("mix rejection: %q", err)
	}
	err = h.CallErr("request_send", map[string]any{"names": []string{"bare-body", "pipe-a"}, "insecure": true, "timeout": 10})
	if !strings.Contains(err, "Content-Length") {
		t.Errorf("bare body rejection: %q", err)
	}
}

func TestConnectFailAbortsBothRecords(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for n, body := range map[string]string{"pipe-hang-a": "x", "pipe-hang-b": "y"} {
		requestNew(t, h, n, 1, nil)
		h.WriteRequest(n, []byte(fmt.Sprintf("GET /a?body=%s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", body, dyn.Port)))
	}
	before := h.FlowCount()
	recs := sendNames(t, h, map[string]any{"names": []string{"pipe-hang-a", "pipe-hang-b"}, "insecure": true, "timeout": 3})
	if len(recs) != 2 {
		t.Fatalf("records %v", recs)
	}
	for i, r := range recs {
		if r["status_code"] != nil || asStr(r["error"]) == "" {
			t.Fatalf("record %d: %v", i, r)
		}
	}
	if h.FlowCount()-before != 2 {
		t.Fatalf("%d new flows, want 2", h.FlowCount()-before)
	}
}

func TestMidSequenceClose(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for _, n := range []string{"pipe-close-1", "pipe-close-2"} {
		requestNew(t, h, n, dyn.Port, nil)
	}
	h.WriteRequest("pipe-close-1", []byte(fmt.Sprintf("GET /a?body=step1-ok&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))
	h.WriteRequest("pipe-close-2", []byte(fmt.Sprintf("GET /a?body=step2 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", dyn.Port)))
	recs := sendNames(t, h, map[string]any{"names": []string{"pipe-close-1", "pipe-close-2"}, "insecure": true, "timeout": 10})
	if len(recs) != 2 {
		t.Fatalf("records %v", recs)
	}
	if asFloat(recs[0]["status_code"]) != 200 || recs[0]["error"] != nil {
		t.Fatalf("step 1 %v", recs[0])
	}
	if recs[1]["status_code"] != nil || !strings.Contains(asStr(recs[1]["error"]), "connection closed before response headers") {
		t.Fatalf("step 2 %v", recs[1])
	}
	assertContains(t, "step 1 body", flowFile(t, h, asStr(recs[0]["id"]), "response_body.json"), "step1-ok")
}

func TestPipeliningCloseAbortTriad(t *testing.T) {
	t.Parallel()
	h := Start(t)
	caf := e2efix.CloseAfterFirstServer(t)
	for _, n := range []string{"pipe-abort-1", "pipe-abort-2", "pipe-abort-3"} {
		requestNew(t, h, n, caf.Port, map[string]any{"protocol": "http"})
	}
	h.WriteRequest("pipe-abort-1", []byte("GET /a?body=pa1-ok&status=200 HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"))
	for n, path := range map[string]string{"pipe-abort-2": "/b", "pipe-abort-3": "/c"} {
		h.WriteRequest(n, []byte("GET "+path+" HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: keep-alive\r\n\r\n"))
	}
	recs := sendNames(t, h, map[string]any{"names": []string{"pipe-abort-1", "pipe-abort-2", "pipe-abort-3"}, "pipelining": true, "timeout": 10})
	if len(recs) != 3 {
		t.Fatalf("records %v", recs)
	}
	if asFloat(recs[0]["status_code"]) != 200 || recs[0]["error"] != nil {
		t.Fatalf("step 1 %v", recs[0])
	}
	if recs[1]["status_code"] != nil || !strings.Contains(asStr(recs[1]["error"]), "connection closed before response headers") {
		t.Fatalf("step 2 %v", recs[1])
	}
	if recs[2]["status_code"] != nil || !strings.HasPrefix(asStr(recs[2]["error"]), "aborted: step 2 failed") {
		t.Fatalf("step 3 %v", recs[2])
	}
}

func TestPipeliningCleanKeepaliveRegression(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for _, n := range []string{"pipe-clean-1", "pipe-clean-2", "pipe-clean-3"} {
		requestNew(t, h, n, dyn.Port, nil)
		h.WriteRequest(n, []byte(fmt.Sprintf("GET /a?body=%s-ok&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", strings.ReplaceAll(n, "pipe-clean", "pc"), dyn.Port)))
	}
	recs := sendNames(t, h, map[string]any{"names": []string{"pipe-clean-1", "pipe-clean-2", "pipe-clean-3"}, "pipelining": true, "insecure": true, "timeout": 10})
	if len(recs) != 3 {
		t.Fatalf("records %v", recs)
	}
	for i, r := range recs {
		if asFloat(r["status_code"]) != 200 || r["error"] != nil {
			t.Fatalf("record %d: %v", i, r)
		}
	}
}
