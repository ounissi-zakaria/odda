// See ADR-0012, ADR-0041, ADR-0062, ADR-0063.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

type h2TestServer struct {
	port  int
	conns atomic.Int32
}

func (s *h2TestServer) base() string { return "https://127.0.0.1:" + strconv.Itoa(s.port) }

func startH2Script(t *testing.T, handle func(c net.Conn, fr *http2.Framer, enc *hpack.Encoder, block *bytes.Buffer)) *h2TestServer {
	t.Helper()
	certPath, keyPath := testfix.SelfSignedCert(t)
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &h2TestServer{port: ln.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.conns.Add(1)
			go func() {
				defer c.Close()
				tc := c.(*tls.Conn)
				if tc.Handshake() != nil {
					return
				}
				tc.SetDeadline(time.Now().Add(30 * time.Second))
				preface := make([]byte, len(http2.ClientPreface))
				if _, err := io.ReadFull(tc, preface); err != nil || string(preface) != http2.ClientPreface {
					return
				}
				fr := http2.NewFramer(tc, tc)
				fr.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
				var block bytes.Buffer
				if fr.WriteSettings() != nil {
					return
				}
				handle(tc, fr, hpack.NewEncoder(&block), &block)
			}()
		}
	}()
	return s
}

func writeScriptHead(fr *http2.Framer, enc *hpack.Encoder, block *bytes.Buffer, id uint32, fields []hpack.HeaderField) error {
	block.Reset()
	for _, f := range fields {
		if err := enc.WriteField(f); err != nil {
			return err
		}
	}
	return fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block.Bytes(), EndHeaders: true})
}

func requestPath(mhf *http2.MetaHeadersFrame) string {
	for _, hf := range mhf.Fields {
		if hf.Name == ":path" {
			return hf.Value
		}
	}
	return ""
}

func interruptedH2(t *testing.T, interrupt func(fr *http2.Framer, id uint32) error) *h2TestServer {
	t.Helper()
	body := bytes.Repeat([]byte("x"), 200<<10)
	return startH2Script(t, func(c net.Conn, fr *http2.Framer, enc *hpack.Encoder, block *bytes.Buffer) {
		for {
			f, err := fr.ReadFrame()
			if err != nil {
				return
			}
			switch ff := f.(type) {
			case *http2.SettingsFrame:
				if !ff.IsAck() {
					fr.WriteSettingsAck()
				}
			case *http2.PingFrame:
				if !ff.IsAck() {
					fr.WritePing(true, ff.Data)
				}
			case *http2.MetaHeadersFrame:
				if !ff.StreamEnded() {
					continue
				}
				writeScriptHead(fr, enc, block, ff.StreamID, []hpack.HeaderField{
					{Name: ":status", Value: "200"},
					{Name: "content-type", Value: "text/plain"},
					{Name: "content-length", Value: strconv.Itoa(len(body))},
				})
				fr.WriteData(ff.StreamID, false, body[:1024])
				interrupt(fr, ff.StreamID)
				return
			}
		}
	})
}

func twoStreamsH2(t *testing.T) *h2TestServer {
	t.Helper()
	reply := func(fr *http2.Framer, enc *hpack.Encoder, block *bytes.Buffer, id uint32, path string) {
		writeScriptHead(fr, enc, block, id, []hpack.HeaderField{
			{Name: ":status", Value: "200"},
			{Name: "content-type", Value: "text/plain"},
			{Name: "content-length", Value: strconv.Itoa(len(path))},
		})
		fr.WriteData(id, true, []byte(path))
	}
	return startH2Script(t, func(c net.Conn, fr *http2.Framer, enc *hpack.Encoder, block *bytes.Buffer) {
		var held []uint32
		heldPath := map[uint32]string{}
		for {
			f, err := fr.ReadFrame()
			if err != nil {
				return
			}
			switch ff := f.(type) {
			case *http2.SettingsFrame:
				if !ff.IsAck() {
					fr.WriteSettingsAck()
				}
			case *http2.PingFrame:
				if !ff.IsAck() {
					fr.WritePing(true, ff.Data)
				}
			case *http2.MetaHeadersFrame:
				if !ff.StreamEnded() {
					continue
				}
				heldPath[ff.StreamID] = requestPath(ff)
				if ff.StreamID == 1 {
					reply(fr, enc, block, 1, heldPath[1])
					continue
				}
				held = append(held, ff.StreamID)
				if len(held) == 2 {
					for _, id := range held {
						reply(fr, enc, block, id, heldPath[id])
					}
				}
			}
		}
	})
}

