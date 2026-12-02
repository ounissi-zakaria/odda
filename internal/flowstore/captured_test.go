package flowstore

import (
	"bytes"
	"testing"
)

func TestObserverGetsCapturedBytes(t *testing.T) {
	w := newWriter(t)
	type seen struct {
		id  string
		cap Captured
	}
	var got []seen
	w.SetObserver(func(r Record, c *Captured) { got = append(got, seen{r.ID, *c}) })
	meta := RequestMeta{Method: "GET", Scheme: "http", Host: "h", Port: 80, Path: "/a"}
	head := []byte("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n")
	id, _ := w.AllocFlowID()
	req := []byte("GET /a HTTP/1.1\r\nHost: h\r\n\r\n")
	original := append([]byte(nil), req...)
	if err := w.WriteRequest(id, req); err != nil {
		t.Fatal(err)
	}
	req[0] = 'X'
	req = original
	if _, err := w.WriteResponse(ResponseInput{FlowID: id, Meta: meta, StatusCode: 200, Head: head, Body: []byte("hello"), HasBody: true, ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	id2, _ := w.AllocFlowID()
	req2 := []byte("GET /b HTTP/1.1\r\nHost: h\r\n\r\n")
	if err := w.WriteRequest(id2, req2); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteError(id2, meta, nil, "boom"); err != nil {
		t.Fatal(err)
	}
	id3, _ := w.AllocFlowID()
	if err := w.WriteRequest(id3, make([]byte, maxRetainedRequest+1)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteError(id3, meta, nil, "big"); err != nil {
		t.Fatal(err)
	}
	want := []seen{
		{"00001", Captured{Request: req, Head: head, Body: []byte("hello")}},
		{"00002", Captured{Request: req2}},
		{"00003", Captured{}},
	}
	if len(got) != len(want) {
		t.Fatalf("observed %d records, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].id != want[i].id || !bytes.Equal(got[i].cap.Request, want[i].cap.Request) || !bytes.Equal(got[i].cap.Head, want[i].cap.Head) || !bytes.Equal(got[i].cap.Body, want[i].cap.Body) {
			t.Errorf("record %s: captured %+v, want %+v", got[i].id, got[i].cap, want[i].cap)
		}
	}
}

func TestRequestBufferForgetsEntriesPastItsBound(t *testing.T) {
	b := newRequestBuffer()
	first := "00001"
	for i := 0; i <= maxRetainedFlows; i++ {
		b.keep(first, []byte("first"))
		first = "later"
	}
	if b.take("00001") != nil {
		t.Fatal("a request older than the bound must be forgotten")
	}
	if got := b.take("later"); got == nil {
		t.Fatal("the newest request must be retained")
	}
}

func TestRetainerDropsBodiesPastItsBudget(t *testing.T) {
	r := Retainer{Max: 10}
	a := r.Keep(Captured{Body: make([]byte, 6)})
	b := r.Keep(Captured{Body: make([]byte, 6)})
	r.Release(a)
	c := r.Keep(Captured{Body: make([]byte, 6)})
	if a.Body == nil || b.Body != nil || c.Body == nil {
		t.Fatalf("kept %d, dropped %d, kept %d — want kept, dropped, kept", len(a.Body), len(b.Body), len(c.Body))
	}
	if r.Held() != 6 {
		t.Fatalf("held %d bytes after one release, want 6", r.Held())
	}
}
