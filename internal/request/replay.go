package request

// See ADR-0020.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

const defaultReplayTimeout = 15 * time.Second

type Target struct {
	Scheme string
	Host   string
	Port   int
	IsH2   bool
}

type ReplayOptions struct {
	Insecure bool
	Timeout  time.Duration
	ProxyURL string
}

type targetKey struct {
	scheme string
	host   string
	port   int
	h2     bool
}

type replayConn struct {
	conn net.Conn
	br   *bufio.Reader
	h2   *h2Conn
}

type upstreamProxy struct {
	addr string
	tls  bool
	auth string
}

type ReplayClient struct {
	opts     ReplayOptions
	proxy    *upstreamProxy
	proxyErr error
	mu       sync.Mutex
	idle     map[targetKey][]*replayConn
	closed   bool
}

func NewReplayClient(o ReplayOptions) *ReplayClient {
	if o.Timeout <= 0 {
		o.Timeout = defaultReplayTimeout
	}
	c := &ReplayClient{opts: o, idle: map[targetKey][]*replayConn{}}
	if o.ProxyURL == "" {
		return c
	}
	u, err := url.Parse(o.ProxyURL)
	switch {
	case err != nil:
		c.proxyErr = errors.New("bad proxy URL: " + err.Error())
	case u.Scheme != "http" && u.Scheme != "https":
		c.proxyErr = errors.New("unsupported proxy scheme: " + u.Scheme)
	default:
		c.proxy = &upstreamProxy{tls: u.Scheme == "https", addr: canonicalAddr(u.Hostname(), u.Port(), u.Scheme)}
		if u.User != nil {
			c.proxy.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(u.User.String()))
		}
	}
	return c
}

func canonicalAddr(host string, port string, scheme string) string {
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

func targetPort(t Target) int {
	if t.Port != 0 {
		return t.Port
	}
	if t.Scheme == "https" {
		return 443
	}
	return 80
}

// Send replays raw on a connection to t, reusing an idle keep-alive
// connection to the same target when one exists. The response body is as
// received on the wire (transfer-decoded, content-encoded); the second
// return is the raw head bytes.
func (c *ReplayClient) Send(ctx context.Context, t Target, raw []byte) (*httpx.Response, []byte, error) {
	if c.proxyErr != nil {
		return nil, nil, c.proxyErr
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil, nil, errors.New("replay client is closed")
	}
	pr, err := parseRequest(raw, crlf)
	if err != nil {
		return nil, nil, err
	}
	if c.proxy != nil && t.Scheme != "https" {
		raw = absoluteForm(raw, t, c.proxy.auth)
	}
	deadline := time.Now().Add(c.opts.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	key := targetKey{scheme: strings.ToLower(t.Scheme), host: t.Host, port: targetPort(t), h2: t.IsH2}
	var rawResp *RawResponse
	var reusable bool
	var pc *replayConn
	for attempt := 0; ; attempt++ {
		pc = c.borrow(key)
		fresh := pc == nil
		if fresh {
			if pc, err = c.connect(ctx, t); err != nil {
				return nil, nil, err
			}
		}
		rawResp, reusable, err = exchange(ctx, pc, t, raw, pr, deadline)
		if err == nil {
			break
		}
		pc.conn.Close()
		if fresh || attempt > 0 || !staleFailure(err) {
			return nil, nil, errors.New(pyErr(err))
		}
	}
	if reusable {
		c.release(key, pc)
	} else {
		pc.conn.Close()
	}
	resp, err := toHTTPResponse(rawResp)
	return resp, rawResp.HeadersBytes, err
}

func (c *ReplayClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for key, conns := range c.idle {
		for _, pc := range conns {
			pc.conn.Close()
		}
		delete(c.idle, key)
	}
	return nil
}

func (c *ReplayClient) borrow(key targetKey) *replayConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.idle[key]
	if len(list) == 0 {
		return nil
	}
	pc := list[len(list)-1]
	c.idle[key] = list[:len(list)-1]
	return pc
}

func (c *ReplayClient) release(key targetKey, pc *replayConn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		pc.conn.Close()
		return
	}
	c.idle[key] = append(c.idle[key], pc)
}

// staleFailure reports a pooled connection that the server closed while
// idle: nothing came back, so one fresh attempt is in order.
func staleFailure(err error) bool {
	return errors.Is(err, errClosedBeforeHeaders) || errors.Is(err, errClosedBeforeComplete) || readOutcomeOf(err) == readClosed
}

