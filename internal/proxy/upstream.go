// See ADR-0012, ADR-0062, ADR-0063, ADR-0067.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"time"

	up "github.com/ounissi-zakaria/odda/internal/upstream"
)

const (
	dialTimeout      = 30 * time.Second
	handshakeTimeout = 10 * time.Second
	maxHead          = 1 << 20

	clientDisconnected = "client disconnected"
)

func parseUpstream(rawURL string) (*up.Upstream, error) {
	return up.Parse(rawURL)
}

func dialProxy(ctx context.Context, u *up.Upstream, insecure bool) (net.Conn, error) {
	return u.DialProxy(ctx, dialTimeout, handshakeTimeout, insecure)
}

func dialTarget(ctx context.Context, u *up.Upstream, insecure bool, host string, port int) (net.Conn, error) {
	return up.DialTunnel(ctx, u, dialTimeout, handshakeTimeout, insecure, host, port)
}

func connectFailure(err error, host string, port int) string {
	var rejected *up.RejectedError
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
