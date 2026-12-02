// See ADR-0012, ADR-0024.
package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/httpx"
)

const (
	dialTimeout      = 30 * time.Second
	handshakeTimeout = 10 * time.Second
	maxHead          = 1 << 20

	clientDisconnected = "client disconnected"
)

type upstream struct {
	raw        string
	scheme     string
	host       string
	port       int
	auth       string
	authHeader string
}

type upstreamRejected struct {
	status int
	head   []byte
}

func (e *upstreamRejected) Error() string {
	return fmt.Sprintf("upstream proxy rejected CONNECT with status %d", e.status)
}

func parseUpstream(rawURL, auth string) (*upstream, error) {
	if strings.Contains(rawURL, "@") {
		return nil, errs.Param("upstream URL must not embed credentials (user:pass@host) — pass them via the auth parameter as 'username:password'")
	}
	if !strings.Contains(rawURL, "://") {
		return nil, errs.Param("upstream URL %s must include a scheme: only http:// and https:// upstreams are supported (no SOCKS)", pyRepr(rawURL))
	}
	scheme := strings.ToLower(strings.SplitN(rawURL, "://", 2)[0])
	if scheme != "http" && scheme != "https" {
		return nil, errs.Param("unsupported upstream proxy scheme %s: only http:// and https:// upstreams are supported (no SOCKS)", pyRepr(scheme))
	}
	if auth != "" && !strings.Contains(auth, ":") {
		return nil, errs.Param("auth must be 'username:password'")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return nil, errs.Param("invalid upstream proxy URL %s: %v", pyRepr(rawURL), err)
	}
	def := 80
	if scheme == "https" {
		def = 443
	}
	host, port := httpx.SplitHostPort(u.Host, def)
	up := &upstream{raw: rawURL, scheme: scheme, host: host, port: port, auth: auth}
	if auth != "" {
		up.authHeader = "Basic " + base64.StdEncoding.EncodeToString([]byte(auth))
	}
	return up, nil
}

func (u *upstream) dialProxy(ctx context.Context) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(u.host, strconv.Itoa(u.port)))
	if err != nil {
		return nil, err
	}
	if u.scheme != "https" {
		return conn, nil
	}
	tconn := tls.Client(conn, &tls.Config{ServerName: sniName(u.host), InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
	tconn.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := tconn.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	tconn.SetDeadline(time.Time{})
	return tconn, nil
}

func dialTarget(ctx context.Context, up *upstream, host string, port int) (net.Conn, error) {
	if up == nil {
		d := net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	}
	conn, err := up.dialProxy(ctx)
	if err != nil {
		return nil, err
	}
	target := net.JoinHostPort(host, strconv.Itoa(port))
	head := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if up.authHeader != "" {
		head += "Proxy-Authorization: " + up.authHeader + "\r\n"
	}
	head += "\r\n"
	conn.SetWriteDeadline(time.Now().Add(handshakeTimeout))
	conn.SetReadDeadline(time.Now().Add(handshakeTimeout))
	defer func() {
		conn.SetWriteDeadline(time.Time{})
		conn.SetReadDeadline(time.Time{})
	}()
	if _, err := io.WriteString(conn, head); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	raw, err := httpx.ReadHead(br, maxHead)
	if err != nil {
		conn.Close()
		return nil, err
	}
	resp, err := httpx.ParseResponseHead(raw)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		conn.Close()
		return nil, &upstreamRejected{status: resp.StatusCode, head: raw}
	}
	return &bufferedConn{Conn: conn, r: br}, nil
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func sniName(host string) string {
	if net.ParseIP(host) != nil {
		return ""
	}
	return host
}

func connectFailure(err error, host string, port int) string {
	var rejected *upstreamRejected
	if errors.As(err, &rejected) {
		return rejected.Error()
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return "[Errno -2] Name or service not known"
		}
		return "[Errno -3] Temporary failure in name resolution"
	}
	if errors.Is(err, errClientGone) || errors.Is(err, context.Canceled) {
		return clientDisconnected
	}
	var op *net.OpError
	if errors.As(err, &op) {
		if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
			return connectCallFailed(syscall.ETIMEDOUT, host, port)
		}
		var errno syscall.Errno
		if errors.As(err, &errno) {
			return connectCallFailed(errno, host, port)
		}
	}
	return err.Error()
}

func connectCallFailed(errno syscall.Errno, host string, port int) string {
	if strings.Contains(host, ":") {
		return fmt.Sprintf("[Errno %d] Connect call failed ('%s', %d, 0, 0)", int(errno), host, port)
	}
	return fmt.Sprintf("[Errno %d] Connect call failed ('%s', %d)", int(errno), host, port)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func pyRepr(s string) string {
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == '\\' || r == rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString("\\n")
		case r == '\r':
			b.WriteString("\\r")
		case r == '\t':
			b.WriteString("\\t")
		case r < 0x20:
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}
