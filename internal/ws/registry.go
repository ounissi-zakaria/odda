package ws

// See ADR-0061.

import (
	"context"
	"errors"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/ounissi-zakaria/odda/internal/errs"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/pyjson"
)

const (
	KindProxied = "proxied"
	KindDirect  = "direct"

	maxCloseReasonBytes = 123
	sendTimeout         = 30 * time.Second
)

type entry struct {
	flowID    string
	url       string
	kind      string
	browserID *string
	wsFile    string
	openedAt  float64
	server    *websocket.Conn
	closeFn   func(websocket.StatusCode, string) error
	closed    chan struct{}
	closeOnce sync.Once
	closing   atomic.Bool
}

type Registry struct {
	w       *flowstore.Writer
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	closed  bool
	entries map[string]*entry
	wg      sync.WaitGroup
}

func New(w *flowstore.Writer) *Registry {
	ctx, cancel := context.WithCancel(context.Background())
	return &Registry{
		w:       w,
		ctx:     ctx,
		cancel:  cancel,
		entries: map[string]*entry{},
	}
}

func DecodePayload(opcode string, content *string, file *string) ([]byte, error) {
	if content != nil && file != nil {
		return nil, errs.Param("Provide either content or file, not both")
	}
	if content == nil && file == nil {
		return nil, errs.Param("Provide content <string> or file <path>")
	}
	if opcode != "text" && opcode != "binary" {
		return nil, errs.Param("opcode must be 'text' or 'binary', got %s", pyjson.Repr(opcode))
	}
	if file != nil {
		data, err := os.ReadFile(*file)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, errs.Param("File not found: %s", *file)
			}
			return nil, err
		}
		return data, nil
	}
	if opcode == "binary" {
		data, err := flowstore.Latin1Encode(*content)
		if err != nil {
			return nil, errs.Param("%v", err)
		}
		return data, nil
	}
	return []byte(*content), nil
}

func (r *Registry) unregister(e *entry) {
	e.closeOnce.Do(func() {
		r.mu.Lock()
		if r.entries[e.flowID] == e {
			delete(r.entries, e.flowID)
		}
		r.mu.Unlock()
		close(e.closed)
	})
}

func (r *Registry) RegisterProxied(flowID, rawURL string, browserID *string, server *websocket.Conn, closeFn func(websocket.StatusCode, string) error) func() {
	var bid *string
	if browserID != nil {
		cp := *browserID
		bid = &cp
	}
	e := &entry{
		flowID:    flowID,
		url:       rawURL,
		kind:      KindProxied,
		browserID: bid,
		wsFile:    r.w.WSFilePath(flowID),
		openedAt:  flowstore.Now(),
		server:    server,
		closeFn:   closeFn,
		closed:    make(chan struct{}),
	}
	r.mu.Lock()
	r.entries[flowID] = e
	r.mu.Unlock()
	return func() { r.unregister(e) }
}

func (r *Registry) AttachDirect(flowID, rawURL string, server *websocket.Conn) {
	server.SetReadLimit(-1)
	var closeMu sync.Mutex
	var toolClose *struct {
		code   int
		reason string
	}
	var peerClosed bool
	e := &entry{
		flowID:   flowID,
		url:      rawURL,
		kind:     KindDirect,
		wsFile:   r.w.WSFilePath(flowID),
		openedAt: flowstore.Now(),
		server:   server,
		closed:   make(chan struct{}),
	}
	e.closeFn = func(code websocket.StatusCode, reason string) error {
		closeMu.Lock()
		if peerClosed {
			closeMu.Unlock()
			return errs.Param("WebSocket flow %s is already closed", flowID)
		}
		toolClose = &struct {
			code   int
			reason string
		}{code: int(code), reason: reason}
		closeMu.Unlock()
		_ = server.Close(code, reason)
		return nil
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		server.CloseNow()
		return
	}
	r.entries[flowID] = e
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		defer r.unregister(e)
		for {
			typ, data, err := server.Read(r.ctx)
			if err != nil {
				closeMu.Lock()
				peerClosed = true
				tc := toolClose
				closeMu.Unlock()
				if tc != nil {
					c, rs := tc.code, tc.reason
					_ = r.w.WriteWSClose(flowID, &c, &rs, true)
				} else {
					var code *int
					var reason *string
					var ce websocket.CloseError
					if errors.As(err, &ce) {
						c := int(ce.Code)
						code, reason = &c, &ce.Reason
					}
					_ = r.w.WriteWSClose(flowID, code, reason, r.ctx.Err() != nil)
				}
				server.CloseNow()
				return
			}
			opcode := "text"
			content := flowstore.UTF8Replace(data)
			if typ == websocket.MessageBinary {
				opcode = "binary"
				content = flowstore.Latin1Decode(data)
			}
			_ = r.w.WriteWSMessage(flowID, "server", opcode, content, flowstore.Now())
		}
	}()
}

