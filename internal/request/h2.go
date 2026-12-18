package request

// See ADR-0020.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	up "github.com/ounissi-zakaria/odda/internal/upstream"
)

const clientPreface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

type h2Conn struct {
	conn         net.Conn
	br           *bufio.Reader
	fr           *http2.Framer
	hdec         *hpack.Decoder
	henc         *hpack.Encoder
	out          bytes.Buffer
	blk          bytes.Buffer
	nextStreamID uint32
	goaway       bool
}

func newH2Conn(conn net.Conn) *h2Conn {
	c := &h2Conn{conn: conn, br: bufio.NewReaderSize(conn, readChunk), nextStreamID: 1}
	c.fr = http2.NewFramer(&c.out, c.br)
	c.hdec = hpack.NewDecoder(4096, func(hpack.HeaderField) {})
	c.fr.ReadMetaHeaders = c.hdec
	c.henc = hpack.NewEncoder(&c.blk)
	c.out.WriteString(clientPreface)
	_ = c.fr.WriteSettings(
		http2.Setting{ID: http2.SettingHeaderTableSize, Val: 4096},
		http2.Setting{ID: http2.SettingEnablePush, Val: 1},
		http2.Setting{ID: http2.SettingInitialWindowSize, Val: 65535},
		http2.Setting{ID: http2.SettingMaxFrameSize, Val: 16384},
		http2.Setting{ID: http2.SettingEnableConnectProtocol, Val: 0},
		http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: 100},
		http2.Setting{ID: http2.SettingMaxHeaderListSize, Val: 65536},
	)
	return c
}

func (c *h2Conn) nextStream() uint32 {
	id := c.nextStreamID
	c.nextStreamID += 2
	return id
}

func (c *h2Conn) flush() error {
	if c.out.Len() == 0 {
		return nil
	}
	_, err := c.conn.Write(c.out.Bytes())
	c.out.Reset()
	return err
}

func (c *h2Conn) writeHeaders(streamID uint32, fields []hpack.HeaderField, endStream bool) error {
	c.blk.Reset()
	for _, f := range fields {
		if err := c.henc.WriteField(f); err != nil {
			return err
		}
	}
	frag := c.blk.Bytes()
	first := frag
	if len(first) > maxFrameSize {
		first = first[:maxFrameSize]
	}
	if err := c.fr.WriteHeaders(http2.HeadersFrameParam{StreamID: streamID, BlockFragment: first, EndStream: endStream, EndHeaders: len(first) == len(frag)}); err != nil {
		return err
	}
	for rest := frag[len(first):]; len(rest) > 0; {
		n := min(len(rest), maxFrameSize)
		if err := c.fr.WriteContinuation(streamID, n == len(rest), rest[:n]); err != nil {
			return err
		}
		rest = rest[n:]
	}
	return nil
}

func (c *h2Conn) setReadDeadline(deadline time.Time) func() {
	_ = c.conn.SetReadDeadline(deadline)
	return func() { _ = c.conn.SetReadDeadline(time.Time{}) }
}

// See ADR-0021.
func h2RequestFields(pr *ParsedRequest, scheme, host string, port int) ([]hpack.HeaderField, error) {
	authority := pr.HostFromHeader
	if authority == "" {
		authority = host
	}
	if port != 80 && port != 443 {
		authority += ":" + strconv.Itoa(port)
	}
	fields := []hpack.HeaderField{
		{Name: ":method", Value: pr.Method},
		{Name: ":path", Value: pr.Path},
		{Name: ":scheme", Value: scheme},
		{Name: ":authority", Value: authority},
	}
	for _, h := range pr.Headers {
		if strings.EqualFold(h.Name, "host") {
			continue
		}
		name := strings.ToLower(strings.Trim(h.Name, " \t\n\r\v\f"))
		value := strings.Trim(h.Value, " \t\n\r\v\f")
		switch name {
		case "connection", "proxy-connection", "keep-alive", "transfer-encoding", "upgrade":
			continue
		}
		sensitive := name == "authorization" || name == "proxy-authorization" || (strings.Contains("cookie", name) && len(value) < 20)
		fields = append(fields, hpack.HeaderField{Name: name, Value: value, Sensitive: sensitive})
	}
	hostHeader := ""
	for _, h := range fields {
		if h.Name == "te" && !strings.EqualFold(h.Value, "trailers") {
			return nil, fmt.Errorf("Invalid value for TE header: %s", pyjson.ReprBytes([]byte(h.Value)))
		}
		if !strings.HasPrefix(h.Name, ":") {
			if h.Name == "" {
				return nil, errIndexOutOfRange
			}
			if h.Name == "host" {
				hostHeader = h.Value
			}
		}
		if h.Name == ":path" && h.Value == "" {
			return nil, errEmptyPath
		}
	}
	if hostHeader != "" && hostHeader != authority {
		return nil, fmt.Errorf("Request header block has mismatched :authority and Host headers: %s / %s", pyjson.ReprBytes([]byte(authority)), pyjson.ReprBytes([]byte(hostHeader)))
	}
	return fields, nil
}

