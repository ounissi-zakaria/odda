// See ADR-0012, ADR-0013, ADR-0018, ADR-0050, ADR-0041, ADR-0062, ADR-0063, ADR-0066.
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
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ounissi-zakaria/odda/internal/exchange"
	"github.com/ounissi-zakaria/odda/internal/httpx"
	up "github.com/ounissi-zakaria/odda/internal/upstream"
)

const (
	probeInterval = 250 * time.Millisecond
	probeTimeout  = 50 * time.Millisecond
)

type clientWriter interface {
	writeResponse(req *httpx.Request, resp *httpx.Response) error
}

type dialError struct{ err error }

func (e *dialError) Error() string { return e.err.Error() }
func (e *dialError) Unwrap() error { return e.err }

type originTarget struct {
	scheme   string
	dialHost string
	sniHost  string
	port     int
}

func (t originTarget) dialAddr() string {
	return net.JoinHostPort(t.dialHost, strconv.Itoa(t.port))
}

func (t originTarget) sni() string {
	if t.sniHost != "" {
		return t.sniHost
	}
	return t.dialHost
}

func (t originTarget) poolKey() string {
	key := t.scheme + "://" + t.dialAddr()
	if t.scheme == "https" && t.sni() != t.dialHost {
		key += "|" + t.sni()
	}
	return key
}

type tunnelInfo struct {
	captureHost string
	target      originTarget
	active      bool
}

func isIPLiteral(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}

func (t tunnelInfo) requestHost(candidate string) string {
	if isIPLiteral(t.captureHost) && candidate != "" {
		return candidate
	}
	return t.captureHost
}

type clientConn struct {
	p         *Proxy
	listener  *listener
	browserID *string
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	conn      net.Conn
	br        *bufio.Reader
	pool      map[string]originConn
	detached  map[originConn]struct{}
	tunnel    tunnelInfo
	noProbe   bool
	closed    bool
	dialMu    sync.Mutex
	pushback  []byte
}

func (p *Proxy) track(c net.Conn, l *listener) *clientConn {
	ctx, cancel := context.WithCancel(p.ctx)
	cc := &clientConn{p: p, listener: l, browserID: l.browserID, ctx: ctx, cancel: cancel, conn: c, br: bufio.NewReader(c), pool: map[string]originConn{}, detached: map[originConn]struct{}{}}
	p.mu.Lock()
	p.conns[cc] = struct{}{}
	p.mu.Unlock()
	return cc
}

func (p *Proxy) removeConn(cc *clientConn) {
	p.mu.Lock()
	delete(p.conns, cc)
	p.mu.Unlock()
}

func (cc *clientConn) close() bool {
	cc.mu.Lock()
	if cc.closed {
		cc.mu.Unlock()
		return false
	}
	cc.closed = true
	origins := cc.pool
	cc.pool = nil
	detached := cc.detached
	cc.detached = nil
	conn := cc.conn
	cc.mu.Unlock()
	cc.cancel()
	for _, o := range origins {
		o.close()
	}
	for o := range detached {
		o.close()
	}
	if conn != nil {
		conn.Close()
	}
	return true
}

func (cc *clientConn) dropDetached(o originConn) {
	cc.mu.Lock()
	delete(cc.detached, o)
	cc.mu.Unlock()
}

func (cc *clientConn) detachOrigin(key string, o originConn) bool {
	cc.mu.Lock()
	if cc.closed || cc.pool[key] != o {
		cc.mu.Unlock()
		return false
	}
	delete(cc.pool, key)
	cc.detached[o] = struct{}{}
	cc.mu.Unlock()
	return true
}

func (cc *clientConn) reattachOrClose(key string, o originConn) {
	cc.mu.Lock()
	if !cc.closed && !cc.p.staleOrigin(o) && cc.pool[key] == nil {
		delete(cc.detached, o)
		cc.pool[key] = o
		cc.mu.Unlock()
		return
	}
	delete(cc.detached, o)
	cc.mu.Unlock()
	o.close()
}