func arm(conn net.Conn, ctx context.Context, deadline time.Time) func() {
	_ = conn.SetDeadline(deadline)
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			select {
			case <-done:
			default:
				_ = conn.SetDeadline(time.Now())
			}
		case <-done:
		}
	}()
	return func() {
		close(done)
		_ = conn.SetDeadline(time.Time{})
	}
}

func exchange(ctx context.Context, pc *replayConn, t Target, raw []byte, pr *ParsedRequest, deadline time.Time) (*RawResponse, bool, error) {
	defer arm(pc.conn, ctx, deadline)()
	if pc.h2 != nil {
		return h2RoundTrip(pc.h2, pr, t, deadline)
	}
	return h1RoundTrip(pc, raw, pr, deadline)
}

func h1RoundTrip(pc *replayConn, raw []byte, pr *ParsedRequest, deadline time.Time) (*RawResponse, bool, error) {
	if _, err := pc.conn.Write(raw); err != nil {
		return nil, false, err
	}
	halfClose := isBareBody(pr)
	if halfClose {
		closeWrite(pc.conn)
	}
	raw2, framed, err := readOneResponse(pc.br, pr.Method, deadline)
	if err != nil {
		return nil, false, err
	}
	_, respHeaders, _ := httpx.ParseHead(raw2.HeadersBytes)
	reusable := framed && !halfClose && !hasCloseToken(pr.Headers) && !hasCloseToken(respHeaders)
	return raw2, reusable, nil
}

func hasCloseToken(headers httpx.Headers) bool {
	for _, v := range headers.GetAll("Connection") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "close") {
				return true
			}
		}
	}
	return false
}

func h2RoundTrip(c *h2Conn, pr *ParsedRequest, t Target, deadline time.Time) (*RawResponse, bool, error) {
	fields, err := h2RequestFields(pr, t.Scheme, t.Host, targetPort(t))
	if err != nil {
		return nil, false, err
	}
	sid := c.nextStream()
	if err := c.writeHeaders(sid, fields, len(pr.Body) == 0); err != nil {
		return nil, false, err
	}
	if len(pr.Body) > 0 {
		if err := checkDataSize(len(pr.Body)); err != nil {
			return nil, false, err
		}
		if err := c.fr.WriteData(sid, true, pr.Body); err != nil {
			return nil, false, err
		}
	}
	if err := c.flush(); err != nil {
		return nil, false, err
	}
	defer c.setReadDeadline(deadline)()
	st := &streamResult{}
	for !st.ended {
		if !time.Now().Before(deadline) {
			return nil, false, errH2Timeout
		}
		events, err := c.step()
		if err != nil {
			switch readOutcomeOf(err) {
			case readClosed:
				return nil, false, errClosedBeforeComplete
			case readTimedOut:
				return nil, false, errH2Timeout
			default:
				return nil, false, err
			}
		}
		for _, ev := range events {
			if ev.kind == evGoaway {
				c.goaway = true
				continue
			}
			if ev.streamID != sid {
				continue
			}
			switch ev.kind {
			case evHeaders:
				st.headers, st.hasHeaders = ev.headers, true
			case evData:
				st.body = append(st.body, ev.data...)
			case evEnd:
				st.ended = true
			case evReset:
				return nil, false, errors.New("stream reset (error code " + strconv.Itoa(int(ev.code)) + ")")
			}
		}
	}
	if !st.hasHeaders {
		return nil, false, errNoResponseHeaders
	}
	return buildH2Response(statusCode(st.headers), st.headers, st.body), !c.goaway, nil
}

func (c *ReplayClient) connect(ctx context.Context, t Target) (*replayConn, error) {
	if c.proxy != nil {
		return c.connectViaProxy(ctx, t)
	}
	host, port := t.Host, targetPort(t)
	var conn net.Conn
	if t.Scheme == "https" {
		alpn := alpnH1
		if t.IsH2 {
			alpn = alpnH2
		}
		tc, err := dialTLS(ctx, host, port, c.opts.Insecure, alpn)
		if err != nil {
			return nil, dialError(err)
		}
		if t.IsH2 && tc.ConnectionState().NegotiatedProtocol != alpnH2 {
			tc.Close()
			return nil, errors.New("Server did not negotiate h2 (negotiated: " + pyReprOrNone(tc.ConnectionState().NegotiatedProtocol) + ")")
		}
		conn = tc
	} else {
		var d net.Dialer
		var err error
		if conn, err = d.DialContext(ctx, "tcp", joinHostPort(host, port)); err != nil {
			return nil, dialError(err)
		}
	}
	return wrapReplayConn(conn, t.IsH2)
}

