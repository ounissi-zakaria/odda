package request

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/testfix"
)

// See ADR-0019, ADR-0020, ADR-0021.

func newWriter(t *testing.T) *flowstore.Writer {
	t.Helper()
	w := flowstore.NewWriter(t.TempDir())
	w.Init()
	return w
}

func writeRequest(t *testing.T, w *flowstore.Writer, name string, raw []byte) {
	t.Helper()
	dir := filepath.Join(w.DataDir, requestsDirName, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, requestFilename), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func requestFile(t *testing.T, w *flowstore.Writer, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(w.DataDir, requestsDirName, name, requestFilename))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func metaFile(t *testing.T, w *flowstore.Writer, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(w.DataDir, requestsDirName, name, metaFilename))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("meta.json %q: %v", b, err)
	}
	return m
}

func flowFile(t *testing.T, w *flowstore.Writer, flowID, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(w.DataDir, flowstore.FlowsDirName, flowID, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func rec(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("record is %T, want map", v)
	}
	return m
}

func str(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	s, _ := m[key].(string)
	return s
}

func bodyOf(t *testing.T, w *flowstore.Writer, r map[string]any) []byte {
	t.Helper()
	return flowFile(t, w, str(t, r, "id"), filepath.Base(str(t, r, "body_file")))
}

func records(t *testing.T, w *flowstore.Writer) []flowstore.Record {
	t.Helper()
	out, err := flowstore.ReadRecords(w.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func raceSpreadMS(t *testing.T, raceDir, id string) float64 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(raceDir, id))
	if err != nil {
		t.Fatalf("race file %s: %v", id, err)
	}
	var ts []int64
	for _, line := range strings.Fields(string(data)) {
		n, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			t.Fatalf("race line %q: %v", line, err)
		}
		ts = append(ts, n)
	}
	if len(ts) < 2 {
		t.Fatalf("race file %s has %d timestamps", id, len(ts))
	}
	lo, hi := ts[0], ts[0]
	for _, v := range ts[1:] {
		lo, hi = min(lo, v), max(hi, v)
	}
	return float64(hi-lo) / 1e6
}

func wantErr(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error containing %q, got nil", substr)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("error %q does not contain %q", err, substr)
	}
	if !errs.IsAnticipated(err) {
		t.Fatalf("error %q is not a tool parameter error", err)
	}
}

func assertContains(t *testing.T, s, substr string) {
	t.Helper()
	if !strings.Contains(s, substr) {
		t.Fatalf("%q does not contain %q", s, substr)
	}
}

func TestCloneWritesRequestAndMeta(t *testing.T) {
	w := newWriter(t)
	id, _ := w.AllocFlowID()
	raw := []byte("GET /a?body=clone-test HTTP/1.1\r\nHost: 127.0.0.1:8443\r\n\r\n")
	if err := w.WriteRequest(id, raw); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteMeta(id, flowstore.RequestMeta{Scheme: "https", Host: "127.0.0.1", Port: 8443}); err != nil {
		t.Fatal(err)
	}
	sc, err := Clone(w, id, "clone-test", false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"name": "clone-test", "path": filepath.Join(w.DataDir, "requests", "clone-test"), "flow_id": id, "scheme": "https", "host": "127.0.0.1", "port": 8443}
	if fmt.Sprint(sc) != fmt.Sprint(want) {
		t.Fatalf("clone result %v, want %v", sc, want)
	}
	if got := requestFile(t, w, "clone-test"); !bytes.Equal(got, raw) {
		t.Fatalf("cloned request %q, want %q", got, raw)
	}
	if meta := metaFile(t, w, "clone-test"); fmt.Sprint(meta) != "map[host:127.0.0.1 port:8443 scheme:https]" {
		t.Fatalf("meta %v", meta)
	}
	if fi, _ := os.Stat(filepath.Join(w.DataDir, "requests", "clone-test", requestFilename)); fi.Mode().Perm() != 0o644 {
		t.Fatalf("cloned request mode %v, want 0644", fi.Mode().Perm())
	}
}

func TestCloneCollisionThenForceOverwrites(t *testing.T) {
	w := newWriter(t)
	id, _ := w.AllocFlowID()
	w.WriteRequest(id, []byte("GET /first HTTP/1.1\r\nHost: a\r\n\r\n"))
	w.WriteMeta(id, flowstore.RequestMeta{Scheme: "http", Host: "a", Port: 80})
	if _, err := Clone(w, id, "clone-force", false); err != nil {
		t.Fatal(err)
	}
	_, err := Clone(w, id, "clone-force", false)
	wantErr(t, err, "Request 'clone-force' already exists. Use force to overwrite.")
	id2, _ := w.AllocFlowID()
	w.WriteRequest(id2, []byte("GET /second HTTP/1.1\r\nHost: b\r\n\r\n"))
	w.WriteMeta(id2, flowstore.RequestMeta{Scheme: "http", Host: "b", Port: 81})
	sc, err := Clone(w, id2, "clone-force", true)
	if err != nil {
		t.Fatal(err)
	}
	if sc["flow_id"] != id2 || sc["host"] != "b" || sc["port"] != 81 {
		t.Fatalf("force clone %v", sc)
	}
	if got := requestFile(t, w, "clone-force"); !strings.HasPrefix(string(got), "GET /second ") {
		t.Fatalf("request after force: %q", got)
	}
}

func TestCloneMissingFiles(t *testing.T) {
	w := newWriter(t)
	_, err := Clone(w, "00042", "no-flow", false)
	wantErr(t, err, "Flow 00042 not found or has no request file")
	id, _ := w.AllocFlowID()
	w.WriteRequest(id, []byte("GET / HTTP/1.1\r\n\r\n"))
	_, err = Clone(w, id, "no-meta", false)
	wantErr(t, err, "Flow "+id+" has no meta.json sidecar. This flow was captured by an older odda version; re-capture it.")
}

