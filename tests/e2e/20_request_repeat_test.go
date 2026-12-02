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

func TestRepeatH2FiveConcurrentCopies(t *testing.T) {
	t.Parallel()
	h := Start(t)
	raceDir := filepath.Join(h.DataDir, "race")
	dyn := e2efix.DynServerWithRaceDir(t, raceDir)
	requestNew(t, h, "h2-race", dyn.Port, nil)
	h.WriteRequest("h2-race", []byte(
		"GET /a?body=ok&status=200&header=Content-Type:application/json&race=h2 HTTP/2\r\nuser-agent: odda-test\r\naccept: */*\r\n\r\n"))
	recs := repeatRecords(t, h, map[string]any{"name": "h2-race", "repeat": 5, "insecure": true, "timeout": 10})
	ids := map[string]bool{}
	for _, r := range recs {
		if asFloat(r["status_code"]) != 200 {
			t.Fatalf("record %v", r)
		}
		ids[asStr(r["id"])] = true
	}
	if len(recs) != 5 || len(ids) != 5 {
		t.Fatalf("%d records, %d distinct ids", len(recs), len(ids))
	}
	_ = os.Remove(filepath.Join(raceDir, "h2"))
	repeatRecords(t, h, map[string]any{"name": "h2-race", "repeat": 5, "insecure": true, "timeout": 10})
	if spread := raceSpreadMS(t, filepath.Join(raceDir, "h2")); spread >= 50 {
		t.Fatalf("5 H2 copies spread %.1f ms", spread)
	}
}

func repeatRecords(t *testing.T, h *Harness, args map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, v := range asList(h.Call("request_send", args)) {
		out = append(out, asMap(v))
	}
	return out
}

func TestRepeatH1ParallelConnections(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	requestNew(t, h, "h1-race", dyn.Port, nil)
	h.WriteRequest("h1-race", []byte(fmt.Sprintf(
		"GET /a?body=ok&status=200&header=Content-Type:application/json&race=h1 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))
	recs := repeatRecords(t, h, map[string]any{"name": "h1-race", "repeat": 5, "insecure": true, "timeout": 10})
	if len(recs) != 5 {
		t.Fatalf("%d records", len(recs))
	}
	for _, r := range recs {
		if asFloat(r["status_code"]) != 200 {
			t.Fatalf("record %v", r)
		}
	}
}

func TestRepeatH2PostBodySinglePacket(t *testing.T) {
	t.Parallel()
	h := Start(t)
	raceDir := filepath.Join(h.DataDir, "race")
	dyn := e2efix.DynServerWithRaceDir(t, raceDir)
	requestNew(t, h, "h2-post", dyn.Port, nil)
	h.WriteRequest("h2-post", []byte(fmt.Sprintf(
		"POST /a?body=posted&status=200&header=Content-Type:application/json&race=h2post HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 10\r\n\r\ncoupon=X20", dyn.Port)))
	_ = os.Remove(filepath.Join(raceDir, "h2post"))
	recs := repeatRecords(t, h, map[string]any{"name": "h2-post", "repeat": 4, "insecure": true, "timeout": 10})
	if len(recs) != 4 {
		t.Fatalf("%d records", len(recs))
	}
	for _, r := range recs {
		if asFloat(r["status_code"]) != 200 {
			t.Fatalf("record %v", r)
		}
	}
	if spread := raceSpreadMS(t, filepath.Join(raceDir, "h2post")); spread >= 50 {
		t.Fatalf("4 H2 POST copies spread %.1f ms", spread)
	}
}

func TestRepeatH2LargeBody(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	requestNew(t, h, "h2-big", dyn.Port, nil)
	body := strings.Repeat("x", 4096)
	h.WriteRequest("h2-big", []byte(fmt.Sprintf(
		"POST /a?body=big-ok&status=200&header=Content-Type:text/plain&race=h2big HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n", dyn.Port, len(body))+body))
	recs := repeatRecords(t, h, map[string]any{"name": "h2-big", "repeat": 3, "insecure": true, "timeout": 10})
	if len(recs) != 3 {
		t.Fatalf("%d records", len(recs))
	}
	for _, r := range recs {
		if asFloat(r["status_code"]) != 200 {
			t.Fatalf("record %v", r)
		}
	}
}

func TestRepeatFixContentLengthAllowed(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	requestNew(t, h, "cl-repeat", dyn.Port, nil)
	h.WriteRequest("cl-repeat", []byte(fmt.Sprintf(
		"POST /a?body=cl-rep-ok&status=200&header=Content-Type:application/json HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/json\r\nContent-Length: 999\r\n\r\n{\"k\":\"v\"}", dyn.Port)))
	recs := repeatRecords(t, h, map[string]any{"name": "cl-repeat", "repeat": 3, "fix_content_length": true, "insecure": true, "timeout": 10})
	if len(recs) != 3 {
		t.Fatalf("%d records", len(recs))
	}
	for _, r := range recs {
		if asFloat(r["status_code"]) != 200 {
			t.Fatalf("record %v", r)
		}
	}
}

func TestRepeatComboRejections(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	for _, n := range []string{"h2-race", "h1-race"} {
		requestNew(t, h, n, dyn.Port, nil)
	}
	h.WriteRequest("h2-race", []byte("GET /a?body=ok&status=200&race=h2 HTTP/2\r\nuser-agent: odda-test\r\n\r\n"))
	h.WriteRequest("h1-race", []byte(fmt.Sprintf(
		"GET /a?body=ok&status=200&race=h1 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))

	err := h.CallErr("request_send", map[string]any{"name": "h2-race", "names": []string{"h1-race"}, "repeat": 3, "insecure": true})
	if !strings.Contains(err, "single-name only") {
		t.Errorf("repeat + names rejection: %q", err)
	}
	err = h.CallErr("request_send", map[string]any{"name": "h2-race", "repeat": 3, "pipelining": true, "insecure": true})
	if !strings.Contains(err, "cannot be combined") {
		t.Errorf("repeat + pipelining rejection: %q", err)
	}
}

func TestRepeatOneIsSingleShot(t *testing.T) {
	t.Parallel()
	h := Start(t)
	dyn := e2efix.DynServer(t)
	requestNew(t, h, "h2-race", dyn.Port, nil)
	h.WriteRequest("h2-race", []byte("GET /a?body=ok&status=200&race=h2 HTTP/2\r\nuser-agent: odda-test\r\n\r\n"))
	if _, ok := h.Call("request_send", map[string]any{"name": "h2-race", "repeat": 1, "insecure": true, "timeout": 10}).(map[string]any); !ok {
		t.Fatal("repeat=1 is a single send and must return one object")
	}
}
