package testfix

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func insecureTLS(nextProtos ...string) *tls.Config {
	return &tls.Config{InsecureSkipVerify: true, NextProtos: nextProtos}
}

func h1Client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: insecureTLS(),
		TLSNextProto:    map[string]func(string, *tls.Conn) http.RoundTripper{},
	}}
}

func h2Client() *http.Client {
	return &http.Client{Transport: &http2.Transport{TLSClientConfig: insecureTLS()}}
}

func proxiedClient(t *testing.T, proxyURL string) *http.Client {
	t.Helper()
	u, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	return &http.Client{Transport: &http.Transport{
		Proxy:             http.ProxyURL(u),
		TLSClientConfig:   insecureTLS(),
		ForceAttemptHTTP2: true,
	}}
}

func get(t *testing.T, c *http.Client, rawURL string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("GET %s: read body: %v", rawURL, err)
	}
	return resp, string(body)
}

func dial(t *testing.T, port int) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", net.JoinHostPort(loopback, strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("dial %d: %v", port, err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func rawHTTP(t *testing.T, port int, req string) string {
	t.Helper()
	c := dial(t, port)
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatalf("write request: %v", err)
	}
	c.(*net.TCPConn).CloseWrite()
	data, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return string(data)
}

func rawTLS(t *testing.T, port int, req string) string {
	t.Helper()
	c, err := tls.Dial("tcp", net.JoinHostPort(loopback, strconv.Itoa(port)), insecureTLS("http/1.1"))
	if err != nil {
		t.Fatalf("tls dial %d: %v", port, err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatalf("write request: %v", err)
	}
	data, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return string(data)
}

func readLog(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read log: %v", err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func headerValues(fields []hpack.HeaderField, name string) []string {
	var out []string
	for _, f := range fields {
		if f.Name == name {
			out = append(out, f.Value)
		}
	}
	return out
}

type h2Conn struct {
	fr    *http2.Framer
	enc   *hpack.Encoder
	dec   *hpack.Decoder
	block bytes.Buffer
	next  uint32
}

func dialH2(t *testing.T, port int) *h2Conn {
	t.Helper()
	c, err := tls.Dial("tcp", net.JoinHostPort(loopback, strconv.Itoa(port)), insecureTLS("h2"))
	if err != nil {
		t.Fatalf("h2 dial %d: %v", port, err)
	}
	t.Cleanup(func() { c.Close() })
	if alpn := c.ConnectionState().NegotiatedProtocol; alpn != "h2" {
		t.Fatalf("alpn = %q, want h2", alpn)
	}
	hc := &h2Conn{fr: http2.NewFramer(c, c), dec: hpack.NewDecoder(4096, nil), next: 1}
	hc.enc = hpack.NewEncoder(&hc.block)
	if _, err := c.Write([]byte(http2.ClientPreface)); err != nil {
		t.Fatalf("write preface: %v", err)
	}
	if err := hc.fr.WriteSettings(); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	return hc
}

func (hc *h2Conn) exchange(t *testing.T, fields []hpack.HeaderField) ([]hpack.HeaderField, []byte) {
	t.Helper()
	hc.block.Reset()
	for _, f := range fields {
		if err := hc.enc.WriteField(f); err != nil {
			t.Fatalf("hpack encode: %v", err)
		}
	}
	if err := hc.fr.WriteHeaders(http2.HeadersFrameParam{StreamID: hc.next, BlockFragment: hc.block.Bytes(), EndStream: true, EndHeaders: true}); err != nil {
		t.Fatalf("write headers: %v", err)
	}
	var hdrs []hpack.HeaderField
	var body, frag []byte
	decode := func() {
		var err error
		hdrs, err = hc.dec.DecodeFull(frag)
		if err != nil {
			t.Fatalf("hpack decode: %v", err)
		}
	}
	for {
		f, err := hc.fr.ReadFrame()
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				hc.fr.WriteSettingsAck()
			}
		case *http2.PingFrame:
			if !f.IsAck() {
				hc.fr.WritePing(true, f.Data)
			}
		case *http2.HeadersFrame:
			frag = append(frag, f.HeaderBlockFragment()...)
			if f.HeadersEnded() {
				decode()
			}
			if f.StreamEnded() {
				hc.next += 2
				return hdrs, body
			}
		case *http2.ContinuationFrame:
			frag = append(frag, f.HeaderBlockFragment()...)
			if f.HeadersEnded() {
				decode()
			}
		case *http2.DataFrame:
			body = append(body, f.Data()...)
			if f.StreamEnded() {
				hc.next += 2
				return hdrs, body
			}
		}
	}
}

func wsLeg(t *testing.T, wsURL string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient:      h1Client(),
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		t.Fatalf("ws dial %s: %v", wsURL, err)
	}
	read := func(wantType websocket.MessageType, want []byte) {
		t.Helper()
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		if typ != wantType || !bytes.Equal(data, want) {
			t.Fatalf("ws read = (%v, %x), want (%v, %x)", typ, data, wantType, want)
		}
	}
	read(websocket.MessageText, []byte(wsHelloText))
	read(websocket.MessageBinary, wsHelloBytes)
	for _, m := range []struct {
		typ  websocket.MessageType
		data []byte
	}{
		{websocket.MessageText, []byte("c2s-ping")},
		{websocket.MessageBinary, []byte("\x00cla\xff\xfe")},
	} {
		if err := c.Write(ctx, m.typ, m.data); err != nil {
			t.Fatalf("ws write: %v", err)
		}
		read(m.typ, m.data)
	}
	if err := c.Close(websocket.StatusNormalClosure, "done"); err != nil {
		t.Fatalf("ws close: %v", err)
	}
}

func writeSite(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}
