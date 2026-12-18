// See ADR-0062, ADR-0063, ADR-0067.
package upstream

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ounissi-zakaria/odda/internal/config"
	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/httpx"
)

const maxConnectHead = 1 << 20

type Upstream struct {
	Raw        string
	Scheme     string
	Host       string
	Port       int
	AuthHeader string
	HasAuth    bool
	User       string
	Pass       string
}

type RejectedError struct {
	Status int
	Head   []byte
}

func (e *RejectedError) Error() string {
	return fmt.Sprintf("upstream proxy rejected CONNECT with status %d", e.Status)
}

func Parse(rawURL string) (*Upstream, error) {
	if rawURL == "" {
		return nil, nil
	}
	u, err := config.ParseUpstream(rawURL)
	if err != nil {
		return nil, errs.Param("%s", err.Error())
	}
	scheme := strings.ToLower(u.Scheme)
	def := 80
	if scheme == "https" {
		def = 443
	}
	host, port := httpx.SplitHostPort(u.Host, def)
	up := &Upstream{
		Raw:        rawURL,
		Scheme:     scheme,
		Host:       host,
		Port:       port,
		AuthHeader: config.UpstreamBasicAuth(u),
	}
	if u.User != nil {
		up.HasAuth = true
		up.User = u.User.Username()
		up.Pass, _ = u.User.Password()
	}
	return up, nil
}

func (u *Upstream) IsSOCKS5() bool {
	return u != nil && config.IsSOCKS5Scheme(u.Scheme)
}

func (u *Upstream) UsesHTTPForwarding() bool {
	return u != nil && !u.IsSOCKS5()
}

func (u *Upstream) IsHTTPS() bool {
	return u != nil && u.Scheme == "https"
}

func (u *Upstream) Addr() string {
	return net.JoinHostPort(u.Host, strconv.Itoa(u.Port))
}

func (u *Upstream) DialProxy(ctx context.Context, dialTimeout, handshakeTimeout time.Duration, insecure bool) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", u.Addr())
	if err != nil {
		return nil, err
	}
	if !u.IsHTTPS() {
		return conn, nil
	}
	tconn := tls.Client(conn, &tls.Config{ServerName: u.Host, InsecureSkipVerify: insecure, NextProtos: []string{"http/1.1"}})
	stop := armHandshake(tconn, ctx, handshakeTimeout)
	err = tconn.HandshakeContext(ctx)
	stop()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return tconn, nil
}

func DialTunnel(ctx context.Context, up *Upstream, dialTimeout, handshakeTimeout time.Duration, insecure bool, host string, port int) (net.Conn, error) {
	cleanHost := strings.Trim(host, "[]")
	if up == nil {
		d := net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, "tcp", net.JoinHostPort(cleanHost, strconv.Itoa(port)))
	}
	if up.IsSOCKS5() {
		return dialSOCKS5(ctx, up, dialTimeout, handshakeTimeout, cleanHost, port)
	}
	return dialHTTPConnect(ctx, up, dialTimeout, handshakeTimeout, insecure, cleanHost, port)
}

func dialHTTPConnect(ctx context.Context, up *Upstream, dialTimeout, handshakeTimeout time.Duration, insecure bool, host string, port int) (net.Conn, error) {
	conn, err := up.DialProxy(ctx, dialTimeout, handshakeTimeout, insecure)
	if err != nil {
		return nil, err
	}
	target := net.JoinHostPort(host, strconv.Itoa(port))
	head := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if up.AuthHeader != "" {
		head += "Proxy-Authorization: " + up.AuthHeader + "\r\n"
	}
	head += "\r\n"
	stop := armHandshake(conn, ctx, handshakeTimeout)
	if _, err := io.WriteString(conn, head); err != nil {
		stop()
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	raw, err := httpx.ReadHead(br, maxConnectHead)
	stop()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	resp, err := httpx.ParseResponseHead(raw)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = conn.Close()
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return nil, &RejectedError{Status: status, Head: raw}
	}
	if br.Buffered() == 0 {
		return conn, nil
	}
	return &bufferedConn{Conn: conn, r: br}, nil
}

func dialSOCKS5(ctx context.Context, up *Upstream, dialTimeout, handshakeTimeout time.Duration, host string, port int) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", up.Addr())
	if err != nil {
		return nil, err
	}
	stop := armHandshake(conn, ctx, handshakeTimeout)
	err = socks5Handshake(conn, up, host, port)
	stop()
	if err != nil {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	return conn, nil
}

