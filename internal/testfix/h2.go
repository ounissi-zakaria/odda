package testfix

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/httpx"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

const h2MaxFrame = 16384

type h2Responder func(streamID uint32, headers []hpack.HeaderField) ([]hpack.HeaderField, []byte)

func listenH2(t *testing.T, certPEM, keyPEM []byte, respond h2Responder) *Server {
	t.Helper()
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("testfix: tls key pair: %v", err)
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2"}}
	return listenRaw(t, func(c net.Conn) { serveH2(tls.Server(c, cfg), respond) })
}

func serveH2(tc *tls.Conn, respond h2Responder) {
	if err := tc.Handshake(); err != nil {
		return
	}
	preface := make([]byte, len(http2.ClientPreface))
	if _, err := io.ReadFull(tc, preface); err != nil || string(preface) != http2.ClientPreface {
		return
	}
	fr := http2.NewFramer(tc, tc)
	if fr.WriteSettings() != nil {
		return
	}
	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	dec := hpack.NewDecoder(4096, nil)
	var fields []hpack.HeaderField
	dec.SetEmitFunc(func(f hpack.HeaderField) { fields = append(fields, f) })
	maxFrame := h2MaxFrame
	var pending uint32
	reply := func() bool {
		resp, body := respond(pending, fields)
		return writeH2Response(fr, enc, &block, maxFrame, pending, resp, body) == nil
	}
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			return
		}
		var fragment []byte
		var ended, headerBlock bool
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if f.IsAck() {
				continue
			}
			if v, ok := f.Value(http2.SettingMaxFrameSize); ok {
				maxFrame = int(v)
			}
			if v, ok := f.Value(http2.SettingHeaderTableSize); ok {
				enc.SetMaxDynamicTableSizeLimit(v)
			}
			if fr.WriteSettingsAck() != nil {
				return
			}
		case *http2.PingFrame:
			if !f.IsAck() && fr.WritePing(true, f.Data) != nil {
				return
			}
		case *http2.DataFrame:
			n := uint32(len(f.Data()))
			if n > 0 && (fr.WriteWindowUpdate(0, n) != nil || fr.WriteWindowUpdate(f.StreamID, n) != nil) {
				return
			}
		case *http2.GoAwayFrame:
			return
		case *http2.HeadersFrame:
			fields, pending = nil, f.StreamID
			fragment, ended, headerBlock = f.HeaderBlockFragment(), f.HeadersEnded(), true
		case *http2.ContinuationFrame:
			fragment, ended, headerBlock = f.HeaderBlockFragment(), f.HeadersEnded(), true
		}
		if !headerBlock {
			continue
		}
		if _, err := dec.Write(fragment); err != nil {
			return
		}
		if ended && !reply() {
			return
		}
	}
}

func writeH2Response(fr *http2.Framer, enc *hpack.Encoder, block *bytes.Buffer, maxFrame int, streamID uint32, fields []hpack.HeaderField, body []byte) error {
	block.Reset()
	for _, f := range fields {
		if err := enc.WriteField(f); err != nil {
			return err
		}
	}
	frag := block.Bytes()
	first, rest := splitMax(frag, maxFrame)
	if err := fr.WriteHeaders(http2.HeadersFrameParam{StreamID: streamID, BlockFragment: first, EndHeaders: len(rest) == 0}); err != nil {
		return err
	}
	for len(rest) > 0 {
		var chunk []byte
		chunk, rest = splitMax(rest, maxFrame)
		if err := fr.WriteContinuation(streamID, len(rest) == 0, chunk); err != nil {
			return err
		}
	}
	for len(body) > maxFrame {
		var chunk []byte
		chunk, body = splitMax(body, maxFrame)
		if err := fr.WriteData(streamID, false, chunk); err != nil {
			return err
		}
	}
	return fr.WriteData(streamID, true, body)
}

func splitMax(b []byte, max int) ([]byte, []byte) {
	if len(b) <= max {
		return b, nil
	}
	return b[:max], b[max:]
}

func readCertFiles(t *testing.T, cert, key string) ([]byte, []byte) {
	t.Helper()
	certPEM, err := os.ReadFile(cert)
	if err != nil {
		t.Fatalf("testfix: read cert: %v", err)
	}
	keyPEM, err := os.ReadFile(key)
	if err != nil {
		t.Fatalf("testfix: read key: %v", err)
	}
	return certPEM, keyPEM
}