func (cc *clientConn) retireStaleOrigins() int {
	cc.mu.Lock()
	if cc.closed {
		cc.mu.Unlock()
		return 0
	}
	var stale []originConn
	for k, o := range cc.pool {
		if cc.p.staleOrigin(o) {
			delete(cc.pool, k)
			cc.detached[o] = struct{}{}
			stale = append(stale, o)
		}
	}
	cc.mu.Unlock()
	closed := 0
	for _, o := range stale {
		if o.retire() {
			closed++
		}
	}
	return closed
}

func (cc *clientConn) rawConn() net.Conn {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	return cc.conn
}

func (cc *clientConn) setConn(c net.Conn) {
	cc.mu.Lock()
	cc.conn = c
	cc.mu.Unlock()
}

func (cc *clientConn) clientAddr() string {
	if c := cc.rawConn(); c != nil {
		return c.RemoteAddr().String()
	}
	return ""
}

func (cc *clientConn) serve() {
	defer cc.p.removeConn(cc)
	defer cc.close()
	cc.serveH1()
}

func (cc *clientConn) serveH1() {
	for {
		req, ok := cc.readRequest()
		if !ok {
			return
		}
		if req.Method == "CONNECT" {
			cc.handleConnect(req)
			return
		}
		if !cc.exchange(h1ClientWriter{cc: cc}, req) {
			return
		}
	}
}

func (cc *clientConn) writeRaw(raw []byte) error {
	conn := cc.rawConn()
	if conn == nil {
		return net.ErrClosed
	}
	_, err := conn.Write(raw)
	return err
}

func (cc *clientConn) readRequest() (*httpx.Request, bool) {
	raw, err := httpx.ReadHead(cc.br, maxHead)
	if err != nil {
		switch {
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		case errors.Is(err, httpx.ErrHeaderTooLarge):
			cc.writeRaw(wireResponse("HTTP/1.1", plainResponse("HTTP/1.1", 431, "Request Header Fields Too Large")))
		default:
			cc.writeRaw(wireResponse("HTTP/1.1", plainResponse("HTTP/1.1", 400, "Bad Request")))
		}
		return nil, false
	}
	req, err := httpx.ParseRequestHead(raw)
	if err != nil {
		cc.writeRaw(wireResponse("HTTP/1.1", plainResponse("HTTP/1.1", 400, "Bad Request")))
		return nil, false
	}
	if hasToken(req.Headers, "Expect", "100-continue") {
		cc.writeRaw([]byte("HTTP/1.1 100 Continue\r\n\r\n"))
	}
	body, err := httpx.ReadBody(cc.br, req.Headers, false)
	if err != nil {
		return nil, false
	}
	req.Body = body
	if cc.tunnel.active && req.Method != "CONNECT" {
		req.Host = cc.tunnel.requestHost(req.Host)
		req.Port = cc.tunnel.target.port
	}
	req.Headers.Remove("Proxy-Authorization")
	if req.Method != "CONNECT" && !strings.HasPrefix(req.Target, "/") {
		if u, err := url.Parse(req.Target); err == nil && (u.Scheme == "https" || u.Scheme == "wss") {
			if _, _, err := net.SplitHostPort(u.Host); err != nil {
				req.Port = 443
			}
		}
	}
	return req, true
}

func (cc *clientConn) probe() bool {
	if cc.br.Buffered() > 0 {
		return false
	}
	conn := cc.rawConn()
	if conn == nil {
		return true
	}
	if err := conn.SetReadDeadline(time.Now().Add(probeTimeout)); err != nil {
		return true
	}
	var buf [4096]byte
	n, err := conn.Read(buf[:])
	conn.SetReadDeadline(time.Time{})
	if n > 0 {
		cc.pushback = append(cc.pushback, buf[:n]...)
		return false
	}
	return err != nil && !isTimeout(err)
}

func (cc *clientConn) restorePushback() {
	if len(cc.pushback) == 0 {
		return
	}
	cc.br = bufio.NewReader(io.MultiReader(bytes.NewReader(cc.pushback), cc.br))
	cc.pushback = nil
}

