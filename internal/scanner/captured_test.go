package scanner

import (
	"errors"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
)

func ci(v int) *int       { return &v }
func cs(v string) *string { return &v }
func errTextText(err error) string {
	if err == nil {
		return ""
	}
	var nse *NotStoredError
	if errors.As(err, &nse) {
		return "not stored"
	}
	return err.Error()
}

func capturedFlow(id string, body []byte) (flowstore.Record, flowstore.Captured) {
	rec := flowstore.Record{ID: id, Method: "POST", Scheme: "http", Host: "h", Port: 80, Path: "/p?x=1", StatusCode: ci(200), BodyFile: cs("flows/" + id + "/response_body.txt"), BodySHA256: cs("d" + id)}
	return rec, flowstore.Captured{
		Request: []byte("POST /p?x=1 HTTP/1.1\r\nHost: h\r\nCookie: a=b\r\nContent-Type: application/json\r\n\r\n"),
		Head:    []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nX-Cache: HIT\r\n\r\n"),
		Body:    body,
	}
}

func TestFlowViewServesCapturedBytesWithoutFiles(t *testing.T) {
	rec, cap := capturedFlow("00001", []byte(`{"k":1}`))
	view := NewFlowView(t.TempDir(), rec)
	view.cap = cap
	if req, err := view.Request(); err != nil || req != string(cap.Request) {
		t.Fatalf("request %q err=%v", req, err)
	}
	if m, _ := view.RequestMethod(); m != "POST" {
		t.Fatalf("method %q", m)
	}
	if q, _ := view.RequestQuery(); len(q) != 1 || q[0] != (Pair{"x", "1"}) {
		t.Fatalf("query %v", q)
	}
	if h, _ := view.RequestHeaders(); len(h) != 3 || h[1] != (Pair{"Cookie", "a=b"}) {
		t.Fatalf("request headers %v", h)
	}
	if h, err := view.ResponseHeaders(); err != nil || h != string(cap.Head) {
		t.Fatalf("response headers %q err=%v", h, err)
	}
	if ct, err := view.ContentType(); err != nil || ct != "application/json" {
		t.Fatalf("content type %q err=%v", ct, err)
	}
	if b, err := view.BodyBytes(); err != nil || string(b) != `{"k":1}` {
		t.Fatalf("body bytes %q err=%v", b, err)
	}
	if b, err := view.Body(); err != nil || b != `{"k":1}` {
		t.Fatalf("body %q err=%v", b, err)
	}
	bare := NewFlowView(t.TempDir(), rec)
	if _, err := bare.Request(); !isNotStored(err) {
		t.Fatalf("without captured bytes the missing request must read as not stored, got %v", err)
	}
	if ct, _ := bare.ContentType(); ct != "" {
		t.Fatalf("content type without stored headers = %q", ct)
	}
	if _, err := bare.Body(); !isNotStored(err) {
		t.Fatalf("without captured bytes the missing body must read as not stored, got %v", err)
	}
}

func isNotStored(err error) bool {
	var nse *NotStoredError
	return errors.As(err, &nse)
}

func TestScannerScansCapturedFlowsWithoutFilesAndDropsBodiesPastItsBudget(t *testing.T) {
	s := New(t.TempDir())
	s.retain.Max = 8
	rule := &Rule{ID: "captured", Severity: Low, Title: "captured", Scan: func(view *FlowView, _ [][]Span) ([]Finding, error) {
		req, _ := view.Request()
		head, _ := view.ResponseHeaders()
		ct, _ := view.ContentType()
		body, bodyErr := view.Body()
		return []Finding{{RuleID: "captured", Evidence: []Evidence{
			{Where: "request", Detail: req[:len("POST /p?x=1")]},
			{Where: "response_headers", Detail: head[:len("HTTP/1.1 200 OK")]},
			{Where: "content_type", Detail: ct},
			{Where: "body", Detail: body},
			{Where: "body_err", Detail: errTextText(bodyErr)},
		}}}, nil
	}}
	if err := s.Register(rule); err != nil {
		t.Fatal(err)
	}
	small, capSmall := capturedFlow("00001", []byte(`{"k":1}`))
	large, capLarge := capturedFlow("00002", []byte(`{"key":"larger than the budget"}`))
	got := runUntil(t, s, func() {
		s.ObserveCaptured(small, &capSmall)
		s.ObserveCaptured(large, &capLarge)
	})
	if len(got) != 2 {
		t.Fatalf("findings %v", got)
	}
	details := func(f map[string]any) map[string]string {
		out := map[string]string{}
		for _, item := range f["evidence"].([]any) {
			ev := item.(map[string]any)
			out[ev["where"].(string)] = ev["detail"].(string)
		}
		return out
	}
	if d := details(got[0]); d["request"] != "POST /p?x=1" || d["response_headers"] != "HTTP/1.1 200 OK" || d["content_type"] != "application/json" || d["body"] != `{"k":1}` || d["body_err"] != "" {
		t.Fatalf("small flow scanned from captured bytes: %v", d)
	}
	if d := details(got[1]); d["request"] != "POST /p?x=1" || d["body"] != "" || d["body_err"] != "not stored" {
		t.Fatalf("large body must fall back to the (missing) file: %v", d)
	}
	if s.retain.Held() != 0 {
		t.Fatalf("retained bytes after the drain: %d", s.retain.Held())
	}
}
