// See ADR-0012, ADR-0013.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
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

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

type originConn interface {
	roundTrip(ctx context.Context, req *httpx.Request) (*httpx.Response, error)
	dead() bool
	addr() string
	close()
}

type h1Origin struct {
	p     *Proxy
	up    *upstream
	via   *upstream
	host  string
	port  int
	tls   bool
	mu    sync.Mutex
	conn  atomic.Value
	br    *bufio.Reader
	addr_ string
	idle  chan bool
}

func newH1Origin(p *Proxy, up, via *upstream, host string, port int, useTLS bool) *h1Origin {
	return &h1Origin{p: p, up: up, via: via, host: host, port: port, tls: useTLS, addr_: net.JoinHostPort(host, strconv.Itoa(port))}
}

func (o *h1Origin) addr() string { return o.addr_ }

func (o *h1Origin) dead() bool { return false }

type connRef struct{ c net.Conn }

func (o *h1Origin) loaded() net.Conn {
	ref, _ := o.conn.Load().(connRef)
	return ref.c
}

func (o *h1Origin) close() {
	if c := o.loaded(); c != nil {
		c.Close()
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
	var conn net.Conn
	var err error
	switch {
	case o.via != nil:
		conn, err = o.via.dialProxy(ctx)
	case o.tls:
		conn, err = tlsDial(ctx, o.up, o.host, o.port, false)
	default:
		conn, err = dialTarget(ctx, o.up, o.host, o.port)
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
		if err := o.dial(ctx); err != nil {
			return nil, err
		}
		if resp, err = o.exchange(req); err != nil {
			o.kill()
			return nil, err
		}
	}
	if connectionClose(resp.Version, resp.Headers) {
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

func tlsDial(ctx context.Context, up *upstream, host string, port int, allowH2 bool) (*tls.Conn, error) {
	conn, err := dialTarget(ctx, up, host, port)
	if err != nil {
		return nil, err
	}
	tconn, err := tlsHandshake(ctx, conn, host, allowH2)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return tconn, nil
}

func tlsHandshake(ctx context.Context, conn net.Conn, host string, allowH2 bool) (*tls.Conn, error) {
	protos := []string{"http/1.1"}
	if allowH2 {
		protos = []string{"h2", "http/1.1"}
	}
	tconn := tls.Client(conn, &tls.Config{ServerName: sniName(host), InsecureSkipVerify: true, NextProtos: protos})
	tconn.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := tconn.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	tconn.SetDeadline(time.Time{})
	return tconn, nil
}

func requestWireHead(req *httpx.Request, via *upstream, version string) ([]byte, bool, error) {
	headers := req.Headers.Clone()
	headers.Remove("Proxy-Authorization")
	target := req.Path()
	if via != nil {
		scheme := req.Scheme
		if scheme == "" {
			scheme = "http"
		}
		target = scheme + "://" + authorityOf(req) + target
		if via.authHeader != "" {
			headers.Set("Proxy-Authorization", via.authHeader)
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
	body := resp.Body
	if !responseBodyAllowed(resp.StatusCode, req.Method) {
		body = nil
	} else if resp.Headers.IsChunked() {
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
	if body == nil {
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

func joinHostPort(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }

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
