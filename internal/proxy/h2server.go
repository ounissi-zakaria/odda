// See ADR-0012, ADR-0013.
package proxy

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

const (
	h2StreamWindow    = 1 << 20
	h2WindowBatch     = 32 << 10
	h2DefaultWindow   = 65535
	h2DefaultMaxFrame = 16384
)

var errH2Closed = errors.New("http/2 stream closed")

type h2Stream struct {
	id         uint32
	req        *httpx.Request
	body       []byte
	sendWindow int64
	recvStream uint32
	endStream  bool
	dispatched bool
	reset      bool
}

type h2Server struct {
	cc                *clientConn
	conn              net.Conn
	br                *bufio.Reader
	bw                *bufio.Writer
	fr                *http2.Framer
	henc              *hpack.Encoder
	hbuf              bytes.Buffer
	writeMu           sync.Mutex
	mu                sync.Mutex
	cond              *sync.Cond
	streams           map[uint32]*h2Stream
	connSendWindow    int64
	recvConn          uint32
	peerInitialWindow uint32
	peerMaxFrame      uint32
	lastStream        uint32
	closed            bool
}

func serveH2(cc *clientConn, conn net.Conn) {
	s := &h2Server{
		cc:                cc,
		conn:              conn,
		br:                bufio.NewReader(conn),
		bw:                bufio.NewWriter(conn),
		streams:           map[uint32]*h2Stream{},
		connSendWindow:    h2DefaultWindow,
		peerInitialWindow: h2DefaultWindow,
		peerMaxFrame:      h2DefaultMaxFrame,
	}
	s.cond = sync.NewCond(&s.mu)
	s.fr = http2.NewFramer(s.bw, s.br)
	s.fr.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	s.henc = hpack.NewEncoder(&s.hbuf)
	s.run()
}

func (s *h2Server) run() {
	defer s.shutdown()
	preface := make([]byte, len(http2.ClientPreface))
	if _, err := io.ReadFull(s.br, preface); err != nil || string(preface) != http2.ClientPreface {
		return
	}
	if err := s.write(func() error {
		return s.fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: h2StreamWindow})
	}); err != nil {
		return
	}
	if err := s.write(func() error { return s.fr.WriteWindowUpdate(0, h2StreamWindow) }); err != nil {
		return
	}
	for {
		f, err := s.fr.ReadFrame()
		if err != nil {
			return
		}
		switch ff := f.(type) {
		case *http2.MetaHeadersFrame:
			s.onHeaders(ff)
		case *http2.DataFrame:
			s.onData(ff)
		case *http2.SettingsFrame:
			s.onSettings(ff)
		case *http2.PingFrame:
			if !ff.IsAck() {
				data := ff.Data
				s.write(func() error { return s.fr.WritePing(true, data) })
			}
		case *http2.WindowUpdateFrame:
			s.onWindowUpdate(ff)
		case *http2.RSTStreamFrame:
			s.onRST(ff.StreamID)
		}
	}
}

func (s *h2Server) shutdown() {
	s.mu.Lock()
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()
	s.conn.Close()
}

func (s *h2Server) write(fn func() error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := fn(); err != nil {
		return err
	}
	return s.bw.Flush()
}

func (s *h2Server) writeHeaders(id uint32, fields []hpack.HeaderField, endStream bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.hbuf.Reset()
	for _, f := range fields {
		if err := s.henc.WriteField(f); err != nil {
			return err
		}
	}
	if err := s.fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: s.hbuf.Bytes(), EndHeaders: true, EndStream: endStream}); err != nil {
		return err
	}
	return s.bw.Flush()
}

