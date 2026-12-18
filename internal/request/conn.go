package request

// See ADR-0020, ADR-0067.

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/ounissi-zakaria/odda/internal/chrometls"
	up "github.com/ounissi-zakaria/odda/internal/upstream"
)

func dialError(err error) error {
	switch {
	case err == nil:
		return nil
	case isTimeout(err):
		return errBareTimeout
	default:
		return errors.New(errnoRepr(err))
	}
}

func dialTLS(ctx context.Context, host string, port int, insecure bool, alpn string, proxy *up.Upstream) (net.Conn, string, error) {
	conn, err := up.DialTunnel(ctx, proxy, 0, 0, insecure, host, port)
	if err != nil {
		return nil, "", err
	}
	tc, negotiated, err := chrometls.Handshake(ctx, conn, host, []string{alpn}, insecure)
	if err != nil {
		conn.Close()
		return nil, "", err
	}
	return tc, negotiated, nil
}

func dialCtx(deadline time.Time) (context.Context, context.CancelFunc, error) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return nil, nil, errTimeoutBeforeConnect
	}
	ctx, cancel := context.WithTimeout(context.Background(), remaining)
	return ctx, cancel, nil
}

func openH1(host string, port int, scheme string, deadline time.Time, insecure bool, proxy *up.Upstream) (net.Conn, error) {
	ctx, cancel, err := dialCtx(deadline)
	if err != nil {
		return nil, err
	}
	defer cancel()
	if scheme != "https" {
		conn, err := up.DialTunnel(ctx, proxy, 0, 0, insecure, host, port)
		return conn, dialError(err)
	}
	tc, _, err := dialTLS(ctx, host, port, insecure, alpnH1, proxy)
	return tc, dialError(err)
}

func openH2(host string, port int, deadline time.Time, insecure bool, proxy *up.Upstream) (net.Conn, error) {
	ctx, cancel, err := dialCtx(deadline)
	if err != nil {
		return nil, err
	}
	defer cancel()
	tc, negotiated, err := dialTLS(ctx, host, port, insecure, alpnH2, proxy)
	if err != nil {
		return nil, dialError(err)
	}
	if negotiated != alpnH2 {
		tc.Close()
		return nil, errors.New("Server did not negotiate h2 (negotiated: " + pyReprOrNone(negotiated) + "). Edit the request line to HTTP/1.1.")
	}
	return tc, nil
}
