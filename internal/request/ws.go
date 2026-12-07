package request

// See ADR-0061.

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/coder/websocket"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

const wsAcceptGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type upgradedBody struct {
	conn net.Conn
	r    *bufio.Reader
}

func (b *upgradedBody) Read(p []byte) (int, error)  { return b.r.Read(p) }
func (b *upgradedBody) Write(p []byte) (int, error) { return b.conn.Write(p) }
func (b *upgradedBody) Close() error                { return b.conn.Close() }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func isWSUpgrade(raw *RawResponse) bool {
	if raw == nil || raw.StatusCode != http.StatusSwitchingProtocols {
		return false
	}
	for _, tok := range strings.Split(raw.Upgrade, ",") {
		if strings.EqualFold(strings.TrimSpace(tok), "websocket") {
			return true
		}
	}
	return false
}

func normalizeWSExtensions(extHeader string) (string, websocket.CompressionMode, error) {
	if strings.TrimSpace(extHeader) == "" {
		return "", websocket.CompressionDisabled, nil
	}
	exts := strings.Split(extHeader, ",")
	if len(exts) > 1 {
		return "", websocket.CompressionDisabled, fmt.Errorf("unsupported Sec-WebSocket-Extensions: %q", extHeader)
	}
	parts := strings.Split(exts[0], ";")
	name := strings.TrimSpace(parts[0])
	if !strings.EqualFold(name, "permessage-deflate") {
		return "", websocket.CompressionDisabled, fmt.Errorf("unsupported WebSocket extension: %q", name)
	}
	kept := []string{"permessage-deflate"}
	for _, rawParam := range parts[1:] {
		p := strings.ToLower(strings.TrimSpace(rawParam))
		if p == "" {
			continue
		}
		if p == "client_max_window_bits" || p == "client_max_window_bits=15" {
			continue
		}
		if p == "client_no_context_takeover" || p == "server_no_context_takeover" || strings.HasPrefix(p, "server_max_window_bits=") {
			kept = append(kept, p)
			continue
		}
		return "", websocket.CompressionDisabled, fmt.Errorf("unsupported permessage-deflate parameter: %q", p)
	}
	return strings.Join(kept, "; "), websocket.CompressionContextTakeover, nil
}

func wsAcceptKey(key string) string {
	sum := sha1.Sum([]byte(key + wsAcceptGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func upgradeConnToWebSocket(conn net.Conn, br *bufio.Reader, raw *RawResponse) (*websocket.Conn, error) {
	ext, compMode, err := normalizeWSExtensions(raw.WSExtensions)
	if err != nil {
		return nil, err
	}
	opts := &websocket.DialOptions{
		CompressionMode: compMode,
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				hdr := http.Header{}
				hdr.Set("Connection", "Upgrade")
				hdr.Set("Upgrade", "websocket")
				hdr.Set("Sec-WebSocket-Accept", wsAcceptKey(req.Header.Get("Sec-WebSocket-Key")))
				if ext != "" {
					hdr.Set("Sec-WebSocket-Extensions", ext)
				}
				if raw.WSProtocol != "" {
					hdr.Set("Sec-WebSocket-Protocol", raw.WSProtocol)
				}
				return &http.Response{
					Status:     "101 Switching Protocols",
					StatusCode: http.StatusSwitchingProtocols,
					Proto:      "HTTP/1.1",
					ProtoMajor: 1,
					ProtoMinor: 1,
					Header:     hdr,
					Body:       &upgradedBody{conn: conn, r: br},
					Request:    req,
				}, nil
			}),
		},
	}
	if raw.WSProtocol != "" {
		opts.Subprotocols = []string{raw.WSProtocol}
	}
	c, _, err := websocket.Dial(context.Background(), "ws://upgraded/", opts)
	return c, err
}

func directWSURL(req *loadedRequest) string {
	scheme := "ws"
	if strings.EqualFold(req.meta.Scheme, "https") {
		scheme = "wss"
	}
	host := req.parsed.HostFromHeader
	if host == "" {
		host = httpx.JoinHostPort(req.meta.Host, req.meta.Port)
	}
	return scheme + "://" + host + req.parsed.Path
}