func socks5Handshake(conn net.Conn, up *Upstream, host string, port int) error {
	var greeting []byte
	if up.HasAuth {
		greeting = []byte{0x05, 0x02, 0x00, 0x02}
	} else {
		greeting = []byte{0x05, 0x01, 0x00}
	}
	if _, err := conn.Write(greeting); err != nil {
		return err
	}
	var chosen [2]byte
	if _, err := io.ReadFull(conn, chosen[:]); err != nil {
		return err
	}
	if chosen[0] != 0x05 {
		return fmt.Errorf("socks5 upstream returned unexpected protocol version %d", chosen[0])
	}
	switch chosen[1] {
	case 0x00:
	case 0x02:
		if !up.HasAuth {
			return errors.New("socks5 upstream requested username/password authentication without credentials")
		}
		if err := socks5Auth(conn, up.User, up.Pass); err != nil {
			return err
		}
	case 0xFF:
		return errors.New("socks5 upstream rejected authentication methods")
	default:
		return fmt.Errorf("socks5 upstream selected unsupported authentication method %d", chosen[1])
	}

	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00)
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 0x01)
			req = append(req, ip4...)
		} else {
			req = append(req, 0x04)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return errors.New("socks5 target hostname exceeds 255 bytes")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	if _, err := conn.Write(req); err != nil {
		return err
	}

	var reply [4]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return err
	}
	if reply[0] != 0x05 {
		return fmt.Errorf("socks5 upstream returned unexpected reply version %d", reply[0])
	}
	if reply[1] != 0x00 {
		return fmt.Errorf("socks5 upstream rejected CONNECT: %s", socks5ReplyText(reply[1]))
	}
	var drain int
	switch reply[3] {
	case 0x01:
		drain = 4 + 2
	case 0x04:
		drain = 16 + 2
	case 0x03:
		var n [1]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return err
		}
		drain = int(n[0]) + 2
	default:
		return fmt.Errorf("socks5 upstream returned unknown address type %d", reply[3])
	}
	if _, err := io.CopyN(io.Discard, conn, int64(drain)); err != nil {
		return err
	}
	return nil
}

func socks5Auth(conn net.Conn, user, pass string) error {
	buf := make([]byte, 0, 3+len(user)+len(pass))
	buf = append(buf, 0x01, byte(len(user)))
	buf = append(buf, user...)
	buf = append(buf, byte(len(pass)))
	buf = append(buf, pass...)
	if _, err := conn.Write(buf); err != nil {
		return err
	}
	var resp [2]byte
	if _, err := io.ReadFull(conn, resp[:]); err != nil {
		return err
	}
	if resp[0] != 0x01 {
		return fmt.Errorf("socks5 upstream returned unexpected auth version %d", resp[0])
	}
	if resp[1] != 0x00 {
		return errors.New("socks5 upstream username/password authentication failed")
	}
	return nil
}

func socks5ReplyText(code byte) string {
	switch code {
	case 0x01:
		return "general SOCKS server failure"
	case 0x02:
		return "connection not allowed by ruleset"
	case 0x03:
		return "network unreachable"
	case 0x04:
		return "host unreachable"
	case 0x05:
		return "connection refused"
	case 0x06:
		return "TTL expired"
	case 0x07:
		return "command not supported"
	case 0x08:
		return "address type not supported"
	default:
		return fmt.Sprintf("reply code 0x%02x", code)
	}
}

func armHandshake(conn net.Conn, ctx context.Context, timeout time.Duration) func() {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	if d, ok := ctx.Deadline(); ok && (deadline.IsZero() || d.Before(deadline)) {
		deadline = d
	}
	if !deadline.IsZero() {
		_ = conn.SetDeadline(deadline)
	}
	var mu sync.Mutex
	stopped := false
	stopAfter := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			_ = conn.SetDeadline(time.Unix(1, 0))
		}
	})
	return func() {
		stopAfter()
		mu.Lock()
		stopped = true
		_ = conn.SetDeadline(time.Time{})
		mu.Unlock()
	}
}

type closeWriter interface {
	CloseWrite() error
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *bufferedConn) CloseWrite() error {
	if cw, ok := c.Conn.(closeWriter); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}
