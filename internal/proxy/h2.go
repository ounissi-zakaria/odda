// See ADR-0012, ADR-0013.
package proxy

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/net/http2"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

type h2Origin struct {
	tr     *http2.Transport
	scheme string
	addr_  string
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	first  net.Conn
}

func (o *h2Origin) addr() string { return o.addr_ }

func (o *h2Origin) dead() bool { return false }

func (o *h2Origin) close() {
	o.mu.Lock()
	conns := o.conns
	o.conns = map[net.Conn]struct{}{}
	o.mu.Unlock()
	for c := range conns {
		c.Close()
	}
	o.tr.CloseIdleConnections()
}

func (o *h2Origin) track(c net.Conn, err error) (net.Conn, error) {
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	o.conns[c] = struct{}{}
	o.mu.Unlock()
	return c, nil
}

func (o *h2Origin) takeFirst() net.Conn {
	o.mu.Lock()
	defer o.mu.Unlock()
	c := o.first
	o.first = nil
	return c
}

func (o *h2Origin) roundTrip(ctx context.Context, req *httpx.Request) (*httpx.Response, error) {
	hreq, err := toHTTPRequest(ctx, req, o.scheme)
	if err != nil {
		return nil, err
	}
	resp, err := o.tr.RoundTrip(hreq)
	if err != nil {
		return nil, err
	}
	return fromHTTPResponse(resp)
}

func toHTTPRequest(ctx context.Context, req *httpx.Request, scheme string) (*http.Request, error) {
	path := req.Path()
	if !strings.HasPrefix(path, "/") && path != "*" {
		path = "/" + path
	}
	authority := net.JoinHostPort(req.Host, strconv.Itoa(req.Port))
	hdr := toHTTPHeader(stripConnectionSpecific(req.Headers))
	hdr.Del("Host")
	body := bytes.NewReader(req.Body)
	r, err := http.NewRequestWithContext(ctx, req.Method, scheme+"://"+authority+path, body)
	if err != nil {
		return nil, err
	}
	r.Host = authorityOf(req)
	r.Header = hdr
	r.ContentLength = int64(len(req.Body))
	r.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(req.Body)), nil
	}
	return r, nil
}

func fromHTTPResponse(resp *http.Response) (*httpx.Response, error) {
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	return &httpx.Response{
		Version:    "HTTP/2.0",
		StatusCode: resp.StatusCode,
		Reason:     reasonOf(resp.Status),
		Headers:    fromHTTPHeader(resp.Header),
		Body:       body,
	}, nil
}