func (cc *clientConn) watch(fn func(context.Context) error) error {
	if cc.noProbe {
		return fn(cc.ctx)
	}
	ctx, cancel := context.WithCancel(cc.ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	ticker := time.NewTicker(probeInterval)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			cc.restorePushback()
			if err != nil && cc.probe() {
				return errClientGone
			}
			return err
		case <-ticker.C:
			if cc.probe() {
				cancel()
				<-done
				return errClientGone
			}
		}
	}
}

func (cc *clientConn) runHook(name string, fn func(Chain) error) {
	chain := cc.p.opts.Chain
	if chain == nil {
		return
	}
	if err := fn(chain); err != nil {
		cc.p.logf("%s hook failed: %v", name, err)
	}
}

func (cc *clientConn) exchange(w clientWriter, req *httpx.Request) bool {
	scheme := req.Scheme
	if cc.tunnel.active {
		scheme = cc.tunnel.target.scheme
	} else if scheme == "" {
		scheme = "http"
	} else if scheme == "ws" {
		scheme = "http"
	} else if scheme == "wss" {
		scheme = "https"
	}
	port := req.Port
	if port == 0 {
		port = 80
		if scheme == "https" {
			port = 443
		}
	}
	req.Scheme, req.Port = scheme, port
	origScheme, origHost, origPort := req.Scheme, req.Host, req.Port
	ex := &exchange.Exchange{
		ID:         cc.p.next.Add(1),
		Request:    req,
		BrowserID:  cc.browserID,
		Scheme:     scheme,
		Metadata:   map[string]any{},
		ClientAddr: cc.clientAddr(),
		StartTime:  time.Now(),
		WS:         isWebSocketUpgrade(req),
		Ignored:    !cc.tunnel.active && cc.p.shouldIgnore(req.Host),
	}
	if !ex.Ignored {
		flowID, err := cc.p.opts.Capture.Request(req, cc.browserID, scheme, port)
		if err != nil {
			cc.p.logf("capture request failed: %v", err)
		}
		ex.FlowID = flowID
		cc.runHook("request", func(c Chain) error { return c.Request(ex) })
		if ex.Err != nil {
			return cc.fail(w, ex, req, ex.Err)
		}
	}
	if ex.Response == nil {
		target := originTarget{scheme: req.Scheme, dialHost: req.Host, sniHost: req.Host, port: req.Port}
		if cc.tunnel.active && req.Host == origHost && req.Port == origPort && req.Scheme == origScheme {
			target = cc.tunnel.target
		}
		for {
			origin, err := cc.originFor(target)
			if err != nil {
				return cc.fail(w, ex, req, err)
			}
			ex.ServerAddr = origin.addr()
			if ex.WS && !ex.Ignored {
				cc.handleWebSocket(ex, w, target)
				return false
			}
			if isUpgrade(req) {
				if h1, ok := origin.(*h1Origin); ok {
					if !cc.detachOrigin(target.poolKey(), origin) {
						continue
					}
					return cc.upgradeTunnel(w, ex, req, target.poolKey(), h1)
				}
			}
			resp, err := origin.roundTrip(cc.ctx, req)
			if errors.Is(err, errOriginRetired) {
				continue
			}
			if err != nil {
				return cc.fail(w, ex, req, err)
			}
			ex.Response = resp
			break
		}
	}
	return cc.respond(w, ex, req)
}

func (cc *clientConn) respond(w clientWriter, ex *exchange.Exchange, req *httpx.Request) bool {
	if !ex.Ignored {
		if _, err := cc.p.opts.Capture.Response(ex.FlowID, ex.Response, ex.WS); err != nil {
			cc.p.logf("capture response failed: %v", err)
		}
		cc.runHook("response", func(c Chain) error { return c.Response(ex) })
		if ex.Err != nil {
			return cc.fail(w, ex, req, ex.Err)
		}
	}
	if err := w.writeResponse(req, ex.Response); err != nil {
		cc.p.logf("write to %s failed: %v", ex.ClientAddr, err)
		return false
	}
	return clientKeepAlive(req, ex.Response)
}

