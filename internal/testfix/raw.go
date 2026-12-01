package testfix

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/httpx"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

const (
	readChunk    = 65536
	headLimit    = 1 << 20
	drainTimeout = 50 * time.Millisecond
)

type rawServer struct {
	ln     net.Listener
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

func listenRaw(t *testing.T, handle func(net.Conn)) *Server {
	t.Helper()
	ln := listen(t)
	rs := &rawServer{ln: ln, conns: map[net.Conn]struct{}{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			rs.mu.Lock()
			if rs.closed {
				rs.mu.Unlock()
				c.Close()
				return
			}
			rs.conns[c] = struct{}{}
			rs.mu.Unlock()
			go func() {
				defer rs.drop(c)
				handle(c)
			}()
		}
	}()
	return newServer(t, ln, "", rs.close)
}

func (rs *rawServer) drop(c net.Conn) {
	rs.mu.Lock()
	delete(rs.conns, c)
	rs.mu.Unlock()
	c.Close()
}

func (rs *rawServer) close() {
	rs.ln.Close()
	rs.mu.Lock()
	rs.closed = true
	for c := range rs.conns {
		c.Close()
	}
	rs.mu.Unlock()
}

func CloseAfterFirstServer(t *testing.T) *Server {
	t.Helper()
	return listenRaw(t, closeAfterFirst)
}

func CloseWithoutResponseServer(t *testing.T) *Server {
	t.Helper()
	return listenRaw(t, func(net.Conn) {})
}

func readUntilHeadEnd(c net.Conn) []byte {
	var buf []byte
	chunk := make([]byte, 4096)
	for !bytes.Contains(buf, []byte("\r\n\r\n")) {
		n, err := c.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if err != nil {
			break
		}
	}
	return buf
}

func closeAfterFirst(c net.Conn) {
	buf := readUntilHeadEnd(c)
	if len(buf) == 0 {
		return
	}
	line, _, _ := bytes.Cut(buf, []byte("\r\n"))
	parts := bytes.Split(line, []byte(" "))
	path := []byte("/")
	if len(parts) >= 2 {
		path = parts[1]
	}
	_, rawQuery, _ := bytes.Cut(path, []byte("?"))
	q, _ := url.ParseQuery(string(rawQuery))
	body := "step1-ok"
	if b, ok := q["body"]; ok {
		body = b[0]
	}
	status := 200
	if s, ok := q["status"]; ok {
		status, _ = strconv.Atoi(s[0])
	}
	head := "HTTP/1.1 " + strconv.Itoa(status) + " OK\r\n" +
		"Content-Length: " + strconv.Itoa(len(body)) + "\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Connection: close\r\n\r\n"
	if _, err := io.WriteString(c, head+body); err != nil {
		return
	}
	if tc, ok := c.(*net.TCPConn); ok {
		tc.CloseWrite()
	}
	drain(c)
}

func drain(c net.Conn) {
	buf := make([]byte, 4096)
	for {
		c.SetReadDeadline(time.Now().Add(drainTimeout))
		if _, err := c.Read(buf); err != nil {
			return
		}
	}
}

type forwardProxy struct {
	logPath      string
	expectedAuth string
}

func ForwardProxy(t *testing.T, logPath, requireAuth string) *Server {
	t.Helper()
	fp := &forwardProxy{logPath: logPath}
	if requireAuth != "" {
		fp.expectedAuth = "Basic " + base64.StdEncoding.EncodeToString([]byte(requireAuth))
	}
	return listenRaw(t, fp.handle)
}

func (fp *forwardProxy) handle(c net.Conn) {
	br := bufio.NewReaderSize(c, readChunk)
	for {
		head, err := httpx.ReadHead(br, headLimit)
		if err != nil || len(bytes.TrimSpace(head)) == 0 {
			return
		}
		first, _, _ := httpx.ParseHead(head)
		if strings.HasPrefix(strings.ToUpper(first), "CONNECT") {
			fp.connect(c, br, head, first)
			return
		}
		if !fp.absolute(c, br, head, first) {
			return
		}
	}
}

func (fp *forwardProxy) authorized(head []byte) bool {
	if fp.expectedAuth == "" {
		return true
	}
	_, headers, _ := httpx.ParseHead(head)
	value, ok := headers.Get("Proxy-Authorization")
	return ok && value == fp.expectedAuth
}

func (fp *forwardProxy) reject(c net.Conn, requestLine string) {
	fp.log("reject", requestLine)
	io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\n"+
		"Proxy-Authenticate: Basic realm=\"fp\"\r\n"+
		"Content-Length: 0\r\n\r\n")
}

