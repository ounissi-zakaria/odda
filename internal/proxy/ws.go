// See ADR-0041, ADR-0061.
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
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/exchange"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/httpx"
	up "github.com/ounissi-zakaria/odda/internal/upstream"
)

const wsCompression = websocket.CompressionNoContextTakeover

type wsTransport struct {
	up         *up.Upstream
	insecure   bool
	target     originTarget
	resp       *httpx.Response
	err        error
	serverAddr string
	conn       net.Conn
}

func (t *wsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host, port := splitHostPort(req.URL.Host, 80)
	if req.URL.Scheme == "https" && port == 80 {
		port = 443
	}
	dialHost := t.target.dialHost
	if dialHost == "" {
		dialHost = host
	}
	sniHost := t.target.sni()
	if sniHost == "" {
		sniHost = host
	}
	conn, err := dialTarget(req.Context(), t.up, t.insecure, dialHost, port)
	if err != nil {
		t.err = err
		return nil, err
	}
	t.conn = conn
	t.serverAddr = conn.RemoteAddr().String()
	if req.URL.Scheme == "https" {
		tconn, _, err := tlsHandshake(req.Context(), conn, sniHost, false, t.insecure)
		if err != nil {
			t.err = err
			t.close()
			return nil, err
		}
		t.conn = tconn
	}
	headers := httpx.Headers{{Name: "Host", Value: req.Host}}
	for k, vv := range req.Header {
		for _, v := range vv {
			headers = append(headers, httpx.Header{Name: k, Value: v})
		}
	}
	head := wireHead(req.Method+" "+req.URL.RequestURI()+" HTTP/1.1", headers)
	t.conn.SetWriteDeadline(time.Now().Add(handshakeTimeout))
	t.conn.SetReadDeadline(time.Now().Add(handshakeTimeout))
	_, werr := t.conn.Write(head)
	if werr != nil {
		t.err = werr
		t.close()
		return nil, werr
	}
	br := bufio.NewReader(t.conn)
	raw, rerr := httpx.ReadHead(br, maxHead)
	t.conn.SetWriteDeadline(time.Time{})
	t.conn.SetReadDeadline(time.Time{})
	if rerr != nil {
		t.err = rerr
		t.close()
		return nil, rerr
	}
	resp, perr := httpx.ParseResponseHead(raw)
	if perr != nil {
		t.err = perr
		t.close()
		return nil, perr
	}
	t.resp = resp
	first, _, _ := httpx.ParseHead(raw)
	hr := &http.Response{
		Status:     strings.TrimPrefix(first, "HTTP/1.1 "),
		StatusCode: resp.StatusCode,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     toHTTPHeader(resp.Headers),
		Request:    req,
	}
	if resp.StatusCode != 101 {
		eof := resp.Headers.ContentLength() < 0 && !resp.Headers.IsChunked()
		resp.Body, _ = httpx.ReadBody(br, resp.Headers, eof)
		hr.Body = io.NopCloser(bytes.NewReader(resp.Body))
		t.close()
		return hr, nil
	}
	hr.Body = &hijackBody{conn: t.conn, r: br}
	return hr, nil
}

func (t *wsTransport) close() {
	if t.conn != nil {
		t.conn.Close()
		t.conn = nil
	}
}

type hijackBody struct {
	conn net.Conn
	r    *bufio.Reader
}

func (b *hijackBody) Read(p []byte) (int, error)  { return b.r.Read(p) }
func (b *hijackBody) Write(p []byte) (int, error) { return b.conn.Write(p) }
func (b *hijackBody) Close() error                { return b.conn.Close() }

type hijackWriter struct {
	conn  net.Conn
	brw   *bufio.ReadWriter
	hdr   http.Header
	wrote bool
}

func (h *hijackWriter) Header() http.Header { return h.hdr }

func (h *hijackWriter) WriteHeader(code int) {
	if h.wrote {
		return
	}
	h.wrote = true
	var b bytes.Buffer
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", code, http.StatusText(code))
	h.hdr.Write(&b)
	b.WriteString("\r\n")
	h.brw.Writer.Write(b.Bytes())
}

func (h *hijackWriter) Write(p []byte) (int, error) {
	if !h.wrote {
		h.WriteHeader(http.StatusOK)
	}
	return h.brw.Writer.Write(p)
}

func (h *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return h.conn, h.brw, nil }

