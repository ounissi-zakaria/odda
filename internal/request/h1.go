package request

// See ADR-0019, ADR-0020.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

var crlf = []byte("\r\n")

// readUntil returns the bytes through the first newline-terminated sep
// (read line by line so nothing past it leaves the buffer), or the
// partial bytes read before the error.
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

// readExactly returns n bytes, or the partial bytes read before the error.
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

// readChunkedBody returns the decoded body and whether the terminator
// arrived before the connection closed.
func readChunkedBody(br *bufio.Reader) ([]byte, bool, error) {
	var body []byte
	for {
		sizeLine, err := readUntil(br, crlf)
		if err != nil {
			if readOutcomeOf(err) == readClosed {
				return body, false, nil
			}
			return nil, false, chunkedReadError(err)
		}
		sizeStr := sizeLine
		if i := bytes.IndexByte(sizeLine, ';'); i >= 0 {
			sizeStr = sizeLine[:i]
		}
		size, ok := pyInt(string(bytes.TrimSpace(sizeStr)), 16)
		if !ok {
			return body, false, nil
		}
		if size < 0 {
			return nil, false, errNegativeReadExactly
		}
		if size == 0 {
			for {
				line, err := readUntil(br, crlf)
				if err != nil {
					if readOutcomeOf(err) != readClosed {
						return nil, false, chunkedReadError(err)
					}
					return body, false, nil
				}
				if bytes.Equal(line, crlf) {
					return body, true, nil
				}
			}
		}
		chunk, err := readExactly(br, size)
		if err != nil {
			if readOutcomeOf(err) == readClosed {
				return body, false, nil
			}
			return nil, false, chunkedReadError(err)
		}
		body = append(body, chunk...)
		if _, err := readExactly(br, 2); err != nil {
			if readOutcomeOf(err) == readClosed {
				return body, false, nil
			}
			return nil, false, chunkedReadError(err)
		}
	}
}

// chunkedReadError maps a non-close failure inside the chunked reader the
// way asyncio.wait_for surfaces it: a timeout is a bare TimeoutError, the
// rest are the transport's own errors.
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

// bodyReadError maps a failed readexactly: a timeout is a bare
// TimeoutError, a close is an IncompleteReadError, the rest are the
// transport's own errors.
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

// readOneResponse reads one response; framed reports whether its body
// ended on its own framing (not on a close or a timeout), so the
// connection can carry another exchange.
func readOneResponse(br *bufio.Reader, method string, deadline time.Time) (*RawResponse, bool, error) {
	if !time.Now().Before(deadline) {
		return nil, false, errTimeoutBeforeResponse
	}
	headersBytes, err := readUntil(br, []byte("\r\n\r\n"))
	if err != nil {
		return nil, false, headerReadError(headersBytes, err)
	}
	h := parseResponseHead(headersBytes)
	raw := &RawResponse{StatusCode: h.status, HeadersBytes: headersBytes, ContentType: h.contentType, ContentEncoding: h.contentEncoding}
	framed := true
	if h.status == 204 || h.status == 304 || strings.ToUpper(method) == "HEAD" {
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
	return errors.New(pyErr(err))
}

func sendH1(host string, port int, scheme, method string, requestBytes []byte, deadline time.Time, insecure bool, hasBody, hasContentLength, hasTransferEncoding bool) (*RawResponse, error) {
	conn, err := openH1(host, port, scheme, deadline, insecure)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.Write(requestBytes); err != nil {
		return nil, writeErr(err)
	}
	if hasBody && !hasContentLength && !hasTransferEncoding {
		closeWrite(conn)
	}
	return readOneResponseConn(conn, method, deadline)
}

type pipelineItem struct {
	bytes  []byte
	parsed *ParsedRequest
}

func isBareBody(pr *ParsedRequest) bool {
	return len(pr.Body) > 0 && !pr.HasContentLength && !pr.HasTransferEncoding
}

// See ADR-0019.
func sendH1Pipeline(host string, port int, scheme string, items []pipelineItem, deadline time.Time, insecure bool, pipelining bool) ([]*RawResponse, error) {
	conn, err := openH1(host, port, scheme, deadline, insecure)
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
func sendOneH1Parallel(host string, port int, scheme string, it pipelineItem, deadline time.Time, insecure bool) concurrentResult {
	conn, err := openH1(host, port, scheme, deadline, insecure)
	if err != nil {
		return &StreamError{Msg: "connect failed: " + err.Error()}
	}
	defer conn.Close()
	if _, err := conn.Write(it.bytes); err != nil {
		return &StreamError{Msg: pyErr(err)}
	}
	if isBareBody(it.parsed) {
		closeWrite(conn)
	}
	raw, err := readOneResponseConn(conn, it.parsed.Method, deadline)
	if err != nil {
		return &StreamError{Msg: pyErr(err)}
	}
	return raw
}

func sendH1Parallel(host string, port int, scheme string, items []pipelineItem, deadline time.Time, insecure bool) []concurrentResult {
	results := make([]concurrentResult, len(items))
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = sendOneH1Parallel(host, port, scheme, it, deadline, insecure)
		}()
	}
	wg.Wait()
	return results
}
