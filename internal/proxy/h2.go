// See ADR-0012, ADR-0013.
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

var errH2StreamFinished = errors.New("http/2 stream finished by the peer before its request was sent")

type h2Origin struct {
	originLifecycle
	p         *Proxy
	net       netConfig
	target    originTarget
	onClose   func()
	addr_     string
	mu        sync.Mutex
	first     net.Conn
	firstALPN string
	cc        *h2ClientConn
	h1        *h1Origin
	h1Ptr     atomic.Pointer[h1Origin]
	closed    bool
}

func newH2Origin(p *Proxy, nc netConfig, t originTarget, first net.Conn, firstALPN string, onClose func()) *h2Origin {
	o := &h2Origin{p: p, net: nc, target: t, onClose: onClose, addr_: t.dialAddr(), first: first, firstALPN: firstALPN}
	o.onRetire = func() {
		if h1 := o.h1Ptr.Load(); h1 != nil {
			h1.retire()
		}
	}
	return o
}

func (o *h2Origin) addr() string { return o.addr_ }

func (o *h2Origin) dead() bool { return false }

func (o *h2Origin) gen() uint64 { return o.net.gen }

func (o *h2Origin) usesTLS() bool { return true }

func (o *h2Origin) retire() bool { return o.originLifecycle.retire(o.close) }

func (o *h2Origin) close() {
	o.mu.Lock()
	o.closed = true
	first, cc, h1 := o.first, o.cc, o.h1
	o.first, o.firstALPN, o.cc, o.h1 = nil, "", nil, nil
	o.h1Ptr.Store(nil)
	o.mu.Unlock()
	if first != nil {
		first.Close()
	}
	if cc != nil {
		cc.close()
	}
	if h1 != nil {
		h1.close()
	}
	if o.onClose != nil {
		o.onClose()
	}
}

func (o *h2Origin) roundTrip(ctx context.Context, req *httpx.Request) (*httpx.Response, error) {
	if !o.begin() {
		return nil, errOriginRetired
	}
	defer o.end(o.close)
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, errClientGone
	}
	if o.h1 == nil && (o.cc == nil || !o.cc.reusable()) {
		cc, h1, err := o.connect(ctx)
		if err != nil {
			o.mu.Unlock()
			return nil, err
		}
		o.cc, o.h1 = cc, h1
		o.h1Ptr.Store(h1)
	}
	cc, h1 := o.cc, o.h1
	o.mu.Unlock()
	if h1 != nil {
		if o.isRetired() {
			h1.retire()
		}
		return h1.roundTrip(ctx, req)
	}
	return cc.roundTrip(ctx, req)
}

func (o *h2Origin) connect(ctx context.Context) (*h2ClientConn, *h1Origin, error) {
	tconn := o.first
	alpn := o.firstALPN
	o.first, o.firstALPN = nil, ""
	if tconn == nil {
		if o.isRetired() {
			return nil, nil, errOriginRetired
		}
		t, a, err := tlsDial(ctx, o.net.up, o.net.insecure, o.target, true)
		if err != nil {
			return nil, nil, &dialError{err: err}
		}
		tconn, alpn = t, a
	}
	if alpn != "h2" {
		h1 := newH1Origin(o.p, o.net, nil, o.target, true, nil)
		h1.conn.Store(connRef{tconn})
		h1.br = bufio.NewReader(tconn)
		return nil, h1, nil
	}
	cc := newH2ClientConn(ctx, o, tconn)
	go cc.readLoop()
	return cc, nil, nil
}

type h2ClientStream struct {
	id         uint32
	sendWindow int64
	recvStream uint32
	resp       *httpx.Response
	body       []byte
	err        error
	ready      chan struct{}
	done       bool
}

type h2ClientConn struct {
	o            *h2Origin
	conn         net.Conn
	br           *bufio.Reader
	bw           *bufio.Writer
	fr           *http2.Framer
	hdec         *hpack.Decoder
	henc         *hpack.Encoder
	hbuf         bytes.Buffer
	writeMu      sync.Mutex
	mu           sync.Mutex
	cond         *sync.Cond
	streams      map[uint32]*h2ClientStream
	nextID       uint32
	connSend     int64
	peerInit     int64
	peerMaxFrame uint32
	recvConn     uint32
	goAway       *http2.GoAwayFrame
	broken       error
	stop         func() bool
	closeOnce    sync.Once
}

