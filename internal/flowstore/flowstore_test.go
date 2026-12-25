package flowstore

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

func newWriter(t *testing.T) *Writer {
	t.Helper()
	w := NewWriter(t.TempDir())
	w.Init()
	return w
}

func TestResponseRecordLineAndObjectsPool(t *testing.T) {
	origNowTime := NowTime
	NowTime = func() time.Time { return time.Date(2026, 12, 25, 22, 13, 55, 42_000_000, time.UTC) }
	defer func() { NowTime = origNowTime }()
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
	if rec.TS != "2026-12-25T22:13:55.042Z" {
		t.Fatalf("rec.TS = %q", rec.TS)
	}
	want := `{"id": "00001", "ts": "2026-12-25T22:13:55.042Z", "method": "GET", "scheme": "http", "host": "127.0.0.1", "port": 80, "path": "/a?b=1", "browser_id": null, "status_code": 200, "total_duration_ms": 1.5, "body_file": "flows/00001/response_body.txt", "body_sha256": "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", "error": null}` + "\n"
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
	origNowTime := NowTime
	NowTime = func() time.Time { return time.Date(2026, 12, 25, 22, 13, 55, 0, time.UTC) }
	defer func() { NowTime = origNowTime }()
	w := newWriter(t)
	id, _ := w.AllocFlowID()
	meta := RequestMeta{Method: "GET", Scheme: "https", Host: "example.com", Port: 443, Path: "/"}
	rec, err := w.WriteError(id, meta, nil, "dial tcp: refused")
	if err != nil {
		t.Fatal(err)
	}
	if rec.TS != "2026-12-25T22:13:55.000Z" {
		t.Fatalf("rec.TS = %q", rec.TS)
	}
	got, _ := os.ReadFile(w.index)
	want := `{"id": "00001", "ts": "2026-12-25T22:13:55.000Z", "method": "GET", "scheme": "https", "host": "example.com", "port": 443, "path": "/", "browser_id": null, "status_code": null, "total_duration_ms": null, "body_file": null, "error": "dial tcp: refused"}` + "\n"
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
	var seen []Record
	w.SetObserver(func(r Record, _ *Captured) {
		seen = append(seen, r)
		panic("observer bug")
	})
	meta := RequestMeta{Method: "GET", Scheme: "http", Host: "h", Port: 80, Path: "/"}
	id, _ := w.AllocFlowID()
	if _, err := w.WriteError(id, meta, nil, "x"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].ID != "00001" {
		t.Fatalf("seen %v", seen)
	}
	if len(seen[0].TS) != len(TSLayout) {
		t.Fatalf("observer ts = %q", seen[0].TS)
	}
	if _, err := time.Parse(TSLayout, seen[0].TS); err != nil {
		t.Fatalf("observer ts %q: %v", seen[0].TS, err)
	}
	recs, err := ReadRecords(w.DataDir)
	if err != nil || len(recs) != 1 || *recs[0].Error != "x" || recs[0].TS != seen[0].TS {
		t.Fatalf("records %v err %v", recs, err)
	}
}

func TestLegacyRecordWithoutTSDecodesAndMarshals(t *testing.T) {
	dir := t.TempDir()
	flowsDir := filepath.Join(dir, FlowsDirName)
	if err := os.MkdirAll(flowsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"id": "00001", "method": "GET", "scheme": "http", "host": "example.com", "port": 80, "path": "/", "browser_id": null, "status_code": 200, "total_duration_ms": 1.0, "body_file": null, "body_sha256": null, "error": null}` + "\n"
	if err := os.WriteFile(filepath.Join(flowsDir, IndexName), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadRecords(dir)
	if err != nil || len(recs) != 1 || recs[0].TS != "" || recs[0].ID != "00001" {
		t.Fatalf("recs=%v err=%v", recs, err)
	}
	line, err := recs[0].MarshalLine()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(line), `"ts"`) {
		t.Fatalf("legacy record unexpectedly emitted ts: %s", line)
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

func TestCaptureResponseDecodesContentEncoding(t *testing.T) {
	plain := []byte(`{"path":"/offers","ok":true}`)
	sum := sha256.Sum256(plain)
	wantDigest := hex.EncodeToString(sum[:])

	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	_, _ = zw.Write(plain)
	_ = zw.Close()

	zenc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	zstdBytes := zenc.EncodeAll(plain, nil)
	_ = zenc.Close()

	var brBuf bytes.Buffer
	bw := brotli.NewWriter(&brBuf)
	_, _ = bw.Write(plain)
	_ = bw.Close()

	var flBuf bytes.Buffer
	fw, err := flate.NewWriter(&flBuf, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(plain)
	_ = fw.Close()

	cases := []struct {
		name     string
		encoding string
		wire     []byte
	}{
		{name: "gzip", encoding: "gzip", wire: gzBuf.Bytes()},
		{name: "zstd", encoding: "zstd", wire: zstdBytes},
		{name: "br", encoding: "br", wire: brBuf.Bytes()},
		{name: "deflate", encoding: "deflate", wire: flBuf.Bytes()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWriter(t)
			var observed *Captured
			w.SetObserver(func(_ Record, cap *Captured) {
				cp := *cap
				observed = &cp
			})
			cap := NewCapture(w)
			req := &httpx.Request{
				Method:  "GET",
				Target:  "/offers",
				Version: "HTTP/1.1",
				Host:    "example.test",
				Headers: httpx.Headers{{Name: "Host", Value: "example.test"}},
			}
			id, err := cap.Request(req, nil, "https", 443)
			if err != nil {
				t.Fatal(err)
			}
			wireCopy := append([]byte(nil), tc.wire...)
			resp := &httpx.Response{
				Version:    "HTTP/1.1",
				StatusCode: 200,
				Reason:     "OK",
				Headers: httpx.Headers{
					{Name: "Content-Type", Value: "application/json"},
					{Name: "Content-Encoding", Value: tc.encoding},
				},
				Body: wireCopy,
			}
			rec, err := cap.Response(id, resp, false)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(resp.Body, tc.wire) {
				t.Fatal("Capture.Response must not mutate resp.Body")
			}
			if rec.BodySHA256 == nil || *rec.BodySHA256 != wantDigest {
				t.Fatalf("body_sha256 = %v, want %s", rec.BodySHA256, wantDigest)
			}
			diskBody, err := os.ReadFile(rec.BodyPath(w.DataDir))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(diskBody, plain) {
				t.Fatalf("stored body = %q, want %q", diskBody, plain)
			}
			if observed == nil || !bytes.Equal(observed.Body, plain) {
				t.Fatalf("observer body = %v, want %q", observed, plain)
			}
			headBytes, err := os.ReadFile(filepath.Join(w.FlowsDir(), id, "response_headers"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.ToLower(string(headBytes)), "content-encoding: "+tc.encoding) {
				t.Fatalf("response_headers missing content-encoding: %q", headBytes)
			}
		})
	}
}
