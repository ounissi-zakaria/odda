package request

// See ADR-0019, ADR-0020, ADR-0021.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"unicode"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

const (
	requestsDirName = "requests"
	metaFilename    = "meta.json"
	requestFilename = "request"

	maxHeaderBytes    = 1 << 20
	readChunk         = 65536
	maxFrameSize      = 16384
	flowControlWindow = 65535

	alpnH1 = "http/1.1"
	alpnH2 = "h2"
)

var (
	errTimeoutBeforeConnect  = errors.New("timeout before connect")
	errBareTimeout           = errors.New("TimeoutError")
	errTimeoutBeforeResponse = errors.New("timeout before reading response")
	errH2Timeout             = errors.New("timeout waiting for H2 response")
	errNoResponseHeaders     = errors.New("No response headers received")
	errClosedBeforeHeaders   = errors.New("connection closed before response headers")
	errHeadersTooLarge       = errors.New("response headers too large")
	errLimitOverrun          = errors.New("Separator is not found, and chunk exceed the limit")
	errClosedBeforeComplete  = errors.New("connection closed before response complete")
	errNoResponseReceived    = errors.New("no response received")
	errNegativeReadExactly   = errors.New("readexactly size can not be less than zero")
	errEmptyPath             = errors.New("An empty :path header is forbidden")
	errIndexOutOfRange       = errors.New("index out of range")
)

type EditableMeta struct {
	Scheme         string
	Host           string
	Port           int
	LineTerminator []byte
}

type ParsedRequest struct {
	Method              string
	Path                string
	Version             string
	Headers             []httpx.Header
	Body                []byte
	HostFromHeader      string
	HasContentLength    bool
	HasTransferEncoding bool
}

type RawResponse struct {
	StatusCode      int
	HeadersBytes    []byte
	BodyBytes       []byte
	ContentType     string
	ContentEncoding string
}

type StreamError struct{ Msg string }

func (e *StreamError) Error() string { return e.Msg }

type concurrentResult interface{ concurrent() }

func (*RawResponse) concurrent() {}
func (*StreamError) concurrent() {}

type pipelineError struct {
	failedStep int
	partial    []*RawResponse
	cause      error
}

func (e *pipelineError) Error() string { return pyErr(e.cause) }

type concurrentConnError struct {
	results []concurrentResult
	msg     string
}

func (e *concurrentConnError) Error() string { return e.msg }

type readOutcome int

const (
	readDone readOutcome = iota
	readClosed
	readTimedOut
	readFailed
)

type responseHead struct {
	status           int
	contentType      string
	contentLength    int64
	hasContentLength bool
	transferEncoding string
	contentEncoding  string
}

func asciiReplace(b []byte) string {
	out := make([]byte, 0, len(b)+8)
	for _, c := range b {
		if c < 0x80 {
			out = append(out, c)
			continue
		}
		out = append(out, 0xef, 0xbf, 0xbd)
	}
	return string(out)
}

func pyErr(err error) string {
	if err == nil {
		return ""
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		s := errno.Error()
		if s != "" {
			return fmt.Sprintf("[Errno %d] %s%s", int(errno), strings.ToUpper(s[:1]), s[1:])
		}
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return "[Errno -2] Name or service not known"
		}
		return "[Errno -3] Temporary failure in name resolution"
	}
	return err.Error()
}

func isTimeout(err error) bool {
	if errors.Is(err, errBareTimeout) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func readOutcomeOf(err error) readOutcome {
	switch {
	case err == nil:
		return readDone
	case isTimeout(err):
		return readTimedOut
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE):
		return readClosed
	default:
		return readFailed
	}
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
		case r == rune(quote) || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case !unicode.IsPrint(r):
			if r < 0x100 {
				fmt.Fprintf(&b, `\x%02x`, r)
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func pyBytesRepr(b []byte) string {
	quote := byte('\'')
	if bytes.IndexByte(b, '\'') >= 0 && bytes.IndexByte(b, '"') < 0 {
		quote = '"'
	}
	var sb strings.Builder
	sb.WriteByte('b')
	sb.WriteByte(quote)
	for _, c := range b {
		switch {
		case c == quote || c == '\\':
			sb.WriteByte('\\')
			sb.WriteByte(c)
		case c == '\n':
			sb.WriteString(`\n`)
		case c == '\r':
			sb.WriteString(`\r`)
		case c == '\t':
			sb.WriteString(`\t`)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&sb, `\x%02x`, c)
		default:
			sb.WriteByte(c)
		}
	}
	sb.WriteByte(quote)
	return sb.String()
}

func pyReprOrNone(s string) string {
	if s == "" {
		return "None"
	}
	return pyRepr(s)
}