func failureMessage(err error, req *httpx.Request) string {
	var d *dialError
	if errors.As(err, &d) {
		return connectFailure(d.err, req.Host, req.Port)
	}
	switch {
	case errors.Is(err, io.EOF):
		return "server closed connection"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected EOF"
	}
	return err.Error()
}

func (cc *clientConn) fail(w clientWriter, ex *exchange.Exchange, req *httpx.Request, err error) bool {
	if errors.Is(err, errClientGone) {
		return false
	}
	msg := failureMessage(err, req)
	drained := cc.ctx.Err() != nil
	if drained {
		msg = clientDisconnected
	}
	ex.Err = err
	if !ex.Ignored {
		if _, err := cc.p.opts.Capture.Error(ex.FlowID, msg); err != nil {
			cc.p.logf("capture error failed: %v", err)
		}
	}
	if drained || msg == clientDisconnected {
		return false
	}
	body := msg
	var d *dialError
	if errors.As(err, &d) {
		body = cannotConnect(req.Host, req.Port, msg)
	}
	if err := w.writeResponse(req, badGateway(body)); err != nil {
		return false
	}
	return !connectionClose(req.Version, req.Headers)
}

func cannotConnect(host string, port int, msg string) string {
	return fmt.Sprintf("Cannot connect to %s:%d: %s If you plan to route traffic through odda, adjust the connection settings.", host, port, msg)
}

type poolState int

const (
	poolStored poolState = iota
	poolStale
	poolClosed
)

func (cc *clientConn) setOrigin(key string, o originConn) poolState {
	cc.mu.Lock()
	if cc.closed {
		cc.mu.Unlock()
		o.close()
		return poolClosed
	}
	if cc.p.staleOrigin(o) {
		cc.mu.Unlock()
		o.close()
		return poolStale
	}
	prev := cc.pool[key]
	if prev != nil && prev != o {
		cc.detached[prev] = struct{}{}
	}
	cc.pool[key] = o
	cc.mu.Unlock()
	if prev != nil && prev != o {
		prev.retire()
	}
	return poolStored
}

func (cc *clientConn) originFor(t originTarget) (originConn, error) {
	key := t.poolKey()
	cc.dialMu.Lock()
	defer cc.dialMu.Unlock()
	for {
		cc.mu.Lock()
		o := cc.pool[key]
		cc.mu.Unlock()
		if o != nil && !o.dead() && !cc.p.staleOrigin(o) {
			return o, nil
		}
		o, err := cc.dialOrigin(t)
		if err != nil {
			if errors.Is(err, errClientGone) {
				return nil, err
			}
			return nil, &dialError{err: err}
		}
		switch cc.setOrigin(key, o) {
		case poolStored:
			return o, nil
		case poolClosed:
			return nil, errClientGone
		}
	}
}

func (cc *clientConn) dialOrigin(t originTarget) (originConn, error) {
	nc := cc.p.networkConfig()
	if t.scheme == "http" {
		var via *up.Upstream
		if nc.up.UsesHTTPForwarding() {
			via = nc.up
		}
		var o *h1Origin
		o = newH1Origin(cc.p, nc, via, t, false, func() { cc.dropDetached(o) })
		return o, cc.watch(func(ctx context.Context) error { return o.dial(ctx) })
	}
	var tconn net.Conn
	var alpn string
	err := cc.watch(func(ctx context.Context) error {
		tc, a, err := tlsDial(ctx, nc.up, nc.insecure, t, true)
		tconn, alpn = tc, a
		return err
	})
	if err != nil {
		return nil, err
	}
	return cc.originOverTLS(tconn, alpn, t, nc), nil
}

func (cc *clientConn) originOverTLS(tconn net.Conn, alpn string, t originTarget, nc netConfig) originConn {
	if alpn != "h2" {
		var o *h1Origin
		o = newH1Origin(cc.p, nc, nil, t, true, func() { cc.dropDetached(o) })
		o.conn.Store(connRef{tconn})
		o.br = bufio.NewReader(tconn)
		return o
	}
	var o *h2Origin
	o = newH2Origin(cc.p, nc, t, tconn, alpn, func() { cc.dropDetached(o) })
	return o
}

