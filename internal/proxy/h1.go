// See ADR-0012, ADR-0013.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ounissi-zakaria/odda/internal/chrometls"
	"github.com/ounissi-zakaria/odda/internal/httpx"
	up "github.com/ounissi-zakaria/odda/internal/upstream"
)

var errOriginRetired = errors.New("origin connection retired")

type originConn interface {
	roundTrip(ctx context.Context, req *httpx.Request) (*httpx.Response, error)
	dead() bool
	addr() string
	close()
	retire() bool
	gen() uint64
	usesTLS() bool
}

type originLifecycle struct {
	mu       sync.Mutex
	inFlight int
	retired  bool
	onRetire func()
}

func (l *originLifecycle) begin() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.retired {
		return false
	}
	l.inFlight++
	return true
}

func (l *originLifecycle) end(closeFn func()) {
	l.mu.Lock()
	l.inFlight--
	shouldClose := l.retired && l.inFlight == 0
	l.mu.Unlock()
	if shouldClose {
		closeFn()
	}
}

func (l *originLifecycle) isRetired() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.retired
}

func (l *originLifecycle) retire(closeFn func()) bool {
	l.mu.Lock()
	if l.retired {
		l.mu.Unlock()
		return false
	}
	l.retired = true
	idle := l.inFlight == 0
	onRetire := l.onRetire
	l.mu.Unlock()
	if onRetire != nil {
		onRetire()
	}
	if idle {
		closeFn()
		return true
	}
	return false
}

type h1Origin struct {
	originLifecycle
	p       *Proxy
	net     netConfig
	via     *up.Upstream
	target  originTarget
	tls     bool
	onClose func()
	mu      sync.Mutex
	conn    atomic.Value
	br      *bufio.Reader
	addr_   string
	idle    chan bool
}

func newH1Origin(p *Proxy, nc netConfig, via *up.Upstream, t originTarget, useTLS bool, onClose func()) *h1Origin {
	return &h1Origin{p: p, net: nc, via: via, target: t, tls: useTLS, onClose: onClose, addr_: t.dialAddr()}
}

func (o *h1Origin) addr() string { return o.addr_ }

func (o *h1Origin) dead() bool { return false }

func (o *h1Origin) gen() uint64 { return o.net.gen }

func (o *h1Origin) usesTLS() bool {
	return o.tls || o.net.up.IsHTTPS() || o.via.IsHTTPS()
}

func (o *h1Origin) retire() bool { return o.originLifecycle.retire(o.close) }

type connRef struct{ c net.Conn }

func (o *h1Origin) loaded() net.Conn {
	ref, _ := o.conn.Load().(connRef)
	return ref.c
}

func (o *h1Origin) close() {
	if c := o.loaded(); c != nil {
		c.Close()
	}
	if o.onClose != nil {
		o.onClose()
	}
}

func (o *h1Origin) kill() {
	if c := o.loaded(); c != nil {
		c.Close()
		o.conn.Store(connRef{})
	}
	o.br = nil
	o.idle = nil
}

func (o *h1Origin) dial(ctx context.Context) error {
	if c := o.loaded(); c != nil {
		buffered := o.br.Buffered() > 0
		if !buffered && o.quiesce() {
			return nil
		}
		o.kill()
	}
	if o.isRetired() {
		return errOriginRetired
	}
	var conn net.Conn
	var err error
	switch {
	case o.via != nil:
		conn, err = dialProxy(ctx, o.via, o.net.insecure)
	case o.tls:
		conn, _, err = tlsDial(ctx, o.net.up, o.net.insecure, o.target, false)
	default:
		conn, err = dialTarget(ctx, o.net.up, o.net.insecure, o.target.dialHost, o.target.port)
	}
	if err != nil {
		return err
	}
	o.conn.Store(connRef{conn})
	o.br = bufio.NewReader(conn)
	return nil
}

func (o *h1Origin) watch() {
	done := make(chan bool, 1)
	o.idle = done
	c := o.loaded()
	go func() {
		var b [1]byte
		_, err := c.Read(b[:])
		done <- isTimeout(err)
	}()
}

func (o *h1Origin) quiesce() bool {
	done := o.idle
	if done == nil {
		return true
	}
	o.idle = nil
	if c := o.loaded(); c != nil {
		_ = c.SetReadDeadline(time.Now())
		alive := <-done
		_ = c.SetReadDeadline(time.Time{})
		return alive
	}
	<-done
	return false
}

func idempotentMethod(method string) bool {
	switch method {
	case "GET", "HEAD", "OPTIONS", "TRACE", "PUT", "DELETE":
		return true
	}
	return false
}

func (o *h1Origin) exchange(req *httpx.Request) (*httpx.Response, error) {
	conn := o.loaded()
	head, chunked, err := requestWireHead(req, o.via, wireVersion(req.Version))
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(head); err != nil {
		return nil, err
	}
	if chunked {
		err = writeChunked(conn, req.Body)
	} else {
		_, err = conn.Write(req.Body)
	}
	if err != nil {
		return nil, err
	}
	return readResponse(o.br, req.Method)
}

func (o *h1Origin) roundTrip(ctx context.Context, req *httpx.Request) (*httpx.Response, error) {
	if !o.begin() {
		return nil, errOriginRetired
	}
	defer o.end(o.close)
	o.mu.Lock()
	defer o.mu.Unlock()
	pooled := o.loaded()
	if err := o.dial(ctx); err != nil {
		return nil, err
	}
	reused := pooled != nil && o.loaded() == pooled
	resp, err := o.exchange(req)
	if err != nil {
		o.kill()
		if !reused || !idempotentMethod(req.Method) {
			return nil, err
		}
		if o.isRetired() {
			return nil, errOriginRetired
		}
		if err := o.dial(ctx); err != nil {
			return nil, err
		}
		if resp, err = o.exchange(req); err != nil {
			o.kill()
			return nil, err
		}
	}
	if connectionClose(resp.Version, resp.Headers) || o.isRetired() {
		o.kill()
	} else {
		o.watch()
	}
	return resp, nil
}