func (fp *forwardProxy) log(kind, line string) {
	b, err := pyjson.MarshalLine(pyjson.Obj{{Key: "kind", Value: kind}, {Key: "line", Value: line}})
	if err != nil {
		return
	}
	f, err := os.OpenFile(fp.logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	f.Write(b)
	f.Close()
}

func (fp *forwardProxy) connect(c net.Conn, br *bufio.Reader, head []byte, requestLine string) {
	if !fp.authorized(head) {
		fp.reject(c, requestLine)
		return
	}
	fp.log("connect", requestLine)
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	parts := strings.Fields(requestLine)
	if len(parts) < 2 {
		return
	}
	origin, err := net.Dial("tcp", parts[1])
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		pipe(br, origin)
	}()
	go func() {
		defer wg.Done()
		pipe(origin, c)
	}()
	wg.Wait()
}

func pipe(src io.Reader, dst net.Conn) {
	buf := make([]byte, readChunk)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	dst.Close()
}

func (fp *forwardProxy) absolute(c net.Conn, br *bufio.Reader, head []byte, requestLine string) bool {
	if !fp.authorized(head) {
		fp.reject(c, requestLine)
		return false
	}
	fp.log("request", requestLine)
	parts := strings.Fields(requestLine)
	if len(parts) != 3 {
		return false
	}
	method, rawURL, version := parts[0], parts[1], parts[2]
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	var body []byte
	_, headers, _ := httpx.ParseHead(head)
	if cl, ok := headers.Get("Content-Length"); ok && cl != "" {
		n, err := strconv.Atoi(cl)
		if err != nil {
			return false
		}
		body = make([]byte, n)
		if _, err := io.ReadFull(br, body); err != nil {
			return false
		}
	}
	originURI := u.EscapedPath()
	if originURI == "" {
		originURI = "/"
	}
	if u.RawQuery != "" {
		originURI += "?" + u.RawQuery
	}
	rest := head
	if i := bytes.IndexByte(head, '\n'); i >= 0 {
		rest = head[i+1:]
	}
	originHead := method + " " + originURI + " " + version + "\r\n" + string(rest)
	origin, err := net.Dial("tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return false
	}
	defer origin.Close()
	originBr := bufio.NewReaderSize(origin, readChunk)
	if _, err := origin.Write(append([]byte(originHead), body...)); err != nil {
		return false
	}
	respHead, err := httpx.ReadHead(originBr, headLimit)
	if err != nil || len(bytes.TrimSpace(respHead)) == 0 {
		return false
	}
	if _, err := c.Write(forceConnectionClose(respHead)); err != nil {
		return false
	}
	_, respHeaders, _ := httpx.ParseHead(respHead)
	cl, ok := respHeaders.Get("Content-Length")
	if !ok {
		io.Copy(c, originBr)
		return strings.ToUpper(method) != "HEAD"
	}
	n, err := strconv.Atoi(cl)
	if err != nil {
		return false
	}
	io.CopyN(c, originBr, int64(n))
	return strings.ToUpper(method) != "HEAD"
}

func forceConnectionClose(head []byte) []byte {
	lines := bytes.Split(head, []byte("\r\n"))
	kept := lines[:1:1]
	for _, line := range lines[1:] {
		name, _, _ := bytes.Cut(line, []byte(":"))
		if !strings.EqualFold(strings.TrimSpace(string(name)), "connection") {
			kept = append(kept, line)
		}
	}
	if len(kept[len(kept)-1]) != 0 {
		kept = append(kept, []byte("Connection: close"))
	}
	return bytes.Join(kept, []byte("\r\n"))
}