func (cc *clientConn) handleConnect(req *httpx.Request) {
	host, port := httpx.SplitHostPort(req.Target, 443)
	req.Host, req.Port = host, port
	target := net.JoinHostPort(host, strconv.Itoa(port))
	ignored := cc.p.shouldIgnore(host)
	nc := cc.p.networkConfig()
	var conn net.Conn
	err := cc.watch(func(ctx context.Context) error {
		c, err := dialTarget(ctx, nc.up, nc.insecure, host, port)
		conn = c
		return err
	})
	if err != nil {
		if errors.Is(err, errClientGone) {
			return
		}
		var rejected *up.RejectedError
		if errors.As(err, &rejected) {
			cc.writeRaw(rejected.Head)
			return
		}
		msg := connectFailure(err, host, port)
		if msg == clientDisconnected {
			return
		}
		if !ignored {
			cc.p.recordConnectError(req, cc.browserID, msg)
		}
		cc.writeRaw(wireResponse("HTTP/1.1", badGateway(cannotConnect(host, port, msg))))
		return
	}
	if err := cc.writeRaw([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		conn.Close()
		return
	}
	if ignored {
		cc.passthrough(conn)
		return
	}
	first, err := cc.br.Peek(3)
	if err != nil || len(first) < 3 {
		conn.Close()
		return
	}
	if !startsLikeTLSRecord(first) {
		ot := originTarget{scheme: "http", dialHost: host, port: port}
		var origin *h1Origin
		origin = newH1Origin(cc.p, nc, nil, ot, false, func() { cc.dropDetached(origin) })
		origin.conn.Store(connRef{conn})
		origin.br = bufio.NewReader(conn)
		if cc.setOrigin(ot.poolKey(), origin) == poolClosed {
			return
		}
		cc.tunnel = tunnelInfo{captureHost: host, target: ot, active: true}
		cc.serveH1()
		return
	}
	sni, err := cc.peekClientHelloSNI()
	if err != nil {
		conn.Close()
		return
	}
	if isIPLiteral(host) && sni != "" && cc.p.shouldIgnore(sni) {
		cc.passthrough(conn)
		return
	}
	captureHost := host
	if isIPLiteral(host) && sni != "" {
		captureHost = sni
		req.Host = sni
	}
	sniHost := host
	if sni != "" {
		sniHost = sni
	}
	ot := originTarget{scheme: "https", dialHost: host, sniHost: sniHost, port: port}
	var tconn net.Conn
	var alpn string
	err = cc.watch(func(ctx context.Context) error {
		t, a, err := tlsHandshake(ctx, conn, sniHost, true, nc.insecure)
		tconn, alpn = t, a
		return err
	})
	if err != nil {
		conn.Close()
		if errors.Is(err, errClientGone) {
			return
		}
		msg := fmt.Sprintf("TLS handshake with %s failed: %v", target, err)
		cc.p.recordConnectError(req, cc.browserID, msg)
		return
	}
	origin := cc.originOverTLS(tconn, alpn, ot, nc)
	if cc.setOrigin(ot.poolKey(), origin) == poolClosed {
		return
	}
	clientTLS, err := cc.mitmHandshake(sniHost, alpn == "h2")
	if err != nil {
		return
	}
	cc.tunnel = tunnelInfo{captureHost: captureHost, target: ot, active: true}
	if clientTLS.ConnectionState().NegotiatedProtocol == "h2" {
		cc.noProbe = true
		serveH2(cc, clientTLS)
		return
	}
	cc.serveH1()
}

var errStopPeek = errors.New("stop clienthello peek")

type peekConn struct {
	r   io.Reader
	raw net.Conn
}

func (c peekConn) Read(p []byte) (int, error)         { return c.r.Read(p) }
func (c peekConn) Write([]byte) (int, error)          { return 0, errStopPeek }
func (c peekConn) Close() error                       { return nil }
func (c peekConn) LocalAddr() net.Addr                { return c.raw.LocalAddr() }
func (c peekConn) RemoteAddr() net.Addr               { return c.raw.RemoteAddr() }
func (c peekConn) SetDeadline(t time.Time) error      { return c.raw.SetDeadline(t) }
func (c peekConn) SetReadDeadline(t time.Time) error  { return c.raw.SetReadDeadline(t) }
func (c peekConn) SetWriteDeadline(t time.Time) error { return nil }

func (cc *clientConn) peekClientHelloSNI() (string, error) {
	raw := cc.rawConn()
	if raw == nil {
		return "", errClientGone
	}
	var buf bytes.Buffer
	var sni string
	var gotHello bool
	raw.SetReadDeadline(time.Now().Add(handshakeTimeout))
	err := tls.Server(peekConn{r: io.TeeReader(cc.br, &buf), raw: raw}, &tls.Config{
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			gotHello = true
			sni = hello.ServerName
			return nil, errStopPeek
		},
	}).HandshakeContext(cc.ctx)
	raw.SetDeadline(time.Time{})
	if buf.Len() > 0 {
		cc.br = bufio.NewReader(io.MultiReader(bytes.NewReader(buf.Bytes()), cc.br))
		_, _ = cc.br.Peek(1)
	}
	if !gotHello {
		return "", err
	}
	return sni, nil
}