func (o *h1Origin) raw() (net.Conn, *bufio.Reader) {
	o.mu.Lock()
	defer o.mu.Unlock()
	conn := o.loaded()
	if conn == nil {
		return nil, nil
	}
	return conn, o.br
}

func tlsDial(ctx context.Context, u *up.Upstream, insecure bool, t originTarget, allowH2 bool) (net.Conn, string, error) {
	conn, err := dialTarget(ctx, u, insecure, t.dialHost, t.port)
	if err != nil {
		return nil, "", err
	}
	tconn, alpn, err := tlsHandshake(ctx, conn, t.sni(), allowH2, insecure)
	if err != nil {
		conn.Close()
		return nil, "", err
	}
	return tconn, alpn, nil
}

func tlsHandshake(ctx context.Context, conn net.Conn, host string, allowH2, insecure bool) (net.Conn, string, error) {
	protos := []string{"http/1.1"}
	if allowH2 {
		protos = []string{"h2", "http/1.1"}
	}
	conn.SetDeadline(time.Now().Add(handshakeTimeout))
	tconn, alpn, err := chrometls.Handshake(ctx, conn, host, protos, insecure)
	if err != nil {
		return nil, "", err
	}
	tconn.SetDeadline(time.Time{})
	return tconn, alpn, nil
}

func requestWireHead(req *httpx.Request, via *up.Upstream, version string) ([]byte, bool, error) {
	headers := req.Headers.Clone()
	headers.Remove("Proxy-Authorization")
	target := req.Path()
	if via != nil {
		scheme := req.Scheme
		if scheme == "" {
			scheme = "http"
		}
		target = scheme + "://" + authorityOf(req) + target
		if via.AuthHeader != "" {
			headers.Set("Proxy-Authorization", via.AuthHeader)
		}
	} else {
		headers.Remove("Proxy-Connection")
		if !headers.Has("Host") {
			headers.Set("Host", authorityOf(req))
		}
	}
	chunked := headers.IsChunked()
	if !chunked && (len(req.Body) > 0 || headers.Has("Content-Length")) {
		headers.Set("Content-Length", strconv.Itoa(len(req.Body)))
	}
	head := wireHead(req.Method+" "+target+" "+version, headers)
	return head, chunked, nil
}

func readResponse(br *bufio.Reader, method string) (*httpx.Response, error) {
	for {
		raw, err := httpx.ReadHead(br, maxHead)
		if err != nil {
			return nil, err
		}
		resp, err := httpx.ParseResponseHead(raw)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != 101 {
			continue
		}
		if !responseBodyAllowed(resp.StatusCode, method) {
			return resp, nil
		}
		eof := resp.Headers.ContentLength() < 0 && !resp.Headers.IsChunked()
		body, err := httpx.ReadBody(br, resp.Headers, eof)
		if err != nil {
			return nil, err
		}
		resp.Body = body
		return resp, nil
	}
}

func writeChunked(w io.Writer, body []byte) error {
	for len(body) > 0 {
		n := min(len(body), 64<<10)
		if _, err := fmt.Fprintf(w, "%x\r\n", n); err != nil {
			return err
		}
		if _, err := w.Write(body[:n]); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "\r\n"); err != nil {
			return err
		}
		body = body[n:]
	}
	_, err := io.WriteString(w, "0\r\n\r\n")
	return err
}

func writeH1Response(conn net.Conn, req *httpx.Request, resp *httpx.Response, keepAlive bool) error {
	if resp.StatusCode == 101 && resp.RawHead != nil {
		if _, err := conn.Write(resp.RawHead); err != nil {
			return err
		}
		return nil
	}
	headers := resp.Headers.Clone()
	for _, name := range []string{"Transfer-Encoding", "Connection", "Keep-Alive", "Proxy-Connection"} {
		headers.Remove(name)
	}
	version := wireVersion(req.Version)
	bodyAllowed := responseBodyAllowed(resp.StatusCode, req.Method)
	body := resp.Body
	if !bodyAllowed {
		body = nil
	} else if resp.Headers.IsChunked() && version != "HTTP/1.0" {
		headers.Set("Transfer-Encoding", "chunked")
	} else {
		headers.Set("Content-Length", strconv.Itoa(len(body)))
	}
	switch {
	case !keepAlive:
		headers.Set("Connection", "close")
	case version == "HTTP/1.0":
		headers.Set("Connection", "keep-alive")
	}
	var buf bytes.Buffer
	reason := resp.Reason
	if reason == "" {
		reason = http.StatusText(resp.StatusCode)
	}
	buf.Write(wireHead(fmt.Sprintf("%s %d %s", version, resp.StatusCode, reason), headers))
	if !bodyAllowed {
		_, err := conn.Write(buf.Bytes())
		return err
	}
	if headers.IsChunked() {
		if err := writeChunked(&buf, body); err != nil {
			return err
		}
	} else {
		buf.Write(body)
	}
	_, err := conn.Write(buf.Bytes())
	return err
}

func clientKeepAlive(req *httpx.Request, resp *httpx.Response) bool {
	return !connectionClose(req.Version, req.Headers) && !connectionClose(resp.Version, resp.Headers)
}

var errClientGone = errors.New("client disconnected")

func splitHostPort(addr string, def int) (string, int) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return strings.Trim(addr, "[]"), def
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return host, def
	}
	return host, n
}