func TestH2ResponseHeadStoredVerbatim(t *testing.T) {
	cert, key := testfix.SelfSignedCert(t)
	srv := testfix.WSHeaderH2Server(t, cert, key)
	rig := newRig(t, nil)
	resp, body := get(t, proxyClient(t, rig.p.URL(), true), srv.TLSBase()+"/?marker=verbatim")
	if resp.StatusCode != 200 || body != "ws-header-fix-test" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	want := "HTTP/2.0 200 \r\ncontent-type: text/plain; charset=utf-8\r\ncontent-length: 18\r\nx-bad-header:  IE=Edge\r\n\r\n"
	if got := rig.readFile(rig.lastRecord().ID, "response_headers"); got != want {
		t.Fatalf("stored head %q, want %q", got, want)
	}
	h1 := proxyClient(t, rig.p.URL(), false)
	resp, _ = get(t, h1, srv.TLSBase()+"/?marker=verbatim-h1")
	if resp.Status != "200 OK" || resp.Header.Get("X-Bad-Header") != "IE=Edge" {
		t.Fatalf("h1 client saw %q %q", resp.Status, resp.Header.Get("X-Bad-Header"))
	}
	if got := rig.readFile(rig.lastRecord().ID, "response_headers"); got != want {
		t.Fatalf("stored head for the h1 client %q", got)
	}
}

func TestH2MiBodiesFlowBothDirections(t *testing.T) {
	srv := startTLSH2Server(t, echoHandler{})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), true)
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	resp, err := c.Post(srv.URL+"/big", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Proto != "HTTP/2.0" || resp.StatusCode != 200 || int64(len(body)) != resp.ContentLength {
		t.Fatalf("%s %d body %d bytes content-length %d", resp.Proto, resp.StatusCode, len(body), resp.ContentLength)
	}
	if echoed, _ := decodeEcho(t, string(body))["body"].(string); echoed != string(payload) {
		t.Fatalf("origin saw %d of %d bytes", len(echoed), len(payload))
	}
	rec := rig.lastRecord()
	if rb := rig.readFile(rec.ID, "response_body.json"); int64(len(rb)) != resp.ContentLength {
		t.Fatalf("captured %d of %d bytes", len(rb), resp.ContentLength)
	}
	if req := rig.readFile(rec.ID, "request"); !strings.HasSuffix(req, string(payload)) {
		t.Fatalf("captured request body truncated (%d bytes)", len(req))
	}
}

func TestH2GoAwayMidBodyIsAnErrorFlow(t *testing.T) {
	srv := interruptedH2(t, func(fr *http2.Framer, _ uint32) error { return fr.WriteGoAway(0, http2.ErrCodeNo, nil) })
	rig := newRig(t, nil)
	resp, body := get(t, proxyClient(t, rig.p.URL(), true), srv.base()+"/?marker=goaway-mid-body")
	if resp.StatusCode != 502 {
		t.Fatalf("client saw %d", resp.StatusCode)
	}
	rec := rig.lastRecord()
	if rec.StatusCode != nil || rec.Error == nil {
		t.Fatalf("record %+v", rec)
	}
	want := "HTTP/2 connection closed: <ConnectionTerminated event:<ConnectionTerminated code:0, last_stream_id:0, additional_data:false>>"
	if *rec.Error != want || !strings.Contains(string(body), want) {
		t.Fatalf("error %q body %q", *rec.Error, body)
	}
}

func TestH2RSTStreamMidBodyIsAnErrorFlow(t *testing.T) {
	srv := interruptedH2(t, func(fr *http2.Framer, id uint32) error { return fr.WriteRSTStream(id, http2.ErrCodeCancel) })
	rig := newRig(t, nil)
	resp, body := get(t, proxyClient(t, rig.p.URL(), true), srv.base()+"/?marker=rst-mid-body")
	if resp.StatusCode != 502 {
		t.Fatalf("client saw %d", resp.StatusCode)
	}
	rec := rig.lastRecord()
	if rec.StatusCode != nil || rec.Error == nil || *rec.Error != "stream reset by server (CANCEL)" || !strings.Contains(string(body), *rec.Error) {
		t.Fatalf("record %+v body %q", rec, body)
	}
}

