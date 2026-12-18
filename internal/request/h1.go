package request

// See ADR-0019, ADR-0020, ADR-0061.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/ounissi-zakaria/odda/internal/httpx"
	up "github.com/ounissi-zakaria/odda/internal/upstream"
)

var crlf = []byte("\r\n")

func readUntil(br *bufio.Reader, sep []byte) ([]byte, error) {
	var buf []byte
	for {
		line, err := br.ReadSlice('\n')
		buf = append(buf, line...)
		switch {
		case bytes.HasSuffix(buf, sep):
			return buf, nil
		case len(buf) > maxHeaderBytes:
			return buf, errLimitOverrun
		case err != nil && err != bufio.ErrBufferFull:
			return buf, err
		}
	}
}

func readExactly(br *bufio.Reader, n int64) ([]byte, error) {
	if n < 0 {
		return nil, errNegativeReadExactly
	}
	out := make([]byte, 0, min(n, int64(readChunk)))
	chunk := make([]byte, readChunk)
	for int64(len(out)) < n {
		want := min(n-int64(len(out)), int64(readChunk))
		m, err := br.Read(chunk[:want])
		out = append(out, chunk[:m]...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func readChunkedBody(br *bufio.Reader) ([]byte, bool, error) {
	body, err := httpx.ReadChunks(httpx.ChunkFraming{
		Line: func() (string, error) {
			line, err := readUntil(br, crlf)
			return string(line), err
		},
		ParseSize: func(text string) (int64, bool) { return pyInt(text, 16) },
		Data:      func(n int64) ([]byte, error) { return readExactly(br, n) },
		AfterData: func() error {
			_, err := readExactly(br, 2)
			return err
		},
	})
	var sizeErr *httpx.ChunkSizeError
	switch {
	case err == nil:
		return body, true, nil
	case errors.As(err, &sizeErr):
		if sizeErr.Negative {
			return nil, false, errNegativeReadExactly
		}
		return body, false, nil
	case readOutcomeOf(err) == readClosed:
		return body, false, nil
	default:
		return nil, false, chunkedReadError(err)
	}
}

func chunkedReadError(err error) error {
	if readOutcomeOf(err) == readTimedOut {
		return errBareTimeout
	}
	return err
}

func readToEnd(br *bufio.Reader) ([]byte, error) {
	var body []byte
	chunk := make([]byte, readChunk)
	for {
		n, err := br.Read(chunk)
		body = append(body, chunk[:n]...)
		if err != nil {
			if readOutcomeOf(err) == readFailed {
				return body, err
			}
			return body, nil
		}
	}
}

func bodyReadError(partial []byte, err error, expected int64) error {
	switch readOutcomeOf(err) {
	case readTimedOut:
		return errBareTimeout
	case readClosed:
		return fmt.Errorf("%d bytes read on a total of %d expected bytes", len(partial), expected)
	default:
		return err
	}
}

func headerReadError(partial []byte, err error) error {
	switch {
	case readOutcomeOf(err) == readTimedOut:
		return errBareTimeout
	case errors.Is(err, errLimitOverrun):
		return errHeadersTooLarge
	case readOutcomeOf(err) == readClosed && len(partial) > 0:
		return fmt.Errorf("connection closed before response headers ended (got %d partial bytes)", len(partial))
	default:
		return errClosedBeforeHeaders
	}
}

func readOneResponse(br *bufio.Reader, method string, deadline time.Time) (*RawResponse, bool, error) {
	if !time.Now().Before(deadline) {
		return nil, false, errTimeoutBeforeResponse
	}
	headersBytes, err := readUntil(br, []byte("\r\n\r\n"))
	if err != nil {
		return nil, false, headerReadError(headersBytes, err)
	}
	h := parseResponseHead(headersBytes)
	raw := &RawResponse{
		StatusCode: h.status, HeadersBytes: headersBytes,
		ContentType: h.contentType, ContentEncoding: h.contentEncoding,
		Upgrade: h.upgrade, WSExtensions: h.wsExtensions, WSProtocol: h.wsProtocol,
	}
	framed := true
	if h.status == 101 || h.status == 204 || h.status == 304 || strings.ToUpper(method) == "HEAD" {
		return raw, true, nil
	}
	switch {
	case strings.Contains(h.transferEncoding, "chunked"):
		raw.BodyBytes, framed, err = readChunkedBody(br)
	case h.hasContentLength:
		if h.contentLength > 0 {
			raw.BodyBytes, err = readExactly(br, h.contentLength)
			if err != nil {
				err = bodyReadError(raw.BodyBytes, err, h.contentLength)
			}
		}
	default:
		raw.BodyBytes, err = readToEnd(br)
		framed = false
	}
	if err != nil {
		return nil, false, err
	}
	return raw, framed, nil
}

func readOneResponseConn(conn net.Conn, method string, deadline time.Time) (*RawResponse, error) {
	_ = conn.SetReadDeadline(deadline)
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	raw, _, err := readOneResponse(bufio.NewReaderSize(conn, readChunk), method, deadline)
	return raw, err
}

func closeWrite(conn net.Conn) {
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

func writeErr(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(errnoRepr(err))
}

func sendH1(req *loadedRequest, deadline time.Time, insecure, allowWSUpgrade bool, proxy *up.Upstream) (*RawResponse, *websocket.Conn, error) {
	conn, err := openH1(req.meta.Host, req.meta.Port, req.meta.Scheme, deadline, insecure, proxy)
	if err != nil {
		return nil, nil, err
	}
	keepOpen := false
	defer func() {
		if !keepOpen {
			conn.Close()
		}
	}()
	if _, err := conn.Write(req.bytes); err != nil {
		return nil, nil, writeErr(err)
	}
	if isBareBody(req.parsed) {
		closeWrite(conn)
	}
	_ = conn.SetReadDeadline(deadline)
	br := bufio.NewReaderSize(conn, readChunk)
	raw, _, err := readOneResponse(br, req.parsed.Method, deadline)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return nil, nil, err
	}
	if allowWSUpgrade && isWSUpgrade(raw) {
		wsConn, uerr := upgradeConnToWebSocket(conn, br, raw)
		if uerr != nil {
			return nil, nil, uerr
		}
		keepOpen = true
		return raw, wsConn, nil
	}
	return raw, nil, nil
}

type pipelineItem struct {
	bytes  []byte
	parsed *ParsedRequest
}

func isBareBody(pr *ParsedRequest) bool {
	return len(pr.Body) > 0 && !pr.HasContentLength && !pr.HasTransferEncoding
}

// See ADR-0019.
func sendH1Pipeline(host string, port int, scheme string, items []pipelineItem, deadline time.Time, insecure bool, pipelining bool, proxy *up.Upstream) ([]*RawResponse, error) {
	conn, err := openH1(host, port, scheme, deadline, insecure, proxy)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	br := bufio.NewReaderSize(conn, readChunk)
	_ = conn.SetReadDeadline(deadline)
	responses := []*RawResponse{}
	if pipelining {
		for _, it := range items {
			_, _ = conn.Write(it.bytes)
		}
		for i, it := range items {
			raw, _, err := readOneResponse(br, it.parsed.Method, deadline)
			if err != nil {
				return nil, &pipelineError{failedStep: i, partial: responses, cause: err}
			}
			responses = append(responses, raw)
		}
		return responses, nil
	}
	for i, it := range items {
		if _, err := conn.Write(it.bytes); err != nil {
			return nil, &pipelineError{failedStep: i, partial: responses, cause: writeErr(err)}
		}
		raw, _, err := readOneResponse(br, it.parsed.Method, deadline)
		if err != nil {
			return nil, &pipelineError{failedStep: i, partial: responses, cause: err}
		}
		responses = append(responses, raw)
	}
	return responses, nil
}

// See ADR-0020.
func sendOneH1Parallel(host string, port int, scheme string, it pipelineItem, deadline time.Time, insecure bool, proxy *up.Upstream) concurrentResult {
	conn, err := openH1(host, port, scheme, deadline, insecure, proxy)
	if err != nil {
		return &StreamError{Msg: "connect failed: " + err.Error()}
	}
	defer conn.Close()
	if _, err := conn.Write(it.bytes); err != nil {
		return &StreamError{Msg: errnoRepr(err)}
	}
	if isBareBody(it.parsed) {
		closeWrite(conn)
	}
	raw, err := readOneResponseConn(conn, it.parsed.Method, deadline)
	if err != nil {
		return &StreamError{Msg: errnoRepr(err)}
	}
	return raw
}

func sendH1Parallel(host string, port int, scheme string, items []pipelineItem, deadline time.Time, insecure bool, proxy *up.Upstream) []concurrentResult {
	results := make([]concurrentResult, len(items))
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = sendOneH1Parallel(host, port, scheme, it, deadline, insecure, proxy)
		}()
	}
	wg.Wait()
	return results
}