func newH2ClientConn(ctx context.Context, o *h2Origin, conn net.Conn) *h2ClientConn {
	c := &h2ClientConn{
		o:            o,
		conn:         conn,
		br:           bufio.NewReaderSize(conn, 64<<10),
		bw:           bufio.NewWriterSize(conn, 64<<10),
		streams:      map[uint32]*h2ClientStream{},
		nextID:       1,
		connSend:     h2DefaultWindow,
		peerInit:     h2DefaultWindow,
		peerMaxFrame: h2DefaultMaxFrame,
	}
	c.cond = sync.NewCond(&c.mu)
	c.fr = http2.NewFramer(c.bw, c.br)
	c.hdec = hpack.NewDecoder(4096, nil)
	c.fr.ReadMetaHeaders = c.hdec
	c.henc = hpack.NewEncoder(&c.hbuf)
	c.bw.WriteString(http2.ClientPreface)
	c.fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: h2StreamWindow})
	c.fr.WriteWindowUpdate(0, h2StreamWindow-h2DefaultWindow)
	c.bw.Flush()
	c.stop = context.AfterFunc(ctx, func() { c.fail(ctx.Err()) })
	return c
}

func (c *h2ClientConn) reusable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.broken == nil && c.goAway == nil
}

func (c *h2ClientConn) close() {
	c.closeOnce.Do(func() {
		c.stop()
		c.conn.Close()
	})
}

func (c *h2ClientConn) write(fn func() error) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := fn(); err != nil {
		return err
	}
	return c.bw.Flush()
}

func (c *h2ClientConn) finish(st *h2ClientStream, err error) {
	if st.done {
		return
	}
	st.done, st.err = true, err
	close(st.ready)
	c.cond.Broadcast()
}

func (c *h2ClientConn) fail(err error) error {
	c.mu.Lock()
	if c.broken == nil {
		c.broken = readFailure(err)
	}
	broken := c.broken
	for _, st := range c.streams {
		c.finish(st, broken)
	}
	c.mu.Unlock()
	c.close()
	return broken
}

func readFailure(err error) error {
	switch {
	case errors.Is(err, io.EOF):
		return errors.New("server closed connection")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("unexpected EOF")
	}
	return err
}

func (c *h2ClientConn) readLoop() {
	c.fail(c.read())
}

func (c *h2ClientConn) read() error {
	for {
		f, err := c.fr.ReadFrame()
		if err != nil {
			return err
		}
		switch ff := f.(type) {
		case *http2.MetaHeadersFrame:
			if err := c.onHeaders(ff); err != nil {
				return err
			}
		case *http2.DataFrame:
			c.onData(ff)
		case *http2.SettingsFrame:
			if err := c.onSettings(ff); err != nil {
				return err
			}
		case *http2.PingFrame:
			if !ff.IsAck() {
				if err := c.write(func() error { return c.fr.WritePing(true, ff.Data) }); err != nil {
					return err
				}
			}
		case *http2.WindowUpdateFrame:
			c.onWindowUpdate(ff)
		case *http2.RSTStreamFrame:
			c.mu.Lock()
			if st := c.streams[ff.StreamID]; st != nil {
				c.finish(st, fmt.Errorf("stream reset by server (%s)", ff.ErrCode))
			}
			c.mu.Unlock()
		case *http2.GoAwayFrame:
			c.onGoAway(ff)
		}
	}
}

func (c *h2ClientConn) onHeaders(mhf *http2.MetaHeadersFrame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.streams[mhf.StreamID]
	if st == nil {
		return nil
	}
	if mhf.Truncated {
		c.finish(st, errors.New("response headers too large"))
		return nil
	}
	status := 0
	headers := httpx.Headers{}
	for _, hf := range mhf.Fields {
		if hf.Name == ":status" {
			status, _ = strconv.Atoi(hf.Value)
			continue
		}
		if strings.HasPrefix(hf.Name, ":") {
			continue
		}
		headers = append(headers, httpx.Header{Name: hf.Name, Value: hf.Value})
	}
	if st.resp == nil {
		if status >= 100 && status < 200 {
			return nil
		}
		if status == 0 {
			c.finish(st, errors.New("response headers without :status"))
			return nil
		}
		st.resp = &httpx.Response{Version: "HTTP/2.0", StatusCode: status, Headers: headers}
	}
	if mhf.StreamEnded() {
		st.resp.Body = st.body
		c.finish(st, nil)
	}
	return nil
}