func TestH2ConcurrentStreamsShareOneConnection(t *testing.T) {
	srv := twoStreamsH2(t)
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), true)
	if resp, body := get(t, c, srv.base()+"/warm"); resp.StatusCode != 200 || body != "/warm" {
		t.Fatalf("warm-up %d %q", resp.StatusCode, body)
	}
	type result struct {
		status int
		body   string
		err    error
	}
	results := make(chan result, 2)
	for _, path := range []string{"/a?marker=stream-a", "/b?marker=stream-b"} {
		go func() {
			resp, err := c.Get(srv.base() + path)
			if err != nil {
				results <- result{err: err}
				return
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			results <- result{status: resp.StatusCode, body: string(body)}
		}()
	}
	got := map[string]bool{}
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.status != 200 {
			t.Fatalf("status %d", r.status)
		}
		got[r.body] = true
	}
	if !got["/a?marker=stream-a"] || !got["/b?marker=stream-b"] {
		t.Fatalf("bodies %v", got)
	}
	if n := srv.conns.Load(); n != 1 {
		t.Fatalf("origin saw %d connections", n)
	}
	recs := waitRecords(t, rig, 3)
	for _, rec := range recs {
		if *rec.StatusCode != 200 || rec.HasError() {
			t.Fatalf("record %+v", rec)
		}
	}
}

func TestH2BurstOfStreamsKeepsTheOriginConnection(t *testing.T) {
	srv, originConns := startTLSH2ServerCounting(t, echoHandler{})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), true)
	if resp, _ := get(t, c, srv.URL+"/warm?marker=burst-warm"); resp.StatusCode != 200 {
		t.Fatalf("warm-up %d", resp.StatusCode)
	}
	before := originConns.Load()
	const streams = 64
	errs := make(chan error, streams)
	for range streams {
		go func() {
			r, err := c.Get(srv.URL + "/burst?marker=burst")
			if err != nil {
				errs <- err
				return
			}
			_, err = io.Copy(io.Discard, r.Body)
			r.Body.Close()
			if err == nil && r.StatusCode != 200 {
				err = fmt.Errorf("status %d", r.StatusCode)
			}
			errs <- err
		}()
	}
	for range streams {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if opened := originConns.Load() - before; opened != 0 {
		t.Fatalf("origin saw %d new connections during the burst", opened)
	}
	for _, rec := range waitRecords(t, rig, streams+1) {
		if rec.StatusCode == nil || *rec.StatusCode != 200 || rec.HasError() {
			t.Fatalf("record %+v", rec)
		}
	}
}

