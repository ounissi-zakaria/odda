package flowstore

import (
	"sync"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

// See ADR-0031, ADR-0041.

// Capture records exchanges as Flows: the request when it is seen, the
// response or error when the exchange ends, and WebSocket messages while
// the socket lives.
type Capture struct {
	w       *Writer
	mu      sync.Mutex
	pending map[string]pendingFlow
}

type pendingFlow struct {
	meta      RequestMeta
	browserID *string
	startMS   float64
}

func NewCapture(w *Writer) *Capture {
	return &Capture{w: w, pending: map[string]pendingFlow{}}
}

func (c *Capture) Writer() *Writer { return c.w }

// Request stores the request exactly as first seen and returns the flow id
// the exchange will be recorded under. scheme and port come from the
// routing decision (CONNECT or absolute-form), not from the wire bytes.
func (c *Capture) Request(req *httpx.Request, browserID *string, scheme string, port int) (string, error) {
	flowID, err := c.w.AllocFlowID()
	if err != nil {
		return "", err
	}
	target := req.Path()
	if req.Method == "CONNECT" {
		target = req.Target
	}
	if err := c.w.WriteRequest(flowID, httpx.FormatRequestHead(req.Method, target, req.Version, req.Headers, req.Body)); err != nil {
		return "", err
	}
	meta := RequestMeta{Method: req.Method, Scheme: scheme, Host: req.Host, Port: port, Path: target}
	if err := c.w.WriteMeta(flowID, meta); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.pending[flowID] = pendingFlow{meta: meta, browserID: browserID, startMS: Now() * 1000}
	c.mu.Unlock()
	return flowID, nil
}

// Response completes the exchange with a response.
func (c *Capture) Response(flowID string, resp *httpx.Response, ws bool) (Record, error) {
	p, ok := c.take(flowID)
	if !ok {
		return Record{}, nil
	}
	dur := Now()*1000 - p.startMS
	in := ResponseInput{FlowID: flowID, Meta: p.meta, StatusCode: resp.StatusCode, Head: httpx.FormatResponseHead(resp.Version, resp.StatusCode, resp.Reason, resp.Headers), Body: resp.Body, HasBody: true, ContentType: resp.ContentType(), DurationMS: &dur, BrowserID: p.browserID, WS: ws}
	return c.w.WriteResponse(in)
}

// Error completes the exchange with a failure and no response.
func (c *Capture) Error(flowID, msg string) (Record, error) {
	p, ok := c.take(flowID)
	if !ok {
		return Record{}, nil
	}
	return c.w.WriteError(flowID, p.meta, p.browserID, msg)
}

// ConnectError records a failed CONNECT tunnel whose upstream connection
// never produced an exchange.
func (c *Capture) ConnectError(req *httpx.Request, browserID *string, msg string) (Record, error) {
	return c.w.WriteError(mustAlloc(c.w, req), RequestMeta{Method: req.Method, Scheme: "https", Host: req.Host, Port: req.Port, Path: req.Target}, browserID, msg)
}

func mustAlloc(w *Writer, req *httpx.Request) string {
	id, err := w.AllocFlowID()
	if err != nil {
		return ""
	}
	_ = w.WriteRequest(id, httpx.FormatRequestHead(req.Method, req.Target, req.Version, req.Headers, req.Body))
	_ = w.WriteMeta(id, RequestMeta{Scheme: "https", Host: req.Host, Port: req.Port})
	return id
}

func (c *Capture) take(flowID string) (pendingFlow, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.pending[flowID]
	delete(c.pending, flowID)
	return p, ok
}

// WSMessage appends a WebSocket message to a Flow's sidecar.
func (c *Capture) WSMessage(flowID, direction, opcode, content string) error {
	return c.w.WriteWSMessage(flowID, direction, opcode, content, Now())
}

// WSClose seals a Flow's sidecar with the terminal close record.
func (c *Capture) WSClose(flowID string, code *int, reason *string, closedByClient bool) error {
	return c.w.WriteWSClose(flowID, code, reason, closedByClient)
}