func (c *h2ClientConn) onData(df *http2.DataFrame) {
	data := df.Data()
	c.mu.Lock()
	st := c.streams[df.StreamID]
	if st != nil {
		st.body = append(st.body, data...)
		st.recvStream += uint32(len(data))
	}
	c.recvConn += uint32(len(data))
	var conn, stream uint32
	if c.recvConn >= h2WindowBatch {
		conn, c.recvConn = c.recvConn, 0
	}
	if st != nil && st.recvStream >= h2WindowBatch {
		stream, st.recvStream = st.recvStream, 0
	}
	if df.StreamEnded() && st != nil {
		st.resp.Body = st.body
		c.finish(st, nil)
	}
	c.mu.Unlock()
	if conn > 0 {
		c.write(func() error { return c.fr.WriteWindowUpdate(0, conn) })
	}
	if stream > 0 {
		c.write(func() error { return c.fr.WriteWindowUpdate(df.StreamID, stream) })
	}
}

func (c *h2ClientConn) onSettings(sf *http2.SettingsFrame) error {
	if sf.IsAck() {
		return nil
	}
	c.mu.Lock()
	sf.ForeachSetting(func(v http2.Setting) error {
		switch v.ID {
		case http2.SettingInitialWindowSize:
			delta := int64(v.Val) - c.peerInit
			for _, st := range c.streams {
				st.sendWindow += delta
			}
			c.peerInit = int64(v.Val)
		case http2.SettingMaxFrameSize:
			c.peerMaxFrame = v.Val
		case http2.SettingHeaderTableSize:
			c.hdec.SetMaxDynamicTableSize(v.Val)
		}
		return nil
	})
	c.cond.Broadcast()
	c.mu.Unlock()
	return c.write(func() error { return c.fr.WriteSettingsAck() })
}

func (c *h2ClientConn) onWindowUpdate(ff *http2.WindowUpdateFrame) {
	c.mu.Lock()
	if ff.StreamID == 0 {
		c.connSend += int64(ff.Increment)
	} else if st := c.streams[ff.StreamID]; st != nil {
		st.sendWindow += int64(ff.Increment)
	}
	c.cond.Broadcast()
	c.mu.Unlock()
}

func (c *h2ClientConn) onGoAway(ff *http2.GoAwayFrame) {
	c.mu.Lock()
	c.goAway = ff
	msg := fmt.Sprintf("HTTP/2 connection closed: <ConnectionTerminated event:<ConnectionTerminated code:%d, last_stream_id:%d, additional_data:%t>>", ff.ErrCode, ff.LastStreamID, len(ff.DebugData()) > 0)
	for id, st := range c.streams {
		if id > ff.LastStreamID {
			c.finish(st, errors.New(msg))
		}
	}
	c.mu.Unlock()
}