func TestH2ResetUploadSparesTheOtherStreams(t *testing.T) {
	gotGet := make(chan struct{}, 1)
	srv := startH2Script(t, func(c net.Conn, fr *http2.Framer, enc *hpack.Encoder, block *bytes.Buffer) {
		for {
			f, err := fr.ReadFrame()
			if err != nil {
				return
			}
			switch ff := f.(type) {
			case *http2.SettingsFrame:
				if !ff.IsAck() {
					fr.WriteSettingsAck()
				}
			case *http2.PingFrame:
				if !ff.IsAck() {
					fr.WritePing(true, ff.Data)
				}
			case *http2.MetaHeadersFrame:
				if ff.StreamEnded() {
					select {
					case gotGet <- struct{}{}:
					default:
					}
					continue
				}
				fr.WriteRSTStream(ff.StreamID, http2.ErrCodeCancel)
				time.Sleep(200 * time.Millisecond)
				writeScriptHead(fr, enc, block, 1, []hpack.HeaderField{
					{Name: ":status", Value: "200"},
					{Name: "content-length", Value: "2"},
				})
				fr.WriteData(1, true, []byte("ok"))
			}
		}
	})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), true)
	type result struct {
		status int
		body   string
		err    error
	}
	slow := make(chan result, 1)
	go func() {
		r, err := c.Get(srv.base() + "/slow?marker=reset-spared")
		if err != nil {
			slow <- result{err: err}
			return
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		slow <- result{status: r.StatusCode, body: string(body)}
	}()
	select {
	case <-gotGet:
	case <-time.After(5 * time.Second):
		t.Fatal("origin never saw the GET")
	}
	req, err := http.NewRequest(http.MethodPost, srv.base()+"/reject?marker=reset-upload", bytes.NewReader(bytes.Repeat([]byte("x"), 1<<20)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || !strings.Contains(string(body), "stream reset by server (CANCEL)") {
		t.Fatalf("upload saw %d %q", resp.StatusCode, body)
	}
	r := <-slow
	if r.err != nil || r.status != 200 || r.body != "ok" {
		t.Fatalf("GET alongside the reset upload: %+v", r)
	}
	if n := srv.conns.Load(); n != 1 {
		t.Fatalf("origin saw %d connections", n)
	}
	for _, rec := range waitRecords(t, rig, 2) {
		switch rec.Path {
		case "/reject?marker=reset-upload":
			if rec.StatusCode != nil || rec.Error == nil || *rec.Error != "stream reset by server (CANCEL)" {
				t.Fatalf("upload record %+v", rec)
			}
		case "/slow?marker=reset-spared":
			if rec.StatusCode == nil || *rec.StatusCode != 200 || rec.HasError() {
				t.Fatalf("GET record %+v", rec)
			}
		default:
			t.Fatalf("unexpected record %+v", rec)
		}
	}
}

func TestH2UploadAnsweredEarlyIsCutOffAndRelayed(t *testing.T) {
	var sentAfterAnswer, resets atomic.Int64
	srv := startH2Script(t, func(c net.Conn, fr *http2.Framer, enc *hpack.Encoder, block *bytes.Buffer) {
		answered := false
		for {
			f, err := fr.ReadFrame()
			if err != nil {
				return
			}
			switch ff := f.(type) {
			case *http2.SettingsFrame:
				if !ff.IsAck() {
					fr.WriteSettingsAck()
				}
			case *http2.PingFrame:
				if !ff.IsAck() {
					fr.WritePing(true, ff.Data)
				}
			case *http2.MetaHeadersFrame:
				if ff.StreamEnded() {
					writeScriptHead(fr, enc, block, ff.StreamID, []hpack.HeaderField{
						{Name: ":status", Value: "200"},
						{Name: "content-length", Value: "2"},
					})
					fr.WriteData(ff.StreamID, true, []byte("ok"))
					continue
				}
				writeScriptHead(fr, enc, block, ff.StreamID, []hpack.HeaderField{
					{Name: ":status", Value: "413"},
					{Name: "content-length", Value: "9"},
				})
				fr.WriteData(ff.StreamID, true, []byte("too large"))
				answered = true
			case *http2.DataFrame:
				fr.WriteWindowUpdate(0, uint32(len(ff.Data())))
				fr.WriteWindowUpdate(ff.StreamID, uint32(len(ff.Data())))
				if answered {
					sentAfterAnswer.Add(int64(len(ff.Data())))
				}
			case *http2.RSTStreamFrame:
				resets.Add(1)
			}
		}
	})
	rig := newRig(t, nil)
	c := proxyClient(t, rig.p.URL(), true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.base()+"/reject?marker=early-413", bytes.NewReader(bytes.Repeat([]byte("x"), 1<<20)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge || string(body) != "too large" {
		t.Fatalf("upload saw %d %q", resp.StatusCode, body)
	}
	if rec := rig.lastRecord(); rec.StatusCode == nil || *rec.StatusCode != http.StatusRequestEntityTooLarge || rec.HasError() {
		t.Fatalf("upload record %+v", rec)
	}
	if r2, after := get(t, c, srv.base()+"/after?marker=early-413-after"); r2.StatusCode != 200 || after != "ok" {
		t.Fatalf("follow-up %d %q", r2.StatusCode, after)
	}
	if n := srv.conns.Load(); n != 1 {
		t.Fatalf("origin saw %d connections", n)
	}
	if n := sentAfterAnswer.Load(); n > 128<<10 {
		t.Fatalf("proxy kept uploading after the answer: %d more bytes reached the origin", n)
	}
	if resets.Load() != 1 {
		t.Fatalf("origin saw %d RST_STREAM frames, want the one for the abandoned upload", resets.Load())
	}
}

func TestUpstreamChainOverH2(t *testing.T) {
	dyn := testfix.DynServer(t)
	logPath := t.TempDir() + "/forward.jsonl"
	fp := testfix.ForwardProxy(t, logPath, "")
	rig := newRig(t, nil)
	if _, _, err := rig.p.ApplyNetworkConfig(true, "http://127.0.0.1:"+strconv.Itoa(fp.Port)); err != nil {
		t.Fatal(err)
	}
	resp, body := get(t, proxyClient(t, rig.p.URL(), true), dyn.TLSBase()+"/a?body=up-h2")
	if resp.Proto != "HTTP/2.0" || body != "up-h2" {
		t.Fatalf("%s %q", resp.Proto, body)
	}
	if !fpHas(fpLog(t, logPath), "connect", "CONNECT 127.0.0.1:"+strconv.Itoa(dyn.Port)) {
		t.Fatalf("upstream saw no CONNECT: %v", fpLog(t, logPath))
	}
	rec := rig.lastRecord()
	if rec.HasError() || *rec.StatusCode != 200 {
		t.Fatalf("record %+v", rec)
	}
}

func connectTunnel(t *testing.T, proxyURL, target string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c := rawDial(t, addrOf(t, proxyURL))
	c.SetDeadline(time.Now().Add(15 * time.Second))
	t.Cleanup(func() { c.SetDeadline(time.Time{}) })
	if _, err := io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	head, err := readHeadBytes(br)
	if err != nil || !strings.HasPrefix(string(head), "HTTP/1.1 200 ") {
		t.Fatalf("CONNECT %s answered %q (%v)", target, head, err)
	}
	return c, br
}

func TestConnectTunnelCarriesPlainHTTP(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, nil)
	target := strings.TrimPrefix(srv.URL, "http://")
	c, br := connectTunnel(t, rig.p.URL(), target)
	if _, err := io.WriteString(c, "GET /a?marker=tunnel-plain HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || decodeEcho(t, string(body))["host"] != "127.0.0.1" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	rec := rig.lastRecord()
	host, port, _ := net.SplitHostPort(target)
	if rec.Scheme != "http" || rec.Host != host || rec.Port != atoi(port) || rec.Path != "/a?marker=tunnel-plain" || *rec.StatusCode != 200 {
		t.Fatalf("record %+v", rec)
	}
	if req := rig.readFile(rec.ID, "request"); !strings.HasPrefix(req, "GET /a?marker=tunnel-plain HTTP/1.1\r\nHost: 127.0.0.1\r\n") {
		t.Fatalf("captured request %q", req)
	}
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func TestConnectTunnelHTTPIgnoresHostPortForRouting(t *testing.T) {
	dyn := testfix.DynServer(t)
	rig := newRig(t, nil)
	raw := rawDial(t, addrOf(t, rig.p.URL()))
	br := bufio.NewReader(raw)
	target := "127.0.0.1:" + strconv.Itoa(dyn.Port)
	if _, err := io.WriteString(raw, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if head, err := readHeadBytes(br); err != nil || !strings.HasPrefix(string(head), "HTTP/1.1 200 ") {
		t.Fatalf("CONNECT answered %q (%v)", head, err)
	}
	inner := tls.Client(&bufferedConn{Conn: raw, r: br}, &tls.Config{InsecureSkipVerify: true, ServerName: "127.0.0.1", NextProtos: []string{"http/1.1"}})
	if err := inner.Handshake(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(inner, "GET /a?body=tunnel-host HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(inner), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "tunnel-host" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	rec := rig.lastRecord()
	if rec.Scheme != "https" || rec.Host != "127.0.0.1" || rec.Port != dyn.Port || *rec.StatusCode != 200 {
		t.Fatalf("record %+v", rec)
	}
}

func readWSFrame(br *bufio.Reader) (byte, []byte) {
	var head [2]byte
	if _, err := io.ReadFull(br, head[:]); err != nil {
		return 0, nil
	}
	opcode, n := head[0]&0x0f, int64(head[1]&0x7f)
	switch n {
	case 126:
		var ext [2]byte
		io.ReadFull(br, ext[:])
		n = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		io.ReadFull(br, ext[:])
		n = int64(binary.BigEndian.Uint64(ext[:]))
	}
	payload := make([]byte, n)
	io.ReadFull(br, payload)
	return opcode, payload
}

func writeMaskedFrame(w io.Writer, opcode byte, payload []byte) error {
	var head []byte
	head = append(head, 0x80|opcode)
	switch n := len(payload); {
	case n < 126:
		head = append(head, 0x80|byte(n))
	case n < 1<<16:
		head = append(head, 0x80|126, byte(n>>8), byte(n))
	default:
		head = append(head, 0x80|127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		head = append(head, ext[:]...)
	}
	var mask [4]byte
	binary.BigEndian.PutUint32(mask[:], 0x01020304)
	head = append(head, mask[:]...)
	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ mask[i%4]
	}
	_, err := w.Write(append(head, masked...))
	return err
}

func sidecarRawLines(t *testing.T, dataDir, id string) []string {
	t.Helper()
	waitSidecar(t, dataDir, id)
	b, err := os.ReadFile(dataDir + "/flows/" + id + "/ws.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		out = append(out, line)
	}
	return out
}

func checkSidecarLine(t *testing.T, line, want string) {
	t.Helper()
	prefix, ts, ok := strings.Cut(line, `, "ts": `)
	if !ok {
		t.Fatalf("sidecar line without ts: %q", line)
	}
	if prefix != want {
		t.Fatalf("sidecar line %q, want %q", prefix, want)
	}
	if v, err := strconv.ParseFloat(strings.TrimSuffix(ts, "}"), 64); err != nil || v <= 0 {
		t.Fatalf("bad ts %q", ts)
	}
}

func TestConnectTunnelCarriesPlainWebSocket(t *testing.T) {
	srv := startWSServer(t, false)
	rig := newRig(t, nil)
	target := strings.TrimSuffix(strings.Replace(srv.URL, "ws://", "", 1), "/ws")
	c, br := connectTunnel(t, rig.p.URL(), target)
	handshake := "GET /ws?marker=tunnel-ws HTTP/1.1\r\nHost: " + target + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := io.WriteString(c, handshake); err != nil {
		t.Fatal(err)
	}
	head, err := readHeadBytes(br)
	if err != nil || !strings.HasPrefix(string(head), "HTTP/1.1 101 ") {
		t.Fatalf("handshake answered %q (%v)", head, err)
	}
	if opcode, payload := readWSFrame(br); opcode != 1 || string(payload) != "s2c-hello" {
		t.Fatalf("hello %d %q", opcode, payload)
	}
	if opcode, payload := readWSFrame(br); opcode != 2 || !bytes.Equal(payload, []byte{0x83, 0xa4, 0xff, 0x00}) {
		t.Fatalf("binary hello %d %x", opcode, payload)
	}
	if err := writeMaskedFrame(c, 1, []byte("c2s-ping")); err != nil {
		t.Fatal(err)
	}
	if err := writeMaskedFrame(c, 2, []byte{0x00, 0x63, 0xff}); err != nil {
		t.Fatal(err)
	}
	if opcode, payload := readWSFrame(br); opcode != 1 || string(payload) != "c2s-ping" {
		t.Fatalf("echo %d %q", opcode, payload)
	}
	if opcode, payload := readWSFrame(br); opcode != 2 || !bytes.Equal(payload, []byte{0x00, 0x63, 0xff}) {
		t.Fatalf("binary echo %d %x", opcode, payload)
	}
	if err := writeMaskedFrame(c, 8, append([]byte{0x03, 0xe8}, "done"...)); err != nil {
		t.Fatal(err)
	}
	if opcode, _ := readWSFrame(br); opcode != 8 {
		t.Fatalf("expected the server's close frame, got %d", opcode)
	}

	rec := rig.lastRecord()
	if rec.Scheme != "http" || *rec.StatusCode != 101 || !rec.WS || rec.HasError() || rec.Path != "/ws?marker=tunnel-ws" {
		t.Fatalf("record %+v", rec)
	}
	lines := sidecarRawLines(t, rig.dataDir, rec.ID)
	want := []string{
		`{"from": "server", "opcode": "text", "content": "s2c-hello"`,
		`{"from": "server", "opcode": "binary", "content": "` + "\u0083\u00a4\u00ff" + `\u0000"`,
		`{"from": "client", "opcode": "text", "content": "c2s-ping"`,
		`{"from": "client", "opcode": "binary", "content": "\u0000c` + "\u00ff" + `"`,
		`{"from": "server", "opcode": "text", "content": "c2s-ping"`,
		`{"from": "server", "opcode": "binary", "content": "\u0000c` + "\u00ff" + `"`,
	}
	if len(lines) != len(want)+1 {
		t.Fatalf("sidecar %q", lines)
	}
	for i, w := range want {
		checkSidecarLine(t, lines[i], w)
	}
	if lines[len(lines)-1] != `{"type": "close", "code": 1000, "reason": "done", "closed_by_client": true}` {
		t.Fatalf("close record %q", lines[len(lines)-1])
	}
}

func TestConnectTunnelToTLSOriginStillHandshakes(t *testing.T) {
	dyn := testfix.DynServer(t)
	rig := newRig(t, nil)
	target := "127.0.0.1:" + strconv.Itoa(dyn.Port)
	raw := rawDial(t, addrOf(t, rig.p.URL()))
	br := bufio.NewReader(raw)
	if _, err := io.WriteString(raw, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if head, err := readHeadBytes(br); err != nil || !strings.HasPrefix(string(head), "HTTP/1.1 200 ") {
		t.Fatalf("CONNECT answered %q (%v)", head, err)
	}
	inner := tls.Client(&bufferedConn{Conn: raw, r: br}, &tls.Config{InsecureSkipVerify: true, ServerName: "127.0.0.1", NextProtos: []string{"h2"}})
	if err := inner.Handshake(); err != nil {
		t.Fatal(err)
	}
	if inner.ConnectionState().NegotiatedProtocol != "h2" {
		t.Fatalf("alpn %q", inner.ConnectionState().NegotiatedProtocol)
	}
	if _, body := get(t, proxyClient(t, rig.p.URL(), true), dyn.TLSBase()+"/?body=tunnel-check"); body != "tunnel-check" {
		t.Fatalf("second tunnel %q", body)
	}
}

func TestClientGoneAfterConnectWritesNoFlow(t *testing.T) {
	srv := startPlainServer(t, echoHandler{})
	rig := newRig(t, nil)
	c := rawDial(t, addrOf(t, rig.p.URL()))
	target := strings.TrimPrefix(srv.URL, "http://")
	io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	head, err := readHead(c)
	if err != nil || !strings.HasPrefix(head, "HTTP/1.1 200 ") {
		t.Fatalf("CONNECT answered %q (%v)", head, err)
	}
	c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if recs := rig.records(); len(recs) != 0 {
		t.Fatalf("silent tunnel wrote flows: %+v", recs)
	}
}

func TestWebSocketSidecarMatchesPythonBytes(t *testing.T) {
	srv := startWSServer(t, true)
	rig := newRig(t, nil)
	conn, _ := wsDial(t, rig.p.URL(), srv.URL)
	ctx := context.Background()
	for range 2 {
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte{0x00, 0x63, 0x6c, 0x61, 0xff, 0xfe}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	conn.Close(websocket.StatusNormalClosure, "done")
	rec := rig.lastRecord()
	lines := sidecarRawLines(t, rig.dataDir, rec.ID)
	want := []string{
		`{"from": "server", "opcode": "text", "content": "s2c-hello"`,
		`{"from": "server", "opcode": "binary", "content": "` + "\u0083\u00a4\u00ff" + `\u0000"`,
		`{"from": "client", "opcode": "binary", "content": "\u0000cla` + "\u00ff\u00fe" + `"`,
		`{"from": "server", "opcode": "binary", "content": "\u0000cla` + "\u00ff\u00fe" + `"`,
	}
	if len(lines) != len(want)+1 {
		t.Fatalf("sidecar %q", lines)
	}
	for i, w := range want {
		checkSidecarLine(t, lines[i], w)
	}
	if lines[len(lines)-1] != `{"type": "close", "code": 1000, "reason": "done", "closed_by_client": true}` {
		t.Fatalf("close record %q", lines[len(lines)-1])
	}
}