func wrapReplayConn(conn net.Conn, isH2 bool) (*replayConn, error) {
	pc := &replayConn{conn: conn}
	if !isH2 {
		pc.br = bufio.NewReaderSize(conn, readChunk)
		return pc, nil
	}
	pc.h2 = newH2Conn(conn)
	if err := pc.h2.flush(); err != nil {
		conn.Close()
		return nil, errors.New(pyErr(err))
	}
	return pc, nil
}

func (c *ReplayClient) connectViaProxy(ctx context.Context, t Target) (*replayConn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", c.proxy.addr)
	if err != nil {
		return nil, dialError(err)
	}
	if c.proxy.tls {
		tc := tls.Client(conn, &tls.Config{ServerName: hostOf(c.proxy.addr), InsecureSkipVerify: c.opts.Insecure})
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, dialError(err)
		}
		conn = tc
	}
	host, port := t.Host, targetPort(t)
	if t.Scheme == "https" || t.IsH2 {
		tunnel, err := c.connectTunnel(ctx, conn, host, port)
		if err != nil {
			conn.Close()
			return nil, err
		}
		conn = tunnel
		if t.Scheme == "https" {
			alpn := alpnH1
			if t.IsH2 {
				alpn = alpnH2
			}
			tc := tls.Client(tunnel, &tls.Config{ServerName: host, InsecureSkipVerify: c.opts.Insecure, NextProtos: []string{alpn}})
			if err := tc.HandshakeContext(ctx); err != nil {
				conn.Close()
				return nil, dialError(err)
			}
			if t.IsH2 && tc.ConnectionState().NegotiatedProtocol != alpnH2 {
				conn.Close()
				return nil, errors.New("Server did not negotiate h2 (negotiated: " + pyReprOrNone(tc.ConnectionState().NegotiatedProtocol) + ")")
			}
			conn = tc
		}
	}
	return wrapReplayConn(conn, t.IsH2)
}

// connectTunnel opens a CONNECT tunnel through the proxy and returns the
// connection with the proxy's reply consumed.
func (c *ReplayClient) connectTunnel(ctx context.Context, conn net.Conn, host string, port int) (net.Conn, error) {
	stop := arm(conn, ctx, time.Now().Add(c.opts.Timeout))
	defer stop()
	target := joinHostPort(host, port)
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if c.proxy.auth != "" {
		req += "Proxy-Authorization: " + c.proxy.auth + "\r\n"
	}
	req += "\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(conn, readChunk)
	head, err := httpx.ReadHead(br, maxHeaderBytes)
	if err != nil {
		return nil, err
	}
	first, _, _ := httpx.ParseHead(head)
	parts := strings.SplitN(first, " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[1], "2") {
		return nil, errors.New("proxy CONNECT failed: " + first)
	}
	return bufferedConn{Conn: conn, br: br}, nil
}

type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (b bufferedConn) Read(p []byte) (int, error) { return b.br.Read(p) }

func hostOf(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

func absoluteForm(raw []byte, t Target, auth string) []byte {
	i := bytes.IndexAny(raw, "\r\n")
	var line, rest string
	if i < 0 {
		line, rest = string(raw), ""
	} else {
		line, rest = string(raw[:i]), string(raw[i:])
	}
	parts := strings.SplitN(line, " ", 3)
	if len(parts) == 3 && strings.HasPrefix(parts[1], "/") {
		line = parts[0] + " " + t.Scheme + "://" + joinHostPort(t.Host, targetPort(t)) + parts[1] + " " + parts[2]
	}
	out := line
	if auth != "" {
		if rest == "" {
			rest = "\r\n"
		}
		out += "\r\nProxy-Authorization: " + auth
	}
	return []byte(out + rest)
}

func toHTTPResponse(raw *RawResponse) (*httpx.Response, error) {
	first, headers, err := httpx.ParseHead(raw.HeadersBytes)
	if err != nil {
		return nil, err
	}
	resp := &httpx.Response{Headers: headers, Body: raw.BodyBytes, RawHead: raw.HeadersBytes}
	parts := strings.SplitN(first, " ", 3)
	resp.Version = parts[0]
	if len(parts) >= 2 {
		resp.StatusCode, _ = strconv.Atoi(parts[1])
	}
	if len(parts) == 3 {
		resp.Reason = parts[2]
	}
	return resp, nil
}