func (c *h2ClientConn) roundTrip(ctx context.Context, req *httpx.Request) (*httpx.Response, error) {
	st := &h2ClientStream{ready: make(chan struct{})}
	defer func() {
		c.mu.Lock()
		delete(c.streams, st.id)
		c.mu.Unlock()
	}()
	err := c.writeRequest(ctx, st, req)
	if errors.Is(err, errH2StreamFinished) {
		c.mu.Lock()
		resp, reason := st.resp, st.err
		c.mu.Unlock()
		if reason != nil {
			return nil, reason
		}
		c.write(func() error { return c.fr.WriteRSTStream(st.id, http2.ErrCodeNo) })
		return resp, nil
	}
	if err != nil {
		if ctx.Err() == nil {
			return nil, err
		}
		if st.id != 0 {
			c.write(func() error { return c.fr.WriteRSTStream(st.id, http2.ErrCodeCancel) })
		}
		return nil, ctx.Err()
	}
	select {
	case <-st.ready:
	case <-ctx.Done():
		c.write(func() error { return c.fr.WriteRSTStream(st.id, http2.ErrCodeCancel) })
		return nil, ctx.Err()
	}
	c.mu.Lock()
	resp, err := st.resp, st.err
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func h2RequestFields(req *httpx.Request) []hpack.HeaderField {
	fields := []hpack.HeaderField{
		{Name: ":method", Value: req.Method},
		{Name: ":scheme", Value: req.Scheme},
		{Name: ":authority", Value: h2Authority(req)},
		{Name: ":path", Value: req.Path()},
	}
	for _, f := range stripConnectionSpecific(req.Headers) {
		name := strings.ToLower(f.Name)
		if name == "proxy-authorization" || name == "host" {
			continue
		}
		if name == "te" && !strings.EqualFold(f.Value, "trailers") {
			continue
		}
		fields = append(fields, hpack.HeaderField{Name: name, Value: f.Value})
	}
	return fields
}

func h2Authority(req *httpx.Request) string {
	authority := authorityOf(req)
	if host, port, err := net.SplitHostPort(authority); err == nil && port == strconv.Itoa(req.Port) && (req.Scheme == "https" && req.Port == 443 || req.Scheme == "http" && req.Port == 80) {
		return host
	}
	return authority
}

func (c *h2ClientConn) writeRequest(ctx context.Context, st *h2ClientStream, req *httpx.Request) error {
	c.writeMu.Lock()
	c.mu.Lock()
	broken := c.broken
	if broken == nil {
		st.id, c.nextID = c.nextID, c.nextID+2
		st.sendWindow = c.peerInit
		c.streams[st.id] = st
	}
	maxFrame := int(c.peerMaxFrame)
	c.mu.Unlock()
	if broken != nil {
		c.writeMu.Unlock()
		return broken
	}
	err := c.writeHeaderBlock(h2RequestFields(req), st.id, maxFrame, len(req.Body) == 0)
	c.writeMu.Unlock()
	if err != nil {
		return c.fail(err)
	}
	if len(req.Body) == 0 {
		return nil
	}
	return c.writeData(ctx, st, req.Body)
}

func (c *h2ClientConn) writeHeaderBlock(fields []hpack.HeaderField, id uint32, maxFrame int, endStream bool) error {
	c.hbuf.Reset()
	for _, f := range fields {
		if err := c.henc.WriteField(f); err != nil {
			return err
		}
	}
	first, rest := splitMax(c.hbuf.Bytes(), maxFrame)
	err := c.fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: first, EndHeaders: len(rest) == 0, EndStream: endStream})
	for err == nil && len(rest) > 0 {
		var chunk []byte
		chunk, rest = splitMax(rest, maxFrame)
		err = c.fr.WriteContinuation(id, len(rest) == 0, chunk)
	}
	if err != nil {
		return err
	}
	return c.bw.Flush()
}

func (c *h2ClientConn) writeData(ctx context.Context, st *h2ClientStream, data []byte) error {
	stop := context.AfterFunc(ctx, c.cond.Broadcast)
	defer stop()
	for len(data) > 0 {
		n, err := c.reserve(ctx, st, len(data))
		if err != nil {
			return err
		}
		chunk, last := data[:n], n == len(data)
		if err := c.write(func() error { return c.fr.WriteData(st.id, last, chunk) }); err != nil {
			return c.fail(err)
		}
		data = data[n:]
	}
	return nil
}

func (c *h2ClientConn) reserve(ctx context.Context, st *h2ClientStream, want int) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if st.done {
			return 0, errH2StreamFinished
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		avail := min(int64(want), c.connSend, st.sendWindow, int64(c.peerMaxFrame))
		if avail > 0 {
			c.connSend -= avail
			st.sendWindow -= avail
			return int(avail), nil
		}
		c.cond.Wait()
	}
}

func splitMax(b []byte, max int) ([]byte, []byte) {
	if len(b) <= max {
		return b, nil
	}
	return b[:max], b[max:]
}
