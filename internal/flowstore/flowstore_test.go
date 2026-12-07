package flowstore

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newWriter(t *testing.T) *Writer {
	t.Helper()
	w := NewWriter(t.TempDir())
	w.Init()
	return w
}

func TestResponseRecordLineAndObjectsPool(t *testing.T) {
	w := newWriter(t)
	id, err := w.AllocFlowID()
	if err != nil || id != "00001" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	meta := RequestMeta{Method: "GET", Scheme: "http", Host: "127.0.0.1", Port: 80, Path: "/a?b=1"}
	if err := w.WriteRequest(id, []byte("GET /a?b=1 HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteMeta(id, meta); err != nil {
		t.Fatal(err)
	}
	dur := 1.5
	rec, err := w.WriteResponse(ResponseInput{FlowID: id, Meta: meta, StatusCode: 200, Head: []byte("HTTP/1.1 200 OK\r\n\r\n"), Body: []byte("hello"), HasBody: true, ContentType: "text/plain; charset=utf-8", DurationMS: &dur})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id": "00001", "method": "GET", "scheme": "http", "host": "127.0.0.1", "port": 80, "path": "/a?b=1", "browser_id": null, "status_code": 200, "total_duration_ms": 1.5, "body_file": "flows/00001/response_body.txt", "body_sha256": "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", "error": null}` + "\n"
	got, _ := os.ReadFile(w.index)
	if string(got) != want {
		t.Fatalf("index line:\n got %s\nwant %s", got, want)
	}
	bodyPath := filepath.Join(w.flowsDir, id, "response_body.txt")
	in1, _ := os.Stat(bodyPath)
	in2, _ := os.Stat(w.objectPath(*rec.BodySHA256))
	if !os.SameFile(in1, in2) {
		t.Fatal("body file is not a hardlink into the objects pool")
	}
	if in1.Mode().Perm() != 0o444 {
		t.Fatalf("body mode %v", in1.Mode().Perm())
	}
	id2, _ := w.AllocFlowID()
	rec2, err := w.WriteResponse(ResponseInput{FlowID: id2, Meta: meta, StatusCode: 200, Head: []byte("HTTP/1.1 200 OK\r\n\r\n"), Body: []byte("hello"), HasBody: true, ContentType: "text/plain"})
	if err != nil {
		t.Fatal(err)
	}
	if *rec2.BodySHA256 != *rec.BodySHA256 {
		t.Fatal("identical bodies must share one object")
	}
	entries, _ := os.ReadDir(filepath.Join(w.DataDir, ObjectsName))
	if len(entries) != 1 {
		t.Fatalf("objects pool has %d entries, want 1", len(entries))
	}
}

func TestErrorRecordOmitsBodySHA(t *testing.T) {
	w := newWriter(t)
	id, _ := w.AllocFlowID()
	meta := RequestMeta{Method: "GET", Scheme: "https", Host: "example.com", Port: 443, Path: "/"}
	if _, err := w.WriteError(id, meta, nil, "dial tcp: refused"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(w.index)
	want := `{"id": "00001", "method": "GET", "scheme": "https", "host": "example.com", "port": 443, "path": "/", "browser_id": null, "status_code": null, "total_duration_ms": null, "body_file": null, "error": "dial tcp: refused"}` + "\n"
	if string(got) != want {
		t.Fatalf("got %s want %s", got, want)
	}
	errBytes, _ := os.ReadFile(filepath.Join(w.flowsDir, id, "error"))
	if string(errBytes) != "dial tcp: refused" {
		t.Fatalf("error file %q", errBytes)
	}
}

func TestWebSocketSidecarSealsOnClose(t *testing.T) {
	w := newWriter(t)
	id, _ := w.AllocFlowID()
	Now = func() float64 { return 1700000000.125 }
	defer func() { Now = func() float64 { return 0 } }()
	if err := w.WriteWSMessage(id, "client", "text", "hi ☃", Now()); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteWSMessage(id, "server", "binary", Latin1Decode([]byte{0xff, 0x00, 'A'}), Now()); err != nil {
		t.Fatal(err)
	}
	code := 1000
	if err := w.WriteWSClose(id, &code, nil, true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(w.flowsDir, id, "ws.jsonl"))
	lines := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines %d", len(lines))
	}
	if lines[0] != `{"from": "client", "opcode": "text", "content": "hi ☃", "ts": 1700000000.125}` {
		t.Fatalf("line0 %s", lines[0])
	}
	if lines[1] != `{"from": "server", "opcode": "binary", "content": "ÿ\u0000A", "ts": 1700000000.125}` {
		t.Fatalf("line1 %q", lines[1])
	}
	if lines[2] != `{"type": "close", "code": 1000, "reason": null, "closed_by_client": true}` {
		t.Fatalf("line2 %s", lines[2])
	}
	st, _ := os.Stat(filepath.Join(w.flowsDir, id, "ws.jsonl"))
	if st.Mode().Perm() != 0o444 {
		t.Fatalf("sidecar mode %v", st.Mode().Perm())
	}
}

func TestObserverSeesEveryRecordAfterAppend(t *testing.T) {
	w := newWriter(t)
	var seen []string
	w.SetObserver(func(r Record, _ *Captured) {
		seen = append(seen, r.ID)
		panic("observer bug")
	})
	meta := RequestMeta{Method: "GET", Scheme: "http", Host: "h", Port: 80, Path: "/"}
	id, _ := w.AllocFlowID()
	if _, err := w.WriteError(id, meta, nil, "x"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "00001" {
		t.Fatalf("seen %v", seen)
	}
	recs, err := ReadRecords(w.DataDir)
	if err != nil || len(recs) != 1 || *recs[0].Error != "x" {
		t.Fatalf("records %v err %v", recs, err)
	}
}

func TestIDsContinueAfterStoredFlows(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "flows", "00007"), 0o755)
	w := NewWriter(dir)
	w.Init()
	id, _ := w.AllocFlowID()
	if id != "00008" {
		t.Fatalf("id %s", id)
	}
}