func (s *h2Server) writeData(st *h2Stream, data []byte, end bool) error {
	if len(data) == 0 {
		return s.write(func() error { return s.fr.WriteData(st.id, end, nil) })
	}
	for len(data) > 0 {
		n, err := s.reserve(st, len(data))
		if err != nil {
			return err
		}
		last := end && n == len(data)
		chunk := data[:n]
		if err := s.write(func() error { return s.fr.WriteData(st.id, last, chunk) }); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func (s *h2Server) reserve(st *h2Stream, want int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if s.closed || st.reset {
			return 0, errH2Closed
		}
		avail := min(int64(want), s.connSendWindow, st.sendWindow, int64(s.peerMaxFrame))
		if avail > 0 {
			s.connSendWindow -= avail
			st.sendWindow -= avail
			return int(avail), nil
		}
		s.cond.Wait()
	}
}

func (s *h2Server) status(id uint32, code int, body string) {
	fields := []hpack.HeaderField{{Name: ":status", Value: strconv.Itoa(code)}, {Name: "content-type", Value: "text/plain; charset=utf-8"}, {Name: "content-length", Value: strconv.Itoa(len(body))}}
	if err := s.writeHeaders(id, fields, body == ""); err != nil {
		return
	}
	if body != "" {
		s.mu.Lock()
		st := &h2Stream{id: id, sendWindow: int64(s.peerInitialWindow)}
		s.streams[id] = st
		s.mu.Unlock()
		s.writeData(st, []byte(body), true)
		s.mu.Lock()
		delete(s.streams, id)
		s.mu.Unlock()
	}
}

func (s *h2Server) onHeaders(mhf *http2.MetaHeadersFrame) {
	var method, path, authority, protocol string
	headers := httpx.Headers{}
	for _, hf := range mhf.Fields {
		switch hf.Name {
		case ":method":
			method = hf.Value
		case ":path":
			path = hf.Value
		case ":authority":
			authority = hf.Value
		case ":protocol":
			protocol = hf.Value
		case ":scheme":
		default:
			headers = append(headers, httpx.Header{Name: hf.Name, Value: hf.Value})
		}
	}
	id := mhf.StreamID
	switch {
	case mhf.Truncated:
		s.status(id, 431, "Request Header Fields Too Large")
		return
	case method == "" || (path == "" && method != "CONNECT"):
		s.status(id, 400, "Bad Request")
		return
	case method == "CONNECT" || protocol != "":
		s.status(id, 501, "CONNECT over HTTP/2 is not supported")
		return
	}
	port := s.cc.tunnel.target.port
	var candidate string
	if authority != "" {
		candidate, _ = httpx.SplitHostPort(authority, port)
	}
	host := s.cc.tunnel.requestHost(candidate)
	st := &h2Stream{id: id, req: &httpx.Request{Method: method, Version: "HTTP/2.0", Target: path, Scheme: "https", Host: host, Port: port, Headers: headers}}
	s.mu.Lock()
	if id <= s.lastStream {
		if st := s.streams[id]; st != nil && st.req != nil && mhf.StreamEnded() {
			st.endStream = true
			s.dispatchLocked(st)
		}
		s.mu.Unlock()
		return
	}
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.lastStream = id
	st.sendWindow = int64(s.peerInitialWindow)
	st.endStream = mhf.StreamEnded()
	s.streams[id] = st
	s.dispatchLocked(st)
	s.mu.Unlock()
}

func (s *h2Server) onData(df *http2.DataFrame) {
	data := df.Data()
	s.mu.Lock()
	st := s.streams[df.StreamID]
	if st != nil {
		st.body = append(st.body, data...)
		st.recvStream += uint32(len(data))
		st.endStream = st.endStream || df.StreamEnded()
	}
	s.recvConn += uint32(len(data))
	batch := s.recvConn >= h2WindowBatch
	var streamBatch uint32
	if st != nil && st.recvStream >= h2WindowBatch {
		streamBatch = st.recvStream
		st.recvStream = 0
	}
	if batch {
		inc := s.recvConn
		s.recvConn = 0
		s.mu.Unlock()
		s.write(func() error { return s.fr.WriteWindowUpdate(0, inc) })
	} else {
		s.mu.Unlock()
	}
	if streamBatch > 0 {
		s.write(func() error { return s.fr.WriteWindowUpdate(df.StreamID, streamBatch) })
	}
	if df.StreamEnded() && st != nil {
		s.mu.Lock()
		s.dispatchLocked(st)
		s.mu.Unlock()
	}
}

func (s *h2Server) dispatchLocked(st *h2Stream) {
	if st.dispatched || !st.endStream {
		return
	}
	st.dispatched = true
	go s.dispatch(st)
}

func (s *h2Server) dispatch(st *h2Stream) {
	st.req.Body = st.body
	s.cc.exchange(h2Writer{s: s, st: st}, st.req)
	s.mu.Lock()
	delete(s.streams, st.id)
	s.mu.Unlock()
}

func (s *h2Server) onSettings(ff *http2.SettingsFrame) {
	if ff.IsAck() {
		return
	}
	s.mu.Lock()
	ff.ForeachSetting(func(v http2.Setting) error {
		switch v.ID {
		case http2.SettingInitialWindowSize:
			delta := int64(v.Val) - int64(s.peerInitialWindow)
			for _, st := range s.streams {
				st.sendWindow += delta
			}
			s.peerInitialWindow = v.Val
		case http2.SettingMaxFrameSize:
			s.peerMaxFrame = v.Val
		}
		return nil
	})
	s.cond.Broadcast()
	s.mu.Unlock()
	s.write(func() error { return s.fr.WriteSettingsAck() })
}

func (s *h2Server) onWindowUpdate(ff *http2.WindowUpdateFrame) {
	s.mu.Lock()
	if ff.StreamID == 0 {
		s.connSendWindow += int64(ff.Increment)
	} else if st := s.streams[ff.StreamID]; st != nil {
		st.sendWindow += int64(ff.Increment)
	}
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *h2Server) onRST(id uint32) {
	s.mu.Lock()
	if st := s.streams[id]; st != nil {
		st.reset = true
		delete(s.streams, id)
	}
	s.cond.Broadcast()
	s.mu.Unlock()
}

type h2Writer struct {
	s  *h2Server
	st *h2Stream
}

func (w h2Writer) writeResponse(req *httpx.Request, resp *httpx.Response) error {
	headers := stripConnectionSpecific(resp.Headers)
	body := resp.Body
	if !responseBodyAllowed(resp.StatusCode, req.Method) {
		body = nil
	}
	fields := []hpack.HeaderField{{Name: ":status", Value: strconv.Itoa(resp.StatusCode)}}
	for _, f := range headers {
		fields = append(fields, hpack.HeaderField{Name: strings.ToLower(f.Name), Value: f.Value})
	}
	if body != nil {
		for i := range fields {
			if fields[i].Name == "content-length" {
				fields[i].Value = strconv.Itoa(len(body))
			}
		}
		if !headers.Has("Content-Length") {
			fields = append(fields, hpack.HeaderField{Name: "content-length", Value: strconv.Itoa(len(body))})
		}
	}
	if err := w.s.writeHeaders(w.st.id, fields, body == nil); err != nil {
		return err
	}
	if body == nil {
		return nil
	}
	return w.s.writeData(w.st, body, true)
}
