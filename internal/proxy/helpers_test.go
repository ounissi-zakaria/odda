// See ADR-0012, ADR-0013, ADR-0041, ADR-0062, ADR-0063.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
)

type testRig struct {
	t       *testing.T
	p       *Proxy
	capture *flowstore.Capture
	dataDir string
	logs    *bytes.Buffer
}

func newRig(t *testing.T, chain Chain) *testRig {
	t.Helper()
	return newRigWithOptions(t, Options{Chain: chain, Insecure: true})
}

func newRigWithOptions(t *testing.T, opts Options) *testRig {
	t.Helper()
	dataDir := t.TempDir()
	w := flowstore.NewWriter(dataDir)
	w.Init()
	capture := flowstore.NewCapture(w)
	logs := &bytes.Buffer{}
	opts.Capture = capture
	if opts.CARoot == "" {
		opts.CARoot = t.TempDir()
	}
	if opts.Log == nil {
		opts.Log = log.New(logs, "", 0)
	}
	p, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { p.Close() })
	return &testRig{t: t, p: p, capture: capture, dataDir: dataDir, logs: logs}
}

func (r *testRig) records() []flowstore.Record {
	r.t.Helper()
	recs, err := flowstore.ReadRecords(r.dataDir)
	if err != nil {
		r.t.Fatalf("ReadRecords: %v", err)
	}
	return recs
}

func (r *testRig) lastRecord() flowstore.Record {
	r.t.Helper()
	recs := r.records()
	if len(recs) == 0 {
		r.t.Fatal("no flow records")
	}
	return recs[len(recs)-1]
}

func (r *testRig) readFile(id, name string) string {
	r.t.Helper()
	b, err := os.ReadFile(r.dataDir + "/flows/" + id + "/" + name)
	if err != nil {
		r.t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func proxyClient(t *testing.T, proxyURL string, h2 bool) *http.Client {
	t.Helper()
	u, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyURL(u),
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true},
		DisableCompression:    true,
		ResponseHeaderTimeout: 20 * time.Second,
	}
	if h2 {
		tr.ForceAttemptHTTP2 = true
	} else {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}
}

func startPlainServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func startTLSH2Server(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func startTLSH2ServerCounting(t *testing.T, h http.Handler) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var conns atomic.Int32
	s := httptest.NewUnstartedServer(h)
	s.EnableHTTP2 = true
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s, &conns
}

func startTLSH1Server(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func get(t *testing.T, c *http.Client, url string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, string(body)
}

func headerLines(raw, name string) int {
	n := 0
	for _, line := range strings.Split(raw, "\r\n") {
		if strings.HasPrefix(strings.ToLower(line), strings.ToLower(name)+":") {
			n++
		}
	}
	return n
}

type echoHandler struct{}

func (echoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	hdrs := map[string]any{}
	for k, v := range r.Header {
		hdrs[strings.ToLower(k)] = v
	}
	w.Header().Set("X-Echo-Request", base64.StdEncoding.EncodeToString([]byte(r.Method+" "+r.URL.RequestURI()+" "+r.Host)))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Add("Set-Cookie", "a=1; Path=/")
	w.Header().Add("Set-Cookie", "b=2; Path=/")
	json.NewEncoder(w).Encode(map[string]any{"headers": hdrs, "body": string(body), "host": r.Host, "proto": r.Proto})
}

func decodeEcho(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("bad echo json %q: %v", body, err)
	}
	return m
}

func fpLog(t *testing.T, path string) []map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []map[string]string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]string
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad forward-proxy log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func fpHas(entries []map[string]string, kind, substr string) bool {
	for _, e := range entries {
		if e["kind"] == kind && strings.Contains(e["line"], substr) {
			return true
		}
	}
	return false
}

type wsEchoServer struct {
	URL        string
	extensions atomic.Value
}

func startWSServer(t *testing.T, tlsServer bool) *wsEchoServer {
	t.Helper()
	srv := &wsEchoServer{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.extensions.Store(r.Header.Get("Sec-WebSocket-Extensions"))
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionNoContextTakeover})
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(-1)
		ctx := r.Context()
		c.Write(ctx, websocket.MessageText, []byte("s2c-hello"))
		c.Write(ctx, websocket.MessageBinary, []byte{0x83, 0xa4, 0xff, 0x00})
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if err := c.Write(ctx, typ, data); err != nil {
				return
			}
		}
	})
	var base string
	if tlsServer {
		base = strings.Replace(startTLSH1Server(t, h).URL, "https", "wss", 1)
	} else {
		base = strings.Replace(startPlainServer(t, h).URL, "http", "ws", 1)
	}
	srv.URL = base + "/ws"
	return srv
}

func wsDial(t *testing.T, proxyURL, wsURL string) (*websocket.Conn, *http.Response) {
	t.Helper()
	c, resp, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPClient: proxyClient(t, proxyURL, false), CompressionMode: websocket.CompressionNoContextTakeover})
	if err != nil {
		t.Fatalf("ws dial %s: %v", wsURL, err)
	}
	return c, resp
}

func waitRecords(t *testing.T, r *testRig, n int) []flowstore.Record {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		recs := r.records()
		if len(recs) >= n {
			return recs
		}
		if time.Now().After(deadline) {
			t.Fatalf("wanted %d records, have %d", n, len(recs))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitSidecar(t *testing.T, dataDir, id string) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(dataDir + "/flows/" + id + "/ws.jsonl")
		if err == nil {
			var out []map[string]any
			closed := false
			for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				if line == "" {
					continue
				}
				var m map[string]any
				if err := json.Unmarshal([]byte(line), &m); err != nil {
					t.Fatalf("bad sidecar line %q: %v", line, err)
				}
				if m["type"] == "close" {
					closed = true
				}
				out = append(out, m)
			}
			if closed {
				return out
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no close record in ws.jsonl for %s", id)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func rawDial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func readHead(c net.Conn) (string, error) {
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	head, err := readHeadBytes(br)
	return string(head), err
}

func readHeadBytes(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		line, err := br.ReadBytes('\n')
		buf = append(buf, line...)
		if err != nil {
			return buf, err
		}
		if len(line) <= 2 {
			return buf, nil
		}
	}
}

func readEOF(c net.Conn) bool {
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			continue
		}
		return err != nil
	}
}