func TestReadFlowRoundTrip(t *testing.T) {
	w := newWriter(t)
	id, _ := w.AllocFlowID()
	meta := RequestMeta{Method: "POST", Scheme: "https", Host: "x.test", Port: 443, Path: "/p"}
	w.WriteRequest(id, []byte("POST /p HTTP/1.1\r\nHost: x.test\r\nContent-Length: 2\r\n\r\nhi"))
	w.WriteMeta(id, meta)
	w.WriteResponse(ResponseInput{FlowID: id, Meta: meta, StatusCode: 201, Head: []byte("HTTP/1.1 201 Created\r\nContent-Type: application/json\r\n\r\n"), Body: []byte(`{"a":1}`), HasBody: true, ContentType: "application/json", WS: true})
	fl, err := ReadFlow(w.DataDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if fl.Meta.Host != "x.test" || fl.Meta.Port != 443 || fl.Meta.Method != "POST" || fl.Meta.Path != "/p" {
		t.Fatalf("meta %+v", fl.Meta)
	}
	if string(fl.Body) != `{"a":1}` || !fl.WS || fl.StatusCode == nil || *fl.StatusCode != 201 {
		t.Fatalf("flow %+v", fl.Record)
	}
	if !ValidFlowID(id) || ValidFlowID("1a") {
		t.Fatal("id validation")
	}
}

func TestWriteWSMessageInjected(t *testing.T) {
	w := newWriter(t)
	id, err := w.AllocFlowID()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteWSMessage(id, "client", "text", "browser", 1.5); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteWSMessageInjected(id, "client", "text", "agent", 2.5); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(w.WSFilePath(id))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines %q", string(data))
	}
	var passive, injected map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &passive); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &injected); err != nil {
		t.Fatal(err)
	}
	if _, ok := passive["injected"]; ok {
		t.Fatalf("passive line unexpectedly carries injected: %v", passive)
	}
	if injected["from"] != "client" || injected["opcode"] != "text" || injected["content"] != "agent" || injected["injected"] != true {
		t.Fatalf("injected line %v", injected)
	}
}

func TestLatin1Encode(t *testing.T) {
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	encoded, err := Latin1Encode(Latin1Decode(all))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(encoded, all) {
		t.Fatalf("round-trip mismatch")
	}
	if _, err := Latin1Encode("ok\u0100bad"); err == nil {
		t.Fatal("expected error for code point > 0xFF")
	}
}