func (r *Registry) List() []map[string]any {
	r.mu.Lock()
	items := make([]*entry, 0, len(r.entries))
	for _, e := range r.entries {
		items = append(items, e)
	}
	r.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		if items[i].openedAt != items[j].openedAt {
			return items[i].openedAt < items[j].openedAt
		}
		return items[i].flowID < items[j].flowID
	})
	out := make([]map[string]any, 0, len(items))
	for _, e := range items {
		var bid any
		if e.browserID != nil {
			bid = *e.browserID
		}
		out = append(out, map[string]any{
			"flow_id":    e.flowID,
			"url":        e.url,
			"kind":       e.kind,
			"browser_id": bid,
			"ws_file":    e.wsFile,
			"opened_at":  e.openedAt,
		})
	}
	return out
}

func (r *Registry) Send(ctx context.Context, flowID, opcode string, payload []byte) (map[string]any, error) {
	var msgType websocket.MessageType
	var content string
	switch opcode {
	case "text":
		msgType = websocket.MessageText
		content = flowstore.UTF8Replace(payload)
	case "binary":
		msgType = websocket.MessageBinary
		content = flowstore.Latin1Decode(payload)
	default:
		return nil, errs.Param("opcode must be 'text' or 'binary', got %s", pyjson.Repr(opcode))
	}
	e, err := r.lookup(flowID)
	if err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if err := e.server.Write(wctx, msgType, payload); err != nil {
		return nil, errs.Browser("WebSocket send on flow %s failed: %v", flowID, err)
	}
	if err := r.w.WriteWSMessageInjected(flowID, "client", opcode, content, flowstore.Now()); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, errs.Param("WebSocket flow %s closed during send", flowID)
		}
		return nil, err
	}
	return map[string]any{
		"flow_id": flowID,
		"opcode":  opcode,
		"bytes":   len(payload),
		"ws_file": e.wsFile,
	}, nil
}

func (r *Registry) CloseSocket(ctx context.Context, flowID string, code int, reason string) (map[string]any, error) {
	if !validCloseCode(code) {
		return nil, errs.Param("invalid WebSocket close code %d: use 1000-1014 (excluding 1004, 1005, 1006) or 3000-4999", code)
	}
	if len(reason) > maxCloseReasonBytes {
		return nil, errs.Param("WebSocket close reason exceeds %d bytes (got %d)", maxCloseReasonBytes, len(reason))
	}
	e, err := r.lookup(flowID)
	if err != nil {
		return nil, err
	}
	if !e.closing.CompareAndSwap(false, true) {
		return nil, errs.Param("WebSocket flow %s is already closing", flowID)
	}
	if err := e.closeFn(websocket.StatusCode(code), reason); err != nil {
		r.unregister(e)
		return nil, err
	}
	if e.kind == KindProxied {
		r.unregister(e)
	} else {
		select {
		case <-e.closed:
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	return map[string]any{
		"flow_id": flowID,
		"code":    code,
		"reason":  reason,
		"ws_file": e.wsFile,
	}, nil
}

func (r *Registry) Close() {
	r.cancel()
	r.mu.Lock()
	r.closed = true
	direct := make([]*entry, 0, len(r.entries))
	for _, e := range r.entries {
		if e.kind == KindDirect {
			direct = append(direct, e)
		}
	}
	r.mu.Unlock()
	for _, e := range direct {
		e.server.CloseNow()
	}
	r.wg.Wait()
}

func (r *Registry) lookup(flowID string) (*entry, error) {
	r.mu.Lock()
	e := r.entries[flowID]
	r.mu.Unlock()
	if e == nil || e.closing.Load() {
		return nil, errs.Param("WebSocket flow %s is not open in this session (use ws_list to see open WebSockets)", flowID)
	}
	return e, nil
}

func validCloseCode(code int) bool {
	switch code {
	case 1004, 1005, 1006, 1015:
		return false
	}
	return (code >= 1000 && code <= 1014) || (code >= 3000 && code <= 4999)
}