func checkDataSize(n int) error {
	if n > flowControlWindow {
		return fmt.Errorf("Cannot send %d bytes, flow control window is %d", n, flowControlWindow)
	}
	if n > maxFrameSize {
		return fmt.Errorf("Cannot send frame size %d, max frame size is %d", n, maxFrameSize)
	}
	return nil
}

type frameKind int

const (
	evHeaders frameKind = iota
	evData
	evEnd
	evReset
	evGoaway
)

type frameEvent struct {
	kind     frameKind
	streamID uint32
	headers  []hpack.HeaderField
	data     []byte
	code     http2.ErrCode
}

type streamResult struct {
	headers    []hpack.HeaderField
	hasHeaders bool
	body       []byte
	ended      bool
}

func statusCode(headers []hpack.HeaderField) int {
	for _, h := range headers {
		if h.Name == ":status" {
			if n, ok := pyInt(h.Value, 10); ok {
				return int(n)
			}
		}
	}
	return 0
}

func (c *h2Conn) step() ([]frameEvent, error) {
	fr, err := c.fr.ReadFrame()
	if err != nil {
		return nil, err
	}
	var events []frameEvent
	switch f := fr.(type) {
	case *http2.SettingsFrame:
		if !f.IsAck() {
			_ = f.ForeachSetting(func(s http2.Setting) error {
				if s.ID == http2.SettingHeaderTableSize {
					c.hdec.SetMaxDynamicTableSize(s.Val)
				}
				return nil
			})
			_ = c.fr.WriteSettingsAck()
		}
	case *http2.PingFrame:
		if !f.IsAck() {
			_ = c.fr.WritePing(true, f.Data)
		}
	case *http2.DataFrame:
		if n := f.Header().Length; n > 0 {
			_ = c.fr.WriteWindowUpdate(0, n)
			if !f.StreamEnded() {
				_ = c.fr.WriteWindowUpdate(f.StreamID, n)
			}
		}
		events = append(events, frameEvent{kind: evData, streamID: f.StreamID, data: f.Data()})
		if f.StreamEnded() {
			events = append(events, frameEvent{kind: evEnd, streamID: f.StreamID})
		}
	case *http2.MetaHeadersFrame:
		if f.PseudoValue("status") != "" {
			events = append(events, frameEvent{kind: evHeaders, streamID: f.StreamID, headers: append([]hpack.HeaderField(nil), f.Fields...)})
		}
		if f.StreamEnded() {
			events = append(events, frameEvent{kind: evEnd, streamID: f.StreamID})
		}
	case *http2.RSTStreamFrame:
		events = append(events, frameEvent{kind: evReset, streamID: f.StreamID, code: f.ErrCode})
	case *http2.GoAwayFrame:
		events = append(events, frameEvent{kind: evGoaway, code: f.ErrCode})
	}
	if err := c.flush(); err != nil {
		return nil, errors.New(errnoRepr(err))
	}
	return events, nil
}

