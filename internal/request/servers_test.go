package request

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// See ADR-0019, ADR-0020, ADR-0021.

type recordedRequest struct {
	method    string
	path      string
	proto     string
	header    http.Header
	body      []byte
	remote    string
	authority string
}

// recordingHandler serves the dyn contract (body, status, header, gzip)
// and keeps what arrived so tests can assert on the server's view.
type recordingHandler struct {
	mu   sync.Mutex
	seen []recordedRequest
}

func (h *recordingHandler) requests() []recordedRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]recordedRequest(nil), h.seen...)
}

func (h *recordingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.seen = append(h.seen, recordedRequest{method: r.Method, path: r.URL.RequestURI(), proto: r.Proto, header: r.Header.Clone(), body: body, remote: r.RemoteAddr, authority: r.Host})
	h.mu.Unlock()
	q := r.URL.Query()
	out := []byte(q.Get("body"))
	status := http.StatusOK
	if s := q.Get("status"); s != "" {
		status, _ = strconv.Atoi(s)
	}
	for _, hd := range q["header"] {
		name, value, _ := strings.Cut(hd, ":")
		w.Header().Add(strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value))
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	if _, ok := q["gzip"]; ok {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		zw.Write(out)
		zw.Close()
		out = buf.Bytes()
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.WriteHeader(status)
	w.Write(out)
}

type recordingServer struct {
	host    string
	port    int
	handler *recordingHandler
}

func (s *recordingServer) addr() string { return joinHostPort(s.host, s.port) }

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

func newTestCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func plainRecordingServer(t *testing.T) *recordingServer {
	t.Helper()
	ln := listen(t)
	h := &recordingHandler{}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return &recordingServer{host: "127.0.0.1", port: ln.Addr().(*net.TCPAddr).Port, handler: h}
}

// tlsRecordingServer terminates TLS with one ALPN protocol (none when
// alpn is empty) and a self-signed certificate made at test time; "h2"
// is served through http2.Server.ServeConn, anything else as HTTP/1.1.
func tlsRecordingServer(t *testing.T, alpn string) *recordingServer {
	t.Helper()
	ln := listen(t)
	cfg := &tls.Config{Certificates: []tls.Certificate{newTestCert(t)}}
	if alpn != "" {
		cfg.NextProtos = []string{alpn}
	}
	h := &recordingHandler{}
	h2srv := &http2.Server{}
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
				if tc.ConnectionState().NegotiatedProtocol == alpnH2 {
					h2srv.ServeConn(tc, &http2.ServeConnOpts{Handler: h})
					return
				}
				serveH1Once(&http.Server{Handler: h}, tc)
			}()
		}
	}()
	return &recordingServer{host: "127.0.0.1", port: ln.Addr().(*net.TCPAddr).Port, handler: h}
}

// singleConnListener lets an http.Server serve one already-accepted
// connection; it closes for good when that connection closes.
type singleConnListener struct {
	conn  net.Conn
	first atomic.Bool
	done  chan struct{}
	once  sync.Once
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	if l.first.CompareAndSwap(true, false) {
		return &closingConn{Conn: l.conn, closeListener: l.Close}, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type closingConn struct {
	net.Conn
	closeListener func() error
	once          sync.Once
}

func (c *closingConn) Close() error {
	c.once.Do(func() { _ = c.closeListener() })
	return c.Conn.Close()
}

func serveH1Once(srv *http.Server, c net.Conn) {
	ln := &singleConnListener{conn: c, done: make(chan struct{})}
	ln.first.Store(true)
	_ = srv.Serve(ln)
}