func wsSubprotocols(req *httpx.Request) []string {
	var out []string
	for _, v := range req.Headers.GetAll("Sec-WebSocket-Protocol") {
		for _, part := range strings.Split(v, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func wsForwardHeaders(req *httpx.Request) http.Header {
	hdr := toHTTPHeader(stripConnectionSpecific(req.Headers))
	hdr.Del("Host")
	for k := range hdr {
		if strings.HasPrefix(strings.ToLower(k), "sec-websocket-") {
			hdr.Del(k)
		}
	}
	return hdr
}

func (cc *clientConn) handleWebSocket(ex *exchange.Exchange, w clientWriter, target originTarget) {
	req := ex.Request
	nc := cc.p.networkConfig()
	t := &wsTransport{up: nc.up, insecure: nc.insecure, target: target}
	u := &url.URL{Scheme: "ws", Host: net.JoinHostPort(req.Host, strconv.Itoa(req.Port))}
	if req.Scheme == "https" {
		u.Scheme = "wss"
	}
	if pu, err := url.ParseRequestURI(req.Path()); err == nil {
		u.Path, u.RawPath, u.RawQuery = pu.Path, pu.RawPath, pu.RawQuery
	}
	subprotos := wsSubprotocols(req)
	ctx, cancel := context.WithTimeout(cc.ctx, dialTimeout+handshakeTimeout)
	defer cancel()
	client := &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	server, _, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient:      client,
		HTTPHeader:      wsForwardHeaders(req),
		Host:            authorityOf(req),
		Subprotocols:    subprotos,
		CompressionMode: wsCompression,
	})
	ex.ServerAddr = t.serverAddr
	if err != nil {
		t.close()
		if t.resp != nil && t.resp.StatusCode != 101 {
			ex.Response = t.resp
			cc.respond(w, ex, req)
			return
		}
		if t.err != nil {
			err = &dialError{err: t.err}
		}
		cc.fail(w, ex, req, err)
		return
	}
	ex.WS = true
	ex.Response = t.resp
	if _, err := cc.p.opts.Capture.Response(ex.FlowID, ex.Response, true); err != nil {
		cc.p.logf("capture response failed: %v", err)
	}
	cc.runHook("response", func(c Chain) error { return c.Response(ex) })
	if ex.Err != nil {
		server.CloseNow()
		t.close()
		cc.fail(w, ex, req, ex.Err)
		return
	}
	conn := cc.rawConn()
	if conn == nil {
		server.CloseNow()
		t.close()
		return
	}
	hw := &hijackWriter{conn: conn, brw: &bufio.ReadWriter{Reader: cc.br, Writer: bufio.NewWriter(conn)}, hdr: http.Header{}}
	r := &http.Request{
		Method:     http.MethodGet,
		URL:        u,
		Host:       authorityOf(req),
		Header:     toHTTPHeader(req.Headers),
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
	}
	clientWS, err := websocket.Accept(hw, r.WithContext(cc.ctx), &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		Subprotocols:       subprotos,
		CompressionMode:    wsCompression,
	})
	hw.brw.Writer.Flush()
	if err != nil {
		cc.p.logf("websocket accept from %s failed: %v", ex.ClientAddr, err)
		server.CloseNow()
		t.close()
		return
	}
	displayURL := &url.URL{Scheme: u.Scheme, Host: authorityOf(req), Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}
	cc.relayWebSocket(ex, clientWS, server, displayURL.String())
	t.close()
}

func wsOpcode(t websocket.MessageType) string {
	if t == websocket.MessageBinary {
		return "binary"
	}
	return "text"
}

func (cc *clientConn) relayWebSocket(ex *exchange.Exchange, client, server *websocket.Conn, wsURL string) {
	client.SetReadLimit(-1)
	server.SetReadLimit(-1)
	var closeMu sync.Mutex
	var closed bool
	var wg sync.WaitGroup
	if cc.p.opts.WS != nil {
		unregister := cc.p.opts.WS.RegisterProxied(ex.FlowID, wsURL, ex.BrowserID, server, func(code websocket.StatusCode, reason string) error {
			closeMu.Lock()
			if closed {
				closeMu.Unlock()
				return errs.Param("WebSocket flow %s is already closed", ex.FlowID)
			}
			closed = true
			c := int(code)
			rs := reason
			if err := cc.p.opts.Capture.WSClose(ex.FlowID, &c, &rs, true); err != nil {
				cc.p.logf("capture websocket close failed: %v", err)
			}
			closeMu.Unlock()
			go func() {
				_ = client.Close(code, reason)
			}()
			_ = server.Close(code, reason)
			return nil
		})
		defer unregister()
	}
	pump := func(src, dst *websocket.Conn, from string) {
		defer wg.Done()
		for {
			typ, data, err := src.Read(cc.ctx)
			if err != nil {
				closeMu.Lock()
				alreadyClosed := closed
				closed = true
				closeMu.Unlock()
				if !alreadyClosed {
					cc.closeWebSocket(ex, err, from, dst)
				}
				return
			}
			msg := exchange.WSMessage{From: from, Opcode: wsOpcode(typ)}
			if msg.Opcode == "binary" {
				msg.Content = flowstore.Latin1Decode(data)
			} else {
				msg.Content = flowstore.UTF8Replace(data)
			}
			closeMu.Lock()
			if closed {
				closeMu.Unlock()
				return
			}
			if err := cc.p.opts.Capture.WSMessage(ex.FlowID, msg.From, msg.Opcode, msg.Content); err != nil {
				cc.p.logf("capture websocket message failed: %v", err)
			}
			closeMu.Unlock()
			if chain := cc.p.opts.Chain; chain != nil {
				if err := chain.WSMessage(ex, msg); err != nil {
					cc.p.logf("websocket_message hook failed: %v", err)
				}
			}
			dstTyp := websocket.MessageBinary
			if typ == websocket.MessageText {
				dstTyp = websocket.MessageText
			}
			if err := dst.Write(cc.ctx, dstTyp, data); err != nil {
				closeMu.Lock()
				alreadyClosed := closed
				closed = true
				closeMu.Unlock()
				if !alreadyClosed {
					cc.closeWebSocket(ex, err, from, dst)
				}
				return
			}
		}
	}
	wg.Add(2)
	go pump(client, server, "client")
	go pump(server, client, "server")
	wg.Wait()
	client.CloseNow()
	server.CloseNow()
}

func (cc *clientConn) closeWebSocket(ex *exchange.Exchange, err error, from string, dst *websocket.Conn) {
	var code *int
	var reason *string
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		c := int(ce.Code)
		code, reason = &c, &ce.Reason
	}
	if err := cc.p.opts.Capture.WSClose(ex.FlowID, code, reason, from == "client"); err != nil {
		cc.p.logf("capture websocket close failed: %v", err)
	}
	if cc.ctx.Err() != nil {
		dst.CloseNow()
		return
	}
	if code != nil {
		dst.Close(websocket.StatusCode(*code), *reason)
		return
	}
	dst.CloseNow()
}