func sendH2(host string, port int, scheme string, pr *ParsedRequest, deadline time.Time, insecure bool, proxy *up.Upstream) (*RawResponse, error) {
	conn, err := openH2(host, port, deadline, insecure, proxy)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	c := newH2Conn(conn)
	fields, err := h2RequestFields(pr, scheme, host, port)
	if err != nil {
		return nil, err
	}
	sid := c.nextStream()
	if err := c.writeHeaders(sid, fields, len(pr.Body) == 0); err != nil {
		return nil, err
	}
	if len(pr.Body) > 0 {
		if err := checkDataSize(len(pr.Body)); err != nil {
			return nil, err
		}
		if err := c.fr.WriteData(sid, true, pr.Body); err != nil {
			return nil, err
		}
	}
	if err := c.flush(); err != nil {
		return nil, errors.New(errnoRepr(err))
	}
	defer c.setReadDeadline(deadline)()
	st := &streamResult{}
read:
	for !st.ended {
		if !time.Now().Before(deadline) {
			return nil, errH2Timeout
		}
		events, err := c.step()
		if err != nil {
			switch readOutcomeOf(err) {
			case readClosed:
				break read
			case readTimedOut:
				return nil, errH2Timeout
			default:
				return nil, err
			}
		}
		for _, ev := range events {
			if ev.streamID != sid {
				continue
			}
			switch ev.kind {
			case evHeaders:
				st.headers, st.hasHeaders = ev.headers, true
			case evData:
				st.body = append(st.body, ev.data...)
			case evEnd:
				st.ended = true
			}
		}
	}
	if !st.hasHeaders {
		return nil, errNoResponseHeaders
	}
	return buildH2Response(statusCode(st.headers), st.headers, st.body), nil
}

// See ADR-0020.
func sendH2Concurrent(host string, port int, scheme string, prs []*ParsedRequest, deadline time.Time, insecure bool, proxy *up.Upstream) ([]concurrentResult, error) {
	conn, err := openH2(host, port, deadline, insecure, proxy)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	c := newH2Conn(conn)
	n := len(prs)
	results := make([]concurrentResult, n)
	index := make(map[uint32]int, n)
	var bodies []uint32
	for i, pr := range prs {
		fields, err := h2RequestFields(pr, scheme, host, port)
		if err != nil {
			return nil, err
		}
		sid := c.nextStream()
		index[sid] = i
		if err := c.writeHeaders(sid, fields, len(pr.Body) == 0); err != nil {
			return nil, err
		}
		if len(pr.Body) > 0 {
			bodies = append(bodies, sid)
		}
	}
	if err := c.flush(); err != nil {
		return nil, errors.New(errnoRepr(err))
	}
	for _, sid := range bodies {
		body := prs[index[sid]].Body
		if len(body) > 1 {
			if err := checkDataSize(len(body) - 1); err != nil {
				return nil, err
			}
			if err := c.fr.WriteData(sid, false, body[:len(body)-1]); err != nil {
				return nil, err
			}
		}
	}
	if err := c.flush(); err != nil {
		return nil, errors.New(errnoRepr(err))
	}
	for _, sid := range bodies {
		body := prs[index[sid]].Body
		if err := c.fr.WriteData(sid, true, body[len(body)-1:]); err != nil {
			return nil, err
		}
	}
	if err := c.flush(); err != nil {
		return nil, errors.New(errnoRepr(err))
	}

	defer c.setReadDeadline(deadline)()
	states := make(map[uint32]*streamResult, n)
	for sid := range index {
		states[sid] = &streamResult{}
	}
	done := 0
	connErr := ""
read:
	for done < n && connErr == "" {
		if !time.Now().Before(deadline) {
			connErr = errH2Timeout.Error()
			break
		}
		events, err := c.step()
		if err != nil {
			switch readOutcomeOf(err) {
			case readClosed:
				connErr = errClosedBeforeComplete.Error()
			case readTimedOut:
				connErr = errH2Timeout.Error()
			default:
				return nil, err
			}
			break
		}
		for _, ev := range events {
			if ev.kind == evGoaway {
				connErr = fmt.Sprintf("connection terminated by server (error code %d)", int(ev.code))
				break read
			}
			i, tracked := index[ev.streamID]
			if !tracked || results[i] != nil {
				continue
			}
			st := states[ev.streamID]
			switch ev.kind {
			case evHeaders:
				st.headers, st.hasHeaders = ev.headers, true
			case evData:
				st.body = append(st.body, ev.data...)
			case evEnd:
				results[i] = buildH2Response(statusCode(st.headers), st.headers, st.body)
				done++
			case evReset:
				results[i] = &StreamError{Msg: fmt.Sprintf("stream reset (error code %d)", int(ev.code))}
				done++
			}
		}
	}
	for i := range results {
		if results[i] == nil {
			msg := connErr
			if msg == "" {
				msg = errNoResponseReceived.Error()
			}
			results[i] = &StreamError{Msg: msg}
		}
	}
	if connErr != "" {
		return results, &concurrentConnError{results: results, msg: connErr}
	}
	return results, nil
}
