package e2e

// See ADR-0020.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	e2efix "github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestH2MultinameConcurrentStreams(t *testing.T) {
	t.Parallel()
	h := Start(t)
	raceDir := filepath.Join(h.DataDir, "race")
	dyn := e2efix.DynServerWithRaceDir(t, raceDir)
	for n, req := range map[string]struct{ path, body string }{
		"h2-a": {"/a", "aaa"}, "h2-b": {"/b", "bbb"}, "h2-c": {"/c", "ccc"},
	} {
		requestNew(t, h, n, dyn.Port, nil)
		h.WriteRequest(n, []byte(fmt.Sprintf("GET %s?body=%s&status=200&header=Content-Type:application/json&race=h2mn HTTP/2\r\nuser-agent: odda-test\r\n\r\n", req.path, req.body)))
	}
	recs := sendNames(t, h, map[string]any{"names": []string{"h2-a", "h2-b", "h2-c"}, "insecure": true, "timeout": 10})
	ids := map[string]bool{}
	for i, r := range recs {
		if asFloat(r["status_code"]) != 200 {
			t.Fatalf("record %d: %v", i, r)
		}
		ids[asStr(r["id"])] = true
	}
	if len(recs) != 3 || len(ids) != 3 {
		t.Fatalf("%d records, %d distinct ids", len(recs), len(ids))
	}
	if first := flowFile(t, h, asStr(recs[0]["id"]), "response_body.json"); string(first) != "aaa" {
		t.Fatalf("first body %q", first)
	}

	_ = os.Remove(filepath.Join(raceDir, "h2mn"))
	sendNames(t, h, map[string]any{"names": []string{"h2-a", "h2-b", "h2-c"}, "insecure": true, "timeout": 10})
	if spread := raceSpreadMS(t, filepath.Join(raceDir, "h2mn")); spread >= 50 {
		t.Fatalf("3 H2 streams spread %.1f ms", spread)
	}
}

func TestH1MultinameStaysSequential(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for n, body := range map[string]string{"h1-a": "h1a", "h1-b": "h1b"} {
		requestNew(t, h, n, dyn.Port, nil)
		h.WriteRequest(n, []byte(fmt.Sprintf("GET /a?body=%s&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", body, dyn.Port)))
	}
	recs := sendNames(t, h, map[string]any{"names": []string{"h1-a", "h1-b"}, "insecure": true, "timeout": 10})
	if len(recs) != 2 || asFloat(recs[0]["status_code"]) != 200 || asFloat(recs[1]["status_code"]) != 200 {
		t.Fatalf("records %v", recs)
	}
}

func TestH2MultinameRejections(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for _, n := range []string{"h2-a", "h2-b", "h1-a"} {
		requestNew(t, h, n, dyn.Port, nil)
	}
	h.WriteRequest("h2-a", []byte("GET /a?body=aaa&status=200&header=Content-Type:application/json&race=h2mn HTTP/2\r\nuser-agent: odda-test\r\n\r\n"))
	h.WriteRequest("h2-b", []byte("GET /b?body=bbb&status=200&header=Content-Type:application/json&race=h2mn HTTP/2\r\nuser-agent: odda-test\r\n\r\n"))
	h.WriteRequest("h1-a", []byte(fmt.Sprintf("GET /a?body=h1a&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", dyn.Port)))

	err := h.CallErr("request_send", map[string]any{"names": []string{"h1-a", "h2-a"}, "insecure": true, "timeout": 10})
	if !strings.Contains(err, "mix") {
		t.Errorf("mix rejection: %q", err)
	}
	h.CallErr("request_send", map[string]any{"names": []string{"h2-a", "h2-b"}, "pipelining": true, "insecure": true, "timeout": 10})
}
