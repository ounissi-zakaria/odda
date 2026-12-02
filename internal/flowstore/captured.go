package flowstore

import (
	"sync"
	"sync/atomic"
)

// See ADR-0031, ADR-0041.

// Captured carries a Flow's stored bytes in memory with its Flow event, so
// observers skip re-reading them from disk. A nil field means nothing was
// retained and the file is the only copy.
type Captured struct {
	Request []byte
	Head    []byte
	Body    []byte
}

const (
	maxRetainedRequest = 1 << 20
	maxRetainedFlows   = 4096
)

// requestBuffer remembers stored request bytes per flow until that flow's
// index record is appended; oldest entries are dropped past maxRetainedFlows
// so a request that never gets a record cannot accumulate.
type requestBuffer struct {
	mu    sync.Mutex
	m     map[string][]byte
	order []string
}

func newRequestBuffer() *requestBuffer {
	return &requestBuffer{m: map[string][]byte{}}
}

func (b *requestBuffer) keep(flowID string, request []byte) {
	if len(request) > maxRetainedRequest {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m[flowID] = append([]byte(nil), request...)
	b.order = append(b.order, flowID)
	if len(b.order) > maxRetainedFlows {
		delete(b.m, b.order[0])
		b.order = b.order[1:]
	}
}

func (b *requestBuffer) take(flowID string) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	req := b.m[flowID]
	delete(b.m, flowID)
	return req
}

// Retainer bounds the body bytes one consumer holds from Captured values.
// Keep returns a copy without the body once the budget is spent.
type Retainer struct {
	held atomic.Int64
	Max  int64
}

func (r *Retainer) Keep(cap Captured) Captured {
	if n := len(cap.Body); n > 0 {
		if r.held.Add(int64(n)) > r.Max {
			r.held.Add(-int64(n))
			cap.Body = nil
		}
	}
	return cap
}

func (r *Retainer) Held() int64 { return r.held.Load() }

func (r *Retainer) Release(cap Captured) {
	if cap.Body != nil {
		r.held.Add(-int64(len(cap.Body)))
		cap.Body = nil
	}
}