func TestNewCreatesEmptyRequestAndMeta(t *testing.T) {
	w := newWriter(t)
	sc, err := New(w, "h1-test", "127.0.0.1", "https", nil, []byte("\r\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"name": "h1-test", "path": filepath.Join(w.DataDir, "requests", "h1-test"), "scheme": "https", "host": "127.0.0.1", "port": 443}
	if fmt.Sprint(sc) != fmt.Sprint(want) {
		t.Fatalf("new result %v, want %v", sc, want)
	}
	if fi, _ := os.Stat(filepath.Join(w.DataDir, "requests", "h1-test", requestFilename)); fi.Size() != 0 {
		t.Fatalf("request file not empty")
	}
	meta := metaFile(t, w, "h1-test")
	if fmt.Sprint(meta) != "map[host:127.0.0.1 port:443 scheme:https]" {
		t.Fatalf("meta %v", meta)
	}
	if raw, _ := os.ReadFile(filepath.Join(w.DataDir, "requests", "h1-test", metaFilename)); string(raw) != `{"scheme": "https", "host": "127.0.0.1", "port": 443}` {
		t.Fatalf("meta.json bytes %q", raw)
	}

	sc, err = New(w, "plain", "example.test", "HTTP", new(8080), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if sc["scheme"] != "http" || sc["port"] != 8080 {
		t.Fatalf("plain %v", sc)
	}
	sc, err = New(w, "dflt", "example.test", "http", nil, nil, false)
	if sc["port"] != 80 {
		t.Fatalf("default http port %v", sc)
	}
	_, err = New(w, "dflt", "example.test", "http", nil, nil, false)
	wantErr(t, err, "already exists")
	sc, err = New(w, "dflt", "example.test", "http", nil, nil, true)
	if sc["port"] != 80 {
		t.Fatalf("forced %v", sc)
	}
}

func TestNewRejectsProtocol(t *testing.T) {
	w := newWriter(t)
	_, err := New(w, "x", "h", "ftp", nil, nil, false)
	wantErr(t, err, "protocol must be 'http' or 'https', got 'ftp'")
	if _, statErr := os.Stat(filepath.Join(w.DataDir, "requests")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a rejected protocol must not create the requests dir: %v", statErr)
	}
}

func assertFlowTS(t *testing.T, sc map[string]any) {
	t.Helper()
	ts, _ := sc["ts"].(string)
	if len(ts) != len(flowstore.TSLayout) {
		t.Errorf("ts %v", sc["ts"])
		return
	}
	if _, err := time.Parse(flowstore.TSLayout, ts); err != nil {
		t.Errorf("ts %q: %v", ts, err)
	}
}

func TestSendH1TLSRecordsFlow(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	if _, err := New(w, "h1-test", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false); err != nil {
		t.Fatal(err)
	}
	writeRequest(t, w, "h1-test", []byte(fmt.Sprintf("GET /a?body=h1-send-test&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nAccept: */*\r\n\r\n", dyn.Port)))

	sc, err := Send(w, "h1-test", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || sc["error"] != nil {
		t.Fatalf("send result %v", sc)
	}
	fid := str(t, sc, "id")
	if got := bodyOf(t, w, sc); string(got) != "h1-send-test" {
		t.Fatalf("body %q", got)
	}
	if got := flowFile(t, w, fid, requestFilename); !bytes.Contains(got, []byte("HTTP/1.1")) {
		t.Fatalf("stored request %q", got)
	}
	want := map[string]any{
		"id": fid, "method": "GET", "scheme": "https", "host": "127.0.0.1", "port": dyn.Port,
		"path": "/a?body=h1-send-test&status=200&header=Content-Type:application/json", "browser_id": nil,
		"status_code": 200, "body_file": "flows/" + fid + "/response_body.json", "error": nil,
	}
	for k, v := range want {
		if fmt.Sprint(sc[k]) != fmt.Sprint(v) {
			t.Errorf("%s = %v, want %v", k, sc[k], v)
		}
	}
	assertFlowTS(t, sc)
	if sha, _ := sc["body_sha256"].(string); len(sha) != 64 {
		t.Errorf("body_sha256 %v", sha)
	}
	if d, _ := sc["total_duration_ms"].(float64); !(d >= 0) {
		t.Errorf("total_duration_ms %v", sc["total_duration_ms"])
	}
	if len(sc) != 13 {
		t.Errorf("record has %d keys: %v", len(sc), sc)
	}
	stored := records(t, w)
	if len(stored) != 1 || stored[0].ID != fid || stored[0].TS != sc["ts"] || stored[0].StatusCode == nil || *stored[0].StatusCode != 200 || stored[0].Error != nil {
		t.Fatalf("flows.jsonl %v", stored)
	}
	if head := flowFile(t, w, fid, "response_headers"); !bytes.HasPrefix(head, []byte("HTTP/1.1 200 OK\r\n")) {
		t.Fatalf("response head %q", head)
	}
}

func TestSendH1PlainHTTP(t *testing.T) {
	dyn := testfix.WSEchoPlain(t)
	w := newWriter(t)
	New(w, "plain", "127.0.0.1", "http", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "plain", []byte(fmt.Sprintf("POST /a?body=plain-ok&status=201 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello", dyn.Port)))
	sc, err := Send(w, "plain", SendOptions{Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 201 || string(bodyOf(t, w, sc)) != "plain-ok" || sc["scheme"] != "http" || sc["method"] != "POST" {
		t.Fatalf("plain send %v", sc)
	}
}

func TestSendH2NegotiatedWhenRequestLineSaysHTTP2(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "h2-test", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "h2-test", []byte("GET /a?body=h2-send-test&status=200&header=Content-Type:application/json HTTP/2\r\nuser-agent: odda-test\r\naccept: */*\r\n\r\n"))

	sc, err := Send(w, "h2-test", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || sc["error"] != nil {
		t.Fatalf("h2 send %v", sc)
	}
	if got := bodyOf(t, w, sc); string(got) != "h2-send-test" {
		t.Fatalf("body %q", got)
	}
	fid := str(t, sc, "id")
	head := flowFile(t, w, fid, "response_headers")
	if !bytes.HasPrefix(head, []byte("HTTP/2 200 OK\r\n")) || !bytes.HasSuffix(head, []byte("\r\n\r\n")) || !bytes.Contains(head, []byte("\r\ncontent-type: application/json\r\n")) {
		t.Fatalf("response head %q", head)
	}
	if sc["body_file"] != "flows/"+fid+"/response_body.json" {
		t.Fatalf("body_file %v", sc["body_file"])
	}
}

func TestSendH2TranslatesHeaders(t *testing.T) {
	srv := tlsRecordingServer(t, alpnH2)
	w := newWriter(t)
	New(w, "h2-hdrs", "127.0.0.1", "https", &srv.port, []byte("\r\n"), false)
	writeRequest(t, w, "h2-hdrs", []byte(fmt.Sprintf("POST /a?body=h2-headers&status=200 HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Type: text/plain\r\nX-Pad:  padded  \r\nConnection: close\r\nTransfer-Encoding: chunked\r\nKeep-Alive: timeout=5\r\nUpgrade: h2c\r\nProxy-Connection: keep-alive\r\nAuthorization: Basic abc\r\nContent-Length: 5\r\n\r\nhello", srv.port)))
	sc, err := Send(w, "h2-hdrs", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 {
		t.Fatalf("send %v", sc)
	}
	seen := srv.handler.requests()
	if len(seen) != 1 {
		t.Fatalf("server saw %d requests", len(seen))
	}
	r := seen[0]
	if r.proto != "HTTP/2.0" || r.method != "POST" || r.path != "/a?body=h2-headers&status=200" {
		t.Errorf("request line %s %s %s", r.method, r.path, r.proto)
	}
	if want := "127.0.0.1:" + strconv.Itoa(srv.port) + ":" + strconv.Itoa(srv.port); r.header.Get("Host") != "" || r.authority != want {
		t.Errorf("authority %q, want %q; host header %q", r.authority, want, r.header.Get("Host"))
	}
	for _, dropped := range []string{"Connection", "Transfer-Encoding", "Keep-Alive", "Upgrade", "Proxy-Connection"} {
		if len(r.header.Values(dropped)) != 0 {
			t.Errorf("%s survived into the H2 frame", dropped)
		}
	}
	if got := r.header.Get("X-Pad"); got != "padded" {
		t.Errorf("X-Pad %q, want stripped %q", got, "padded")
	}
	if got := r.header.Get("Authorization"); got != "Basic abc" {
		t.Errorf("Authorization %q", got)
	}
	if string(r.body) != "hello" {
		t.Errorf("body %q", r.body)
	}
}

func TestSendH2AuthorityDefaultsAndPortSuffix(t *testing.T) {
	srv := tlsRecordingServer(t, alpnH2)
	w := newWriter(t)
	New(w, "a1", "127.0.0.1", "https", &srv.port, []byte("\r\n"), false)
	writeRequest(t, w, "a1", []byte("GET /a?body=one HTTP/2\r\n\r\n"))
	sc, err := Send(w, "a1", SendOptions{Insecure: true, Timeout: 10})
	if err != nil || sc["status_code"] != 200 {
		t.Fatalf("send without Host header: %v %v", sc, err)
	}
	if seen := srv.handler.requests(); len(seen) != 1 || seen[0].authority != "127.0.0.1:"+strconv.Itoa(srv.port) {
		t.Fatalf("authority %q", seen[0].authority)
	}
}

func TestSendH2ALPNMismatchIsErrorFlow(t *testing.T) {
	srv := tlsRecordingServer(t, "")
	w := newWriter(t)
	New(w, "h2-noalpn", "127.0.0.1", "https", &srv.port, []byte("\r\n"), false)
	writeRequest(t, w, "h2-noalpn", []byte("GET / HTTP/2\r\n\r\n"))
	sc, err := Send(w, "h2-noalpn", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatalf("ALPN mismatch must be an error flow, got tool error %v", err)
	}
	if sc["status_code"] != nil {
		t.Fatalf("status %v", sc["status_code"])
	}
	if e := str(t, sc, "error"); e != "Server did not negotiate h2 (negotiated: None). Edit the request line to HTTP/1.1." {
		t.Fatalf("error %q", e)
	}
	if len(srv.handler.requests()) != 0 {
		t.Fatalf("server saw a request")
	}
}

func TestSendH2AgainstHTTP1OnlyTLSIsErrorFlow(t *testing.T) {
	srv := tlsRecordingServer(t, alpnH1)
	w := newWriter(t)
	New(w, "h2-on-h1", "127.0.0.1", "https", &srv.port, []byte("\r\n"), false)
	writeRequest(t, w, "h2-on-h1", []byte("GET / HTTP/2\r\n\r\n"))
	sc, err := Send(w, "h2-on-h1", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatalf("handshake failure must be an error flow, got tool error %v", err)
	}
	if sc["status_code"] != nil || str(t, sc, "error") == "" {
		t.Fatalf("record %v", sc)
	}
}

func TestFixContentLengthPreservesCRLFAfterCL(t *testing.T) {
	for _, tc := range []struct {
		name   string
		line   string
		extra  string
		wantCL string
	}{
		{"h1", "HTTP/1.1", "X-Order: trailing\r\nConnection: close\r\n", "Content-Length: 8\r\nX-Order: trailing\r\n"},
		{"h2", "HTTP/2", "X-Order: trailing\r\n", "Content-Length: 6\r\nX-Order: trailing\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dyn := testfix.DynServer(t)
			w := newWriter(t)
			New(w, "cl", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
			body := "postbody"
			if tc.name == "h2" {
				body = "h2body"
			}
			writeRequest(t, w, "cl", []byte(fmt.Sprintf("POST /a?body=%s-ok&status=200&header=Content-Type:application/json %s\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/json\r\nContent-Length: 999\r\n%s\r\n%s", tc.name, tc.line, dyn.Port, tc.extra, body)))
			sc, err := Send(w, "cl", SendOptions{FixContentLength: true, Insecure: true, Timeout: 10})
			if err != nil {
				t.Fatal(err)
			}
			if sc["status_code"] != 200 {
				t.Fatalf("send %v", sc)
			}
			wire := flowFile(t, w, str(t, sc, "id"), requestFilename)
			if !bytes.Contains(wire, []byte(tc.wantCL)) {
				t.Fatalf("wire %q, want %q", wire, tc.wantCL)
			}
			if !bytes.HasSuffix(wire, []byte(body)) {
				t.Fatalf("wire body %q", wire)
			}
			if got := requestFile(t, w, "cl"); !bytes.Contains(got, []byte("Content-Length: 999")) {
				t.Fatalf("editable request was mutated: %q", got)
			}
		})
	}
}

func TestFixContentLengthAddsHeaderWhenMissing(t *testing.T) {
	dyn := testfix.WSEchoPlain(t)
	w := newWriter(t)
	New(w, "cl-add", "127.0.0.1", "http", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "cl-add", []byte(fmt.Sprintf("POST /a?body=added-ok&status=200 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n1234567", dyn.Port)))
	sc, err := Send(w, "cl-add", SendOptions{FixContentLength: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	wire := flowFile(t, w, str(t, sc, "id"), requestFilename)
	if !bytes.Contains(wire, []byte("Connection: close\r\nContent-Length: 7\r\n\r\n1234567")) {
		t.Fatalf("wire %q", wire)
	}
}

func TestFixContentLengthH2BodyStillNeedsLength(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "h2-nocl", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "h2-nocl", []byte("POST /a?body=nocl-ok&status=200 HTTP/2\r\n\r\nabc"))
	sc, err := Send(w, "h2-nocl", SendOptions{FixContentLength: true, Insecure: true, Timeout: 10})
	if err != nil || sc["status_code"] != 200 {
		t.Fatalf("send %v %v", sc, err)
	}
	wire := flowFile(t, w, str(t, sc, "id"), requestFilename)
	if !bytes.HasSuffix(wire, []byte("Content-Length: 3\r\n\r\nabc")) {
		t.Fatalf("wire %q", wire)
	}
}

func TestGzipResponseIsDecoded(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "gzip-test", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "gzip-test", []byte(fmt.Sprintf("GET /a?body=gzip-decoded-ok&status=200&header=Content-Type:application/json&gzip=1 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))
	sc, err := Send(w, "gzip-test", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || string(bodyOf(t, w, sc)) != "gzip-decoded-ok" {
		t.Fatalf("gzip send %v", sc)
	}
}

func TestTLSFailureIsErrorFlowNotToolError(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "insecure-test", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "insecure-test", []byte(fmt.Sprintf("GET /?body=verified HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))

	sc, err := Send(w, "insecure-test", SendOptions{Timeout: 5})
	if err != nil {
		t.Fatalf("TLS failure must be an error flow, got tool error %v", err)
	}
	if sc["status_code"] != nil {
		t.Fatalf("status %v", sc["status_code"])
	}
	errMsg := str(t, sc, "error")
	if errMsg == "" {
		t.Fatal("empty error message")
	}
	assertFlowTS(t, sc)
	if _, ok := sc["body_sha256"]; ok {
		t.Errorf("error record carries body_sha256")
	}
	if len(sc) != 12 {
		t.Errorf("error record has %d keys: %v", len(sc), sc)
	}
	if got := flowFile(t, w, str(t, sc, "id"), "error"); string(got) != errMsg {
		t.Errorf("error file %q vs record %q", got, errMsg)
	}

	sc, err = Send(w, "insecure-test", SendOptions{Insecure: true, Timeout: 5})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || string(bodyOf(t, w, sc)) != "verified" {
		t.Fatalf("insecure send %v", sc)
	}
}

func TestConnectionCloseWithoutResponseIsErrorFlow(t *testing.T) {
	srv := testfix.CloseWithoutResponseServer(t)
	w := newWriter(t)
	New(w, "close-no-resp", "127.0.0.1", "http", &srv.Port, []byte("\r\n"), false)
	writeRequest(t, w, "close-no-resp", []byte("GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"))
	sc, err := Send(w, "close-no-resp", SendOptions{Timeout: 5})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != nil {
		t.Fatalf("status %v", sc["status_code"])
	}
	if e := str(t, sc, "error"); !strings.Contains(e, "connection closed") {
		t.Fatalf("error %q", e)
	}
}

func TestNoBodyResponsesReturnImmediately(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	for name, line := range map[string]string{
		"head": fmt.Sprintf("HEAD /a?body=head HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", dyn.Port),
		"204":  fmt.Sprintf("GET /a?status=204 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", dyn.Port),
		"304":  fmt.Sprintf("GET /a?status=304 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", dyn.Port),
	} {
		New(w, name, "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
		writeRequest(t, w, name, []byte(line))
	}
	for _, name := range []string{"head", "204", "304"} {
		start := time.Now()
		sc, err := Send(w, name, SendOptions{Insecure: true, Timeout: 10})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]int{"head": 200, "204": 204, "304": 304}[name]
		if sc["status_code"] != want {
			t.Errorf("%s: %v", name, sc)
		}
		if len(bodyOf(t, w, sc)) != 0 {
			t.Errorf("%s: body not empty", name)
		}
		if time.Since(start) > 5*time.Second {
			t.Errorf("%s: took %s; the reader must not wait for a body", name, time.Since(start))
		}
	}
}

func TestZeroContentLengthOnKeepAliveReturnsImmediately(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "cl0", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "cl0", []byte(fmt.Sprintf("GET /a?body= HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", dyn.Port)))
	start := time.Now()
	sc, err := Send(w, "cl0", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || len(bodyOf(t, w, sc)) != 0 {
		t.Fatalf("send %v", sc)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("Content-Length: 0 frames an empty body; the reader must not wait for the deadline, took %s", time.Since(start))
	}
}

func TestBareBodyHalfClosesOnSingleSend(t *testing.T) {
	dyn := testfix.WSEchoPlain(t)
	w := newWriter(t)
	New(w, "bare", "127.0.0.1", "http", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "bare", []byte(fmt.Sprintf("POST /a?body=bare-ok&status=200 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\nhello", dyn.Port)))
	sc, err := Send(w, "bare", SendOptions{Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || string(bodyOf(t, w, sc)) != "bare-ok" {
		t.Fatalf("bare body send %v", sc)
	}
}

func TestSendRejectsMissingOrEmptyRequests(t *testing.T) {
	w := newWriter(t)
	_, err := Send(w, "nope", SendOptions{Timeout: 5})
	wantErr(t, err, "Request 'nope' not found")
	New(w, "empty-test", "127.0.0.1", "https", nil, []byte("\r\n"), false)
	_, err = Send(w, "empty-test", SendOptions{Timeout: 5})
	wantErr(t, err, "Request file is empty")
	if err := os.MkdirAll(filepath.Join(w.DataDir, requestsDirName, "stray"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = Send(w, "stray", SendOptions{Timeout: 5})
	wantErr(t, err, "Request 'stray' not found")
	_, err = Send(w, "", SendOptions{Timeout: 5})
	wantErr(t, err, "Request '' not found")
	if err := os.WriteFile(filepath.Join(w.DataDir, requestsDirName, "afile"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Send(w, "afile/x", SendOptions{Timeout: 5})
	wantErr(t, err, "Request 'afile/x' not found")
	if len(records(t, w)) != 0 {
		t.Fatalf("a rejected send must not record a flow")
	}
}

func TestSendRejectsMalformedRequestLine(t *testing.T) {
	w := newWriter(t)
	New(w, "bad", "127.0.0.1", "https", nil, []byte("\r\n"), false)
	writeRequest(t, w, "bad", []byte("\r\nGET / HTTP/1.1\r\n\r\n"))
	_, err := Send(w, "bad", SendOptions{Timeout: 5})
	wantErr(t, err, "Empty request — no request line")
	writeRequest(t, w, "bad", []byte("GET /\r\nHost: a\r\n\r\n"))
	_, err = Send(w, "bad", SendOptions{Timeout: 5})
	wantErr(t, err, "Invalid request line: 'GET /'")
}

func TestMultiNameSequentialTwoRecords(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	for n, body := range map[string]string{"pipe-a": "pipe-a-ok", "pipe-b": "pipe-b-ok"} {
		New(w, n, "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
		writeRequest(t, w, n, []byte(fmt.Sprintf("GET /a?body=%s&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", body, dyn.Port)))
	}
	recs, err := SendMultiName(w, []string{"pipe-a", "pipe-b"}, SendOptions{Insecure: true, Timeout: 10}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("%d records", len(recs))
	}
	a, b := rec(t, recs[0]), rec(t, recs[1])
	if a["id"] == b["id"] || a["status_code"] != 200 || b["status_code"] != 200 {
		t.Fatalf("pipeline %v %v", a, b)
	}
	if string(bodyOf(t, w, a)) != "pipe-a-ok" || string(bodyOf(t, w, b)) != "pipe-b-ok" {
		t.Fatalf("bodies out of order")
	}
	if stored := records(t, w); len(stored) != 2 || stored[0].ID != a["id"] || stored[1].ID != b["id"] {
		t.Fatalf("flows.jsonl order %v", stored)
	}
}

func TestPipeliningCleanKeepAlive(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	names := []string{"pipe-clean-1", "pipe-clean-2", "pipe-clean-3"}
	for _, n := range names {
		New(w, n, "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
		writeRequest(t, w, n, []byte(fmt.Sprintf("GET /a?body=%s-ok&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", strings.ReplaceAll(n, "pipe-clean", "pc"), dyn.Port)))
	}
	recs, err := SendMultiName(w, names, SendOptions{Insecure: true, Timeout: 10}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("%d records", len(recs))
	}
	for i, v := range recs {
		r := rec(t, v)
		if r["status_code"] != 200 || r["error"] != nil {
			t.Fatalf("record %d: %v", i, r)
		}
		if want := "pc-" + strconv.Itoa(i+1) + "-ok"; string(bodyOf(t, w, r)) != want {
			t.Fatalf("record %d body %q, want %q", i, bodyOf(t, w, r), want)
		}
	}
}

func TestMultiNameRejections(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	for _, n := range []string{"pipe-a", "h2-in-pipe", "bare-body"} {
		New(w, n, "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	}
	writeRequest(t, w, "pipe-a", []byte(fmt.Sprintf("GET /a?body=pipe-a-ok HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", dyn.Port)))
	writeRequest(t, w, "h2-in-pipe", []byte(fmt.Sprintf("GET /a?body=h2-no HTTP/2\r\nHost: 127.0.0.1:%d\r\n\r\n", dyn.Port)))
	writeRequest(t, w, "bare-body", []byte(fmt.Sprintf("POST / HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\nhello", dyn.Port)))

	_, err := SendMultiName(w, []string{"pipe-a", "pipe-a"}, SendOptions{FixContentLength: true, Insecure: true}, false)
	wantErr(t, err, "smuggling")
	_, err = SendMultiName(w, []string{"pipe-a", "h2-in-pipe"}, SendOptions{Insecure: true, Timeout: 10}, false)
	wantErr(t, err, "mix")
	_, err = SendMultiName(w, []string{"bare-body", "pipe-a"}, SendOptions{Insecure: true, Timeout: 10}, false)
	wantErr(t, err, "Content-Length")
	_, err = SendMultiName(w, []string{"pipe-a"}, SendOptions{Insecure: true}, false)
	wantErr(t, err, "multi-name send requires at least two names")
	_, err = SendMultiName(w, []string{"pipe-a", "missing"}, SendOptions{Insecure: true}, false)
	wantErr(t, err, "Request 'missing' not found")
	if len(records(t, w)) != 0 {
		t.Fatalf("rejected pipelines must not record flows")
	}
}

func TestMultiNameConnectFailAbortsBothRecords(t *testing.T) {
	w := newWriter(t)
	for n, body := range map[string]string{"pipe-hang-a": "x", "pipe-hang-b": "y"} {
		New(w, n, "127.0.0.1", "https", new(1), []byte("\r\n"), false)
		writeRequest(t, w, n, []byte("GET /a?body="+body+" HTTP/1.1\r\nHost: 127.0.0.1:1\r\nConnection: keep-alive\r\n\r\n"))
	}
	recs, err := SendMultiName(w, []string{"pipe-hang-a", "pipe-hang-b"}, SendOptions{Insecure: true, Timeout: 3}, false)
	if err != nil {
		t.Fatal(err)
	}
	a, b := rec(t, recs[0]), rec(t, recs[1])
	if a["status_code"] != nil || b["status_code"] != nil || str(t, a, "error") == "" || str(t, b, "error") == "" {
		t.Fatalf("connect fail records %v %v", a, b)
	}
	if want := "aborted: step 1 failed (" + str(t, a, "error") + ")"; str(t, b, "error") != want {
		t.Fatalf("second record error %q, want %q", str(t, b, "error"), want)
	}
	if got := records(t, w); len(got) != 2 {
		t.Fatalf("%d flows recorded, want 2", len(got))
	}
}

func TestMultiNameMidSequenceClose(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "pipe-close-1", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	New(w, "pipe-close-2", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "pipe-close-1", []byte(fmt.Sprintf("GET /a?body=step1-ok&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))
	writeRequest(t, w, "pipe-close-2", []byte(fmt.Sprintf("GET /a?body=step2 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", dyn.Port)))
	recs, err := SendMultiName(w, []string{"pipe-close-1", "pipe-close-2"}, SendOptions{Insecure: true, Timeout: 10}, false)
	if err != nil {
		t.Fatal(err)
	}
	a, b := rec(t, recs[0]), rec(t, recs[1])
	if a["status_code"] != 200 || a["error"] != nil || string(bodyOf(t, w, a)) != "step1-ok" {
		t.Fatalf("step 1 %v", a)
	}
	if b["status_code"] != nil {
		t.Fatalf("step 2 %v", b)
	}
	if e := str(t, b, "error"); !strings.Contains(e, "connection closed before response headers") {
		t.Fatalf("step 2 error %q", e)
	}
}

func TestPipeliningCloseAbortTriad(t *testing.T) {
	caf := testfix.CloseAfterFirstServer(t)
	w := newWriter(t)
	for _, n := range []string{"pipe-abort-1", "pipe-abort-2", "pipe-abort-3"} {
		New(w, n, "127.0.0.1", "http", &caf.Port, []byte("\r\n"), false)
	}
	writeRequest(t, w, "pipe-abort-1", []byte("GET /a?body=pa1-ok&status=200 HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"))
	for n, path := range map[string]string{"pipe-abort-2": "/b", "pipe-abort-3": "/c"} {
		writeRequest(t, w, n, []byte("GET "+path+" HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: keep-alive\r\n\r\n"))
	}
	recs, err := SendMultiName(w, []string{"pipe-abort-1", "pipe-abort-2", "pipe-abort-3"}, SendOptions{Timeout: 10}, true)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := rec(t, recs[0]), rec(t, recs[1]), rec(t, recs[2])
	if a["status_code"] != 200 || a["error"] != nil || string(bodyOf(t, w, a)) != "pa1-ok" {
		t.Fatalf("step 1 %v", a)
	}
	if b["status_code"] != nil || str(t, b, "error") != "connection closed before response headers" {
		t.Fatalf("step 2 %v", b)
	}
	if c["status_code"] != nil || !strings.HasPrefix(str(t, c, "error"), "aborted: step 2 failed (connection closed before response headers)") {
		t.Fatalf("step 3 %v", c)
	}
}

func TestRepeatH2FiveConcurrentCopies(t *testing.T) {
	raceDir := t.TempDir()
	dyn := testfix.DynServerWithRaceDir(t, raceDir)
	w := newWriter(t)
	New(w, "h2-race", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "h2-race", []byte("GET /a?body=ok&status=200&header=Content-Type:application/json&race=h2 HTTP/2\r\nuser-agent: odda-test\r\naccept: */*\r\n\r\n"))
	recs, err := SendRepeat(w, "h2-race", 5, SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, v := range recs {
		r := rec(t, v)
		if r["status_code"] != 200 {
			t.Fatalf("record %v", r)
		}
		ids[str(t, r, "id")] = true
	}
	if len(recs) != 5 || len(ids) != 5 {
		t.Fatalf("%d records, %d distinct ids", len(recs), len(ids))
	}
	if spread := raceSpreadMS(t, raceDir, "h2"); spread >= 50 {
		t.Fatalf("5 H2 streams spread %.1f ms", spread)
	}
}

func TestRepeatH1ParallelConnections(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "h1-race", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "h1-race", []byte(fmt.Sprintf("GET /a?body=ok&status=200&header=Content-Type:application/json&race=h1 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))
	recs, err := SendRepeat(w, "h1-race", 5, SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range recs {
		if r := rec(t, v); r["status_code"] != 200 {
			t.Fatalf("record %v", r)
		}
	}
}

func TestRepeatH2PostBodySinglePacket(t *testing.T) {
	raceDir := t.TempDir()
	dyn := testfix.DynServerWithRaceDir(t, raceDir)
	w := newWriter(t)
	New(w, "h2-post", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "h2-post", []byte(fmt.Sprintf("POST /a?body=posted&status=200&header=Content-Type:application/json&race=h2post HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 10\r\n\r\ncoupon=X20", dyn.Port)))
	recs, err := SendRepeat(w, "h2-post", 4, SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range recs {
		if r := rec(t, v); r["status_code"] != 200 {
			t.Fatalf("record %v", r)
		}
	}
	if spread := raceSpreadMS(t, raceDir, "h2post"); spread >= 50 {
		t.Fatalf("4 H2 POST streams spread %.1f ms", spread)
	}
}

func TestRepeatH2LargeBody(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "h2-big", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	body := bytes.Repeat([]byte("x"), 4096)
	writeRequest(t, w, "h2-big", append([]byte(fmt.Sprintf("POST /a?body=big-ok&status=200&header=Content-Type:text/plain&race=h2big HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n", dyn.Port, len(body))), body...))
	recs, err := SendRepeat(w, "h2-big", 3, SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range recs {
		r := rec(t, v)
		if r["status_code"] != 200 || string(bodyOf(t, w, r)) != "big-ok" {
			t.Fatalf("record %v", r)
		}
	}
}

func TestRepeatFixContentLengthAllowed(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "cl-repeat", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	writeRequest(t, w, "cl-repeat", []byte(fmt.Sprintf("POST /a?body=cl-rep-ok&status=200&header=Content-Type:application/json HTTP/2\r\nHost: 127.0.0.1:%d\r\nContent-Type: application/json\r\nContent-Length: 999\r\n\r\n{\"k\":\"v\"}", dyn.Port)))
	recs, err := SendRepeat(w, "cl-repeat", 3, SendOptions{FixContentLength: true, Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range recs {
		r := rec(t, v)
		if r["status_code"] != 200 {
			t.Fatalf("record %v", r)
		}
		if wire := flowFile(t, w, str(t, r, "id"), requestFilename); !bytes.Contains(wire, []byte("Content-Length: 9\r\n")) {
			t.Fatalf("wire %q", wire)
		}
	}
}

func TestRepeatBelowTwoIsRejected(t *testing.T) {
	w := newWriter(t)
	New(w, "h2-race", "127.0.0.1", "https", nil, []byte("\r\n"), false)
	_, err := SendRepeat(w, "h2-race", 1, SendOptions{Insecure: true})
	wantErr(t, err, "repeat must be >= 2 (got 1); for a single request use `request_send` with one name and no repeat")
}

func TestH2MultinameConcurrentStreams(t *testing.T) {
	raceDir := t.TempDir()
	dyn := testfix.DynServerWithRaceDir(t, raceDir)
	w := newWriter(t)
	for n, req := range map[string]struct{ path, body string }{
		"h2-a": {"/a", "aaa"}, "h2-b": {"/b", "bbb"}, "h2-c": {"/c", "ccc"},
	} {
		New(w, n, "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
		writeRequest(t, w, n, []byte(fmt.Sprintf("GET %s?body=%s&status=200&header=Content-Type:application/json&race=h2mn HTTP/2\r\nuser-agent: odda-test\r\n\r\n", req.path, req.body)))
	}
	recs, err := SendMultiName(w, []string{"h2-a", "h2-b", "h2-c"}, SendOptions{Insecure: true, Timeout: 10}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("%d records", len(recs))
	}
	ids := map[string]bool{}
	for i, v := range recs {
		r := rec(t, v)
		if r["status_code"] != 200 {
			t.Fatalf("record %d: %v", i, r)
		}
		ids[str(t, r, "id")] = true
	}
	if len(ids) != 3 {
		t.Fatalf("ids not distinct: %v", recs)
	}
	if string(bodyOf(t, w, rec(t, recs[0]))) != "aaa" {
		t.Fatalf("first record body %q", bodyOf(t, w, rec(t, recs[0])))
	}
	if spread := raceSpreadMS(t, raceDir, "h2mn"); spread >= 50 {
		t.Fatalf("3 H2 streams spread %.1f ms", spread)
	}
}

func TestH1MultinameStaysSequential(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	for n, body := range map[string]string{"h1-a": "h1a", "h1-b": "h1b"} {
		New(w, n, "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
		writeRequest(t, w, n, []byte(fmt.Sprintf("GET /a?body=%s&status=200&header=Content-Type:application/json HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", body, dyn.Port)))
	}
	recs, err := SendMultiName(w, []string{"h1-a", "h1-b"}, SendOptions{Insecure: true, Timeout: 10}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || rec(t, recs[0])["status_code"] != 200 || rec(t, recs[1])["status_code"] != 200 {
		t.Fatalf("records %v", recs)
	}
	if string(bodyOf(t, w, rec(t, recs[0]))) != "h1a" || string(bodyOf(t, w, rec(t, recs[1]))) != "h1b" {
		t.Fatalf("bodies out of order")
	}
}

func TestH2MultinameRejections(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	for _, n := range []string{"h2-a", "h2-b", "h1-a"} {
		New(w, n, "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	}
	writeRequest(t, w, "h2-a", []byte("GET /a?body=aaa&status=200 HTTP/2\r\nuser-agent: odda-test\r\n\r\n"))
	writeRequest(t, w, "h2-b", []byte("GET /b?body=bbb&status=200 HTTP/2\r\nuser-agent: odda-test\r\n\r\n"))
	writeRequest(t, w, "h1-a", []byte(fmt.Sprintf("GET /a?body=h1a&status=200 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: keep-alive\r\n\r\n", dyn.Port)))

	_, err := SendMultiName(w, []string{"h1-a", "h2-a"}, SendOptions{Insecure: true, Timeout: 10}, false)
	wantErr(t, err, "mix")
	_, err = SendMultiName(w, []string{"h2-a", "h2-b"}, SendOptions{Insecure: true, Timeout: 10}, true)
	wantErr(t, err, "pipelining is HTTP/1.1 multi-name only (send-all-then-read-all sequential); HTTP/2 multi-name already sends as concurrent streams — drop pipelining for H2")
}

func scriptedH2Server(t *testing.T, script map[uint32]string, goaway bool) *recordingServer {
	t.Helper()
	ln := listen(t)
	cfg := &tls.Config{Certificates: []tls.Certificate{newTestCert(t)}, NextProtos: []string{alpnH2}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				tc := tls.Server(c, cfg)
				if err := tc.Handshake(); err != nil {
					return
				}
				scriptedH2(tc, script, goaway)
			}()
		}
	}()
	return &recordingServer{host: "127.0.0.1", port: ln.Addr().(*net.TCPAddr).Port}
}

func scriptedH2(c net.Conn, script map[uint32]string, goaway bool) {
	br := bufio.NewReaderSize(c, readChunk)
	if _, err := io.ReadFull(br, make([]byte, len(clientPreface))); err != nil {
		return
	}
	fr := http2.NewFramer(c, br)
	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			return
		}
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				_ = fr.WriteSettingsAck()
			}
		case *http2.HeadersFrame:
			switch script[f.StreamID] {
			case "ok":
				block.Reset()
				_ = enc.WriteField(hpack.HeaderField{Name: ":status", Value: "200"})
				_ = fr.WriteHeaders(http2.HeadersFrameParam{StreamID: f.StreamID, BlockFragment: block.Bytes(), EndHeaders: true})
				_ = fr.WriteData(f.StreamID, true, []byte("ok"))
			case "rst":
				_ = fr.WriteRSTStream(f.StreamID, http2.ErrCodeCancel)
			}
			if goaway {
				_ = fr.WriteGoAway(f.StreamID, http2.ErrCodeEnhanceYourCalm, nil)
			}
		}
	}
}

func TestH2MultinamePerStreamIsolation(t *testing.T) {
	srv := scriptedH2Server(t, map[uint32]string{1: "ok", 3: "rst", 5: "hang"}, false)
	w := newWriter(t)
	for _, n := range []string{"h2-a", "h2-b", "h2-c"} {
		New(w, n, "127.0.0.1", "https", &srv.port, []byte("\r\n"), false)
		writeRequest(t, w, n, []byte("GET /a?body="+n+" HTTP/2\r\n\r\n"))
	}
	recs, err := SendMultiName(w, []string{"h2-a", "h2-b", "h2-c"}, SendOptions{Insecure: true, Timeout: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := rec(t, recs[0]), rec(t, recs[1]), rec(t, recs[2])
	if a["status_code"] != 200 || string(bodyOf(t, w, a)) != "ok" {
		t.Fatalf("stream 1 %v", a)
	}
	if b["status_code"] != nil || str(t, b, "error") != "stream reset (error code 8)" {
		t.Fatalf("stream 3 %v", b)
	}
	if c["status_code"] != nil || str(t, c, "error") != "timeout waiting for H2 response" {
		t.Fatalf("stream 5 %v", c)
	}
}

func TestH2GoawayAbortsUnfinishedStreams(t *testing.T) {
	srv := scriptedH2Server(t, map[uint32]string{1: "ok", 3: "hang", 5: "hang"}, true)
	w := newWriter(t)
	for _, n := range []string{"h2-a", "h2-b", "h2-c"} {
		New(w, n, "127.0.0.1", "https", &srv.port, []byte("\r\n"), false)
		writeRequest(t, w, n, []byte("GET /a?body="+n+" HTTP/2\r\n\r\n"))
	}
	recs, err := SendMultiName(w, []string{"h2-a", "h2-b", "h2-c"}, SendOptions{Insecure: true, Timeout: 5}, false)
	if err != nil {
		t.Fatal(err)
	}
	a, b := rec(t, recs[0]), rec(t, recs[1])
	if a["status_code"] != 200 {
		t.Fatalf("finished stream %v", a)
	}
	if str(t, b, "error") != "connection terminated by server (error code 11)" {
		t.Fatalf("unfinished stream %v", b)
	}
}

func TestH2BodyOverFrameSizeIsErrorFlow(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "h2-too-big", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
	body := bytes.Repeat([]byte("y"), 20000)
	writeRequest(t, w, "h2-too-big", append([]byte(fmt.Sprintf("POST /a?body=big HTTP/2\r\nContent-Length: %d\r\n\r\n", len(body))), body...))
	sc, err := Send(w, "h2-too-big", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != nil || str(t, sc, "error") != "Cannot send frame size 20000, max frame size is 16384" {
		t.Fatalf("oversized H2 body %v", sc)
	}
}

func TestH2HeaderRejections(t *testing.T) {
	dyn := testfix.DynServer(t)
	for name, tc := range map[string]struct {
		raw     string
		message string
	}{
		"te":            {"GET /a HTTP/2\r\nHost: h\r\nte: chunked\r\n\r\n", "Invalid value for TE header: b'chunked'"},
		"empty-path":    {"GET  HTTP/2\r\nHost: h\r\n\r\n", "An empty :path header is forbidden"},
		"empty-name":    {"GET /a HTTP/2\r\nHost: h\r\n: value\r\n\r\n", "index out of range"},
		"host-mismatch": {"GET /a HTTP/2\r\nHost: h\r\n Host: other\r\n\r\n", "Request header block has mismatched :authority and Host headers: b'h:" + strconv.Itoa(dyn.Port) + "' / b'other'"},
	} {
		w := newWriter(t)
		New(w, "x", "127.0.0.1", "https", &dyn.Port, []byte("\r\n"), false)
		writeRequest(t, w, "x", []byte(tc.raw))
		sc, err := Send(w, "x", SendOptions{Insecure: true, Timeout: 5})
		if err != nil {
			t.Fatalf("%s: header rejection must be an error flow, got %v", name, err)
		}
		if str(t, sc, "error") != tc.message {
			t.Errorf("%s: error %q, want %q", name, str(t, sc, "error"), tc.message)
		}
	}
}

func TestH2ConnectionErrorRecordsEveryRepeat(t *testing.T) {
	srv := tlsRecordingServer(t, alpnH1)
	w := newWriter(t)
	New(w, "h2-on-h1", "127.0.0.1", "https", &srv.port, []byte("\r\n"), false)
	writeRequest(t, w, "h2-on-h1", []byte("GET / HTTP/2\r\n\r\n"))
	recs, err := SendRepeat(w, "h2-on-h1", 3, SendOptions{Insecure: true, Timeout: 5})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range recs {
		r := rec(t, v)
		if r["status_code"] != nil || str(t, r, "error") == "" {
			t.Fatalf("record %v", r)
		}
	}
}

func TestH2LineTerminatorDefaultRejectsCRLFInPath(t *testing.T) {
	cert, key := testfix.SelfSignedCert(t)
	echo := testfix.EchoPathH2Server(t, cert, key)
	w := newWriter(t)
	New(w, "smuggle-default", "127.0.0.1", "https", &echo.Port, []byte("\r\n"), true)
	writeRequest(t, w, "smuggle-default", []byte(fmt.Sprintf("GET /foo\r\nX-Evil:yes HTTP/2\r\nHost: 127.0.0.1:%d\r\n\r\n", echo.Port)))
	_, err := Send(w, "smuggle-default", SendOptions{Insecure: true, Timeout: 10})
	wantErr(t, err, "Invalid request line")
}

func TestH2CustomLineTerminatorPreservesCRLFIntoFrame(t *testing.T) {
	cert, key := testfix.SelfSignedCert(t)
	echo := testfix.EchoPathH2Server(t, cert, key)
	w := newWriter(t)
	New(w, "h2smuggle", "127.0.0.1", "https", &echo.Port, []byte{0}, true)
	if meta := metaFile(t, w, "h2smuggle"); fmt.Sprint(meta["line_terminator"]) != "[0]" {
		t.Fatalf("meta %v", meta)
	}
	writeRequest(t, w, "h2smuggle", []byte(fmt.Sprintf("GET /foo\r\nX-Evil:yes HTTP/2\x00Host: 127.0.0.1:%d\x00\x00", echo.Port)))
	sc, err := Send(w, "h2smuggle", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || sc["path"] != "/foo\r\nX-Evil:yes" {
		t.Fatalf("smuggled send %v", sc)
	}
	if body := bodyOf(t, w, sc); !bytes.Contains(body, []byte("/foo\r\nX-Evil:yes")) {
		t.Fatalf("echoed body %q", body)
	}
	if sc["body_file"] != "flows/"+str(t, sc, "id")+"/response_body.txt" {
		t.Fatalf("body_file %v", sc["body_file"])
	}
}

func TestH1IgnoresCustomLineTerminator(t *testing.T) {
	dyn := testfix.DynServer(t)
	w := newWriter(t)
	New(w, "h1-lt", "127.0.0.1", "https", &dyn.Port, []byte{0}, true)
	writeRequest(t, w, "h1-lt", []byte(fmt.Sprintf("GET /a?body=h1-lt-ok&status=200 HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nConnection: close\r\n\r\n", dyn.Port)))
	sc, err := Send(w, "h1-lt", SendOptions{Insecure: true, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || string(bodyOf(t, w, sc)) != "h1-lt-ok" {
		t.Fatalf("h1 with custom terminator %v", sc)
	}
}

func silentServer(t *testing.T) *recordingServer {
	t.Helper()
	ln := listen(t)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				for {
					if _, err := c.Read(buf); err != nil {
						return
					}
				}
			}()
		}
	}()
	return &recordingServer{host: "127.0.0.1", port: ln.Addr().(*net.TCPAddr).Port}
}

func TestServerSilenceIsBareTimeoutError(t *testing.T) {
	srv := silentServer(t)
	w := newWriter(t)
	New(w, "slow", "127.0.0.1", "http", &srv.port, []byte("\r\n"), false)
	writeRequest(t, w, "slow", []byte("GET /a HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"))
	start := time.Now()
	sc, err := Send(w, "slow", SendOptions{Timeout: 1})
	if err != nil {
		t.Fatal(err)
	}
	if str(t, sc, "error") != "TimeoutError" {
		t.Fatalf("silent server error %q", str(t, sc, "error"))
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatalf("timeout fired after %s", time.Since(start))
	}
}

func TestConnectBudgetExhaustedBeforeDial(t *testing.T) {
	srv := silentServer(t)
	w := newWriter(t)
	New(w, "late", "127.0.0.1", "http", &srv.port, []byte("\r\n"), false)
	writeRequest(t, w, "late", []byte("GET /a HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"))
	recs, err := SendMultiName(w, []string{"late", "late"}, SendOptions{Timeout: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	a, b := rec(t, recs[0]), rec(t, recs[1])
	if str(t, a, "error") != "TimeoutError" {
		t.Fatalf("first record %v", a)
	}
	if str(t, b, "error") != "aborted: step 1 failed (TimeoutError)" {
		t.Fatalf("second record %v", b)
	}
}

func TestSendThroughSOCKS5AndHTTPUpstreamTunnels(t *testing.T) {
	plain := plainRecordingServer(t)
	h2 := tlsRecordingServer(t, alpnH2)
	socksLog := filepath.Join(t.TempDir(), "socks5.jsonl")
	sp := testfix.SOCKS5Proxy(t, testfix.SOCKS5Options{
		LogPath:     socksLog,
		RequireAuth: "me:s3cr3t",
		Resolve:     map[string]string{"pivot-only.test": "127.0.0.1"},
	})
	socksURL := fmt.Sprintf("socks5://me:s3cr3t@127.0.0.1:%d", sp.Port)

	w := newWriter(t)
	New(w, "plain", "pivot-only.test", "http", &plain.port, []byte("\r\n"), false)
	writeRequest(t, w, "plain", []byte("GET /p?body=req-socks5-h1 HTTP/1.1\r\nHost: pivot-only.test\r\nConnection: close\r\n\r\n"))
	sc, err := Send(w, "plain", SendOptions{Timeout: 10, Upstream: socksURL})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || string(bodyOf(t, w, sc)) != "req-socks5-h1" {
		t.Fatalf("plain H1 via socks5: %v", sc)
	}

	New(w, "pipe1", "pivot-only.test", "http", &plain.port, []byte("\r\n"), false)
	writeRequest(t, w, "pipe1", []byte("GET /p?body=pipe-one HTTP/1.1\r\nHost: pivot-only.test\r\n\r\n"))
	New(w, "pipe2", "pivot-only.test", "http", &plain.port, []byte("\r\n"), false)
	writeRequest(t, w, "pipe2", []byte("GET /p?body=pipe-two HTTP/1.1\r\nHost: pivot-only.test\r\nConnection: close\r\n\r\n"))
	recs, err := SendMultiName(w, []string{"pipe1", "pipe2"}, SendOptions{Timeout: 10, Upstream: socksURL}, false)
	if err != nil {
		t.Fatal(err)
	}
	if string(bodyOf(t, w, rec(t, recs[0]))) != "pipe-one" || string(bodyOf(t, w, rec(t, recs[1]))) != "pipe-two" {
		t.Fatalf("H1 pipeline via socks5: %v", recs)
	}

	New(w, "h2req", "pivot-only.test", "https", &h2.port, []byte("\r\n"), false)
	writeRequest(t, w, "h2req", []byte("GET /p?body=req-socks5-h2 HTTP/2\r\nHost: pivot-only.test\r\n\r\n"))
	recs, err = SendRepeat(w, "h2req", 2, SendOptions{Insecure: true, Timeout: 10, Upstream: socksURL})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range recs {
		if string(bodyOf(t, w, rec(t, r))) != "req-socks5-h2" {
			t.Fatalf("H2 repeat[%d] via socks5: %v", i, r)
		}
	}

	rawLog, err := os.ReadFile(socksLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawLog), `"atyp": "fqdn"`) || !strings.Contains(string(rawLog), fmt.Sprintf("pivot-only.test:%d", plain.port)) {
		t.Fatalf("socks5 log missing remote fqdn: %s", string(rawLog))
	}

	fpLog := filepath.Join(t.TempDir(), "fp.jsonl")
	fp := testfix.ForwardProxy(t, fpLog, "me:pass")
	New(w, "fpplain", "127.0.0.1", "http", &plain.port, []byte("\r\n"), false)
	writeRequest(t, w, "fpplain", []byte("GET /p?body=req-http-connect HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"))
	sc, err = Send(w, "fpplain", SendOptions{Timeout: 10, Upstream: fmt.Sprintf("http://me:pass@127.0.0.1:%d", fp.Port)})
	if err != nil {
		t.Fatal(err)
	}
	if sc["status_code"] != 200 || string(bodyOf(t, w, sc)) != "req-http-connect" {
		t.Fatalf("plain H1 via HTTP CONNECT upstream: %v", sc)
	}
	fpRaw, err := os.ReadFile(fpLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fpRaw), fmt.Sprintf(`"kind": "connect"`)) || !strings.Contains(string(fpRaw), fmt.Sprintf("CONNECT 127.0.0.1:%d HTTP/1.1", plain.port)) {
		t.Fatalf("expected HTTP CONNECT tunnel for plain HTTP request_send, got: %s", string(fpRaw))
	}

	scBad, err := Send(w, "fpplain", SendOptions{Timeout: 10, Upstream: fmt.Sprintf("http://127.0.0.1:%d", fp.Port)})
	if err != nil {
		t.Fatal(err)
	}
	if scBad["status_code"] != nil || !strings.Contains(str(t, scBad, "error"), "upstream proxy rejected CONNECT with status 407") {
		t.Fatalf("rejected HTTP CONNECT should record error flow without bypass: %v", scBad)
	}
}