func EchoPathH2Server(t *testing.T, cert, key string) *Server {
	t.Helper()
	certPEM, keyPEM := readCertFiles(t, cert, key)
	return listenH2(t, certPEM, keyPEM, echoPath)
}

func echoPath(_ uint32, headers []hpack.HeaderField) ([]hpack.HeaderField, []byte) {
	var path []byte
	for _, h := range headers {
		if h.Name == ":path" {
			path = []byte(h.Value)
			break
		}
	}
	return []hpack.HeaderField{
		{Name: ":status", Value: "200"},
		{Name: "content-type", Value: "text/plain; charset=utf-8"},
		{Name: "content-length", Value: strconv.Itoa(len(path))},
	}, path
}

func WSHeaderH2Server(t *testing.T, cert, key string) *Server {
	t.Helper()
	certPEM, keyPEM := readCertFiles(t, cert, key)
	return listenH2(t, certPEM, keyPEM, wsHeader)
}

func wsHeader(uint32, []hpack.HeaderField) ([]hpack.HeaderField, []byte) {
	return []hpack.HeaderField{
		{Name: ":status", Value: "200"},
		{Name: "content-type", Value: "text/plain; charset=utf-8"},
		{Name: "content-length", Value: "18"},
		{Name: "x-bad-header", Value: " IE=Edge"},
	}, []byte("ws-header-fix-test")
}

// See ADR-0013.
func H2CookieClient(t *testing.T, proxyURL, host string, port int, path string) {
	t.Helper()
	if err := h2CookieClient(proxyURL, host, port, path); err != nil {
		t.Fatalf("h2client=%v", err)
	}
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

func h2CookieClient(proxyURL, host string, port int, path string) error {
	u, err := url.Parse(proxyURL)
	if err != nil {
		return err
	}
	proxyHost, proxyPort := u.Hostname(), u.Port()
	if proxyHost == "" {
		proxyHost = loopback
	}
	if proxyPort == "" {
		proxyPort = "8080"
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(proxyHost, proxyPort), 10*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	target := net.JoinHostPort(host, strconv.Itoa(port))
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		return err
	}
	br := bufio.NewReaderSize(conn, 4096)
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	respHead, err := httpx.ReadHead(br, headLimit)
	if err != nil {
		return errors.New("proxy-closed")
	}
	first, _, _ := httpx.ParseHead(respHead)
	if !strings.Contains(first, " 200 ") {
		return fmt.Errorf("connect-failed: %q", first)
	}
	tc := tls.Client(&bufferedConn{conn, br}, &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         host,
		NextProtos:         []string{"h2"},
	})
	if err := tc.Handshake(); err != nil {
		return err
	}
	alpn := tc.ConnectionState().NegotiatedProtocol
	if alpn != "h2" {
		return fmt.Errorf("no-h2: %q", alpn)
	}
	fr := http2.NewFramer(tc, tc)
	if _, err := tc.Write([]byte(http2.ClientPreface)); err != nil {
		return err
	}
	if err := fr.WriteSettings(); err != nil {
		return err
	}
	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	for _, f := range []hpack.HeaderField{
		{Name: ":method", Value: "GET"},
		{Name: ":path", Value: path},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: target},
		{Name: "user-agent", Value: "odda-h2-cookie-test"},
		{Name: "cookie", Value: "session=abc"},
		{Name: "cookie", Value: "_lab=val"},
	} {
		if err := enc.WriteField(f); err != nil {
			return err
		}
	}
	if err := fr.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: block.Bytes(), EndStream: true, EndHeaders: true}); err != nil {
		return err
	}
	for {
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		f, err := fr.ReadFrame()
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				fr.WriteSettingsAck()
			}
		case *http2.PingFrame:
			if !f.IsAck() {
				fr.WritePing(true, f.Data)
			}
		case *http2.HeadersFrame:
			if f.StreamID == 1 && f.StreamEnded() {
				return nil
			}
		case *http2.DataFrame:
			if f.StreamID == 1 && f.StreamEnded() {
				return nil
			}
		}
	}
}