func startsLikeTLSRecord(d []byte) bool {
	return d[0] == 0x16 && d[1] == 0x03 && d[2] <= 0x03
}

func (cc *clientConn) mitmHandshake(host string, originH2 bool) (*tls.Conn, error) {
	raw := cc.rawConn()
	nextProtos := []string{"http/1.1"}
	if originH2 {
		nextProtos = []string{"h2", "http/1.1"}
	}
	clientTLS := tls.Server(&bufferedConn{Conn: raw, r: cc.br}, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: nextProtos,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := hello.ServerName
			if name == "" {
				name = host
			}
			return cc.p.ca.leafFor(name)
		},
	})
	clientTLS.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := clientTLS.HandshakeContext(cc.ctx); err != nil {
		raw.Close()
		return nil, err
	}
	clientTLS.SetDeadline(time.Time{})
	cc.setConn(clientTLS)
	cc.br = bufio.NewReader(clientTLS)
	return clientTLS, nil
}

type closeWriter interface {
	CloseWrite() error
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(closeWriter); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

func (cc *clientConn) passthrough(origin net.Conn) {
	client := cc.rawConn()
	if client == nil {
		origin.Close()
		return
	}
	stop := context.AfterFunc(cc.ctx, func() {
		origin.Close()
		client.Close()
	})
	defer stop()
	defer origin.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(origin, cc.br)
		closeWrite(origin)
	}()
	_, _ = io.Copy(client, origin)
	closeWrite(client)
	_ = client.SetReadDeadline(time.Now())
	<-done
}

func (cc *clientConn) upgradeTunnel(w clientWriter, ex *exchange.Exchange, req *httpx.Request, key string, o *h1Origin) bool {
	resp, err := o.roundTrip(cc.ctx, req)
	if err != nil {
		o.close()
		return cc.fail(w, ex, req, err)
	}
	ex.Response = resp
	if resp.StatusCode != 101 {
		cc.reattachOrClose(key, o)
		return cc.respond(w, ex, req)
	}
	if !ex.Ignored {
		if _, err := cc.p.opts.Capture.Response(ex.FlowID, resp, false); err != nil {
			cc.p.logf("capture response failed: %v", err)
		}
		cc.runHook("response", func(c Chain) error { return c.Response(ex) })
	}
	if err := w.writeResponse(req, resp); err != nil {
		return false
	}
	oc, obr := o.raw()
	if oc == nil {
		return false
	}
	go func() {
		io.Copy(oc, cc.br)
		oc.Close()
	}()
	io.Copy(cc.rawConn(), obr)
	return false
}

type h1ClientWriter struct{ cc *clientConn }

func (h h1ClientWriter) writeResponse(req *httpx.Request, resp *httpx.Response) error {
	conn := h.cc.rawConn()
	if conn == nil {
		return net.ErrClosed
	}
	return writeH1Response(conn, req, resp, clientKeepAlive(req, resp))
}
