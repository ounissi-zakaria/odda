package fas

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/httpx"
	"github.com/ounissi-zakaria/odda/internal/request"
)

var fillers = []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet"}

func names(ss ...string) []candidate {
	out := make([]candidate, len(ss))
	for i, s := range ss {
		out[i] = candidate{name: s}
	}
	return out
}

func newTestReplayer(t *testing.T, opts request.ReplayOptions) *request.ReplayClient {
	t.Helper()
	c := request.NewReplayClient(opts)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func serverTarget(t *testing.T, srv *httptest.Server) request.Target {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, port := httpx.SplitHostPort(u.Host, 80)
	return request.Target{Scheme: u.Scheme, Host: host, Port: port}
}

func replayReq(t *testing.T, method, target string, headers [][2]string, body []byte) *replayRequest {
	t.Helper()
	var hs httpx.Headers
	for _, h := range headers {
		hs = append(hs, httpx.Header{Name: h[0], Value: h[1]})
	}
	req, err := parseReplayRequest(httpx.FormatRequestHead(method, target, "HTTP/1.1", hs, body))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func runEngine(t *testing.T, srv *httptest.Server, req *replayRequest, opts RunOptions) runOutcome {
	t.Helper()
	res, err := runGuess(context.Background(), newTestReplayer(t, request.ReplayOptions{}), serverTarget(t, srv), req, opts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestGuessDiscoversOnlyReactingQueryParam(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("debug") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := names(fillers[:5]...)
	cands = append(cands, candidate{name: "debug"})
	cands = append(cands, names(fillers[5:]...)...)

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	d := res.discovered[0]
	if !strings.Contains(d.Evidence.RequestLine, "debug") || !strings.HasPrefix(d.Evidence.RequestLine, "GET /app") {
		t.Fatalf("evidence request line = %q", d.Evidence.RequestLine)
	}
	if d.Evidence.BodyExcerpt != "SPECIAL" || d.Where != "url" || d.Status != 200 {
		t.Fatalf("discovery = %+v", d)
	}
	if res.sent < 5 || res.sent > 60 {
		t.Fatalf("requests_sent = %d", res.sent)
	}
}

func TestGuessNoReactionNoDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: names(fillers...), BucketSize: 8})
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessShrinksBucketOnTooManyParams(t *testing.T) {
	var rejected atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Query()) > 5 {
			rejected.Add(1)
			w.WriteHeader(http.StatusRequestURITooLong)
			return
		}
		if r.URL.Query().Get("debug") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := names(fillers[:5]...)
	cands = append(cands, candidate{name: "debug"})
	cands = append(cands, names(fillers[5:]...)...)

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 16})
	if rejected.Load() == 0 {
		t.Fatal("expected at least one rejected oversized bucket")
	}
	if len(res.discovered) != 1 || res.discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessDiscoversCookieName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), "tracker=") {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := append(names("tracker"), names(fillers...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereCookies, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "tracker" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessDiscoversHeaderName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Debug") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := append(names("X-Debug"), names(fillers...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereHeaders, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "X-Debug" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessDiscoversHeaderTriggeringSelfRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Scheme-Override") != "" {
			http.Redirect(w, r, r.URL.String(), http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := append(names("X-Scheme-Override"), names(fillers...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereHeaders, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "X-Scheme-Override" || res.discovered[0].Status != 302 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessDiscoversBodyParam(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("bodykey") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	req := replayReq(t, "POST", "/submit", [][2]string{{"Content-Type", "application/x-www-form-urlencoded"}}, []byte("a=1"))
	res := runEngine(t, srv, req, RunOptions{Where: WhereBody, Candidates: append(names("bodykey"), names(fillers...)...), BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "bodykey" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessDoesNotReportEchoedQueryParams(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("CANON " + r.URL.RawQuery))
	}))
	defer srv.Close()

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: append(names("utm_content"), names(fillers...)...), BucketSize: 8})
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if res.sent > 60 {
		t.Fatalf("requests_sent = %d", res.sent)
	}
}

func TestGuessDoesNotReportNamesOccurringInNaturalText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("CANON " + r.URL.RawQuery +
			" Every page and post lists the time and year of publication in plain text."))
	}))
	defer srv.Close()

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: names("page", "post", "time", "year", "text", "list", "debug"), BucketSize: 8})
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if res.sent > 20 {
		t.Fatalf("requests_sent = %d", res.sent)
	}
}

func TestGuessDoesNotReportNamesInsideBusterEcho(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("CANON " + r.URL.RawQuery))
	}))
	defer srv.Close()

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: names("c", "s", "f", "a", "e", "utm_content"), BucketSize: 8})
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessEchoPageStillDiscoversProcessedParam(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := "CANON " + r.URL.RawQuery
		if r.URL.Query().Get("debug") != "" {
			body += " PROCESSED"
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	cands := names(fillers[:5]...)
	cands = append(cands, candidate{name: "debug"})
	cands = append(cands, names(fillers[5:]...)...)

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessSuppressedReflectionIsNoted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("CANON " + r.URL.RawQuery))
	}))
	defer srv.Close()

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: names("utm_content"), BucketSize: 8})
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if len(res.notes) != 1 || !strings.Contains(res.notes[0], "matched same-shape junk controls") {
		t.Fatalf("notes = %v", res.notes)
	}
}

func TestGuessCancellationStopsSending(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 4 {
			cancel()
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := make([]candidate, 300)
	for i := range cands {
		cands[i] = candidate{name: "cand" + strconv.Itoa(i)}
	}

	res, err := runGuess(ctx, newTestReplayer(t, request.ReplayOptions{}), serverTarget(t, srv), replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if !res.cancelled {
		t.Fatal("expected cancelled result")
	}
	if res.sent > 6 {
		t.Fatalf("requests_sent = %d", res.sent)
	}
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if len(res.notes) == 0 || !strings.Contains(res.notes[len(res.notes)-1], "cancelled") {
		t.Fatalf("notes = %v", res.notes)
	}
}

func TestGuessReportsProgressPerSend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	var mu sync.Mutex
	var seen []int
	progress := func(sent int) {
		mu.Lock()
		seen = append(seen, sent)
		mu.Unlock()
	}

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: names(fillers...), BucketSize: 8, Progress: progress})
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != res.sent || len(seen) == 0 || seen[len(seen)-1] != res.sent {
		t.Fatalf("progress = %v, requests_sent = %d", seen, res.sent)
	}
}

func TestGuessEchoSuppressedThroughGzipResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			_, _ = w.Write([]byte("CANON " + r.URL.RawQuery))
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = zw.Write([]byte("CANON " + r.URL.RawQuery))
		zw.Close()
	}))
	defer srv.Close()

	req := replayReq(t, "GET", "/app", [][2]string{{"accept-encoding", "gzip, deflate, br, zstd"}}, nil)
	res := runEngine(t, srv, req, RunOptions{Where: WhereURL, Candidates: append(names("utm_content"), names(fillers...)...), BucketSize: 8})
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if res.sent > 60 {
		t.Fatalf("requests_sent = %d", res.sent)
	}
}

func TestGuessDecodesCompressedBodiesBeforeComparing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		if r.URL.Query().Get("debug") != "" {
			_, _ = zw.Write([]byte("SPECIAL"))
		} else {
			_, _ = zw.Write([]byte("PLAIN"))
		}
		zw.Close()
	}))
	defer srv.Close()

	cands := append(names("debug"), names(fillers...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "debug" || res.discovered[0].Evidence.BodyExcerpt != "SPECIAL" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessNondeterministicBodyReportsOnlyStatusChangers(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("boom") != "" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("BOOM-ERROR"))
			return
		}
		_, _ = w.Write([]byte("REQ-" + strconv.FormatInt(n.Add(1), 10)))
	}))
	defer srv.Close()

	cands := names(fillers[:5]...)
	cands = append(cands, candidate{name: "boom"})
	cands = append(cands, names(fillers[5:]...)...)

	res := runEngine(t, srv, replayReq(t, "POST", "/api", nil, nil), RunOptions{Where: WhereHeaders, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "boom" || res.discovered[0].Status != 500 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if res.discovered[0].Evidence.BodyExcerpt != "BOOM-ERROR" {
		t.Fatalf("evidence body excerpt = %q", res.discovered[0].Evidence.BodyExcerpt)
	}
	if len(res.notes) == 0 || !strings.Contains(res.notes[0], "baseline replays differ") {
		t.Fatalf("notes = %v", res.notes)
	}
	if res.sent < 8 || res.sent > 30 {
		t.Fatalf("requests_sent = %d", res.sent)
	}
}

func TestGuessNondeterministicBodyWithoutStatusChangersDiscoversNothing(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("REQ-" + strconv.FormatInt(n.Add(1), 10)))
	}))
	defer srv.Close()

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereHeaders, Candidates: names(fillers...), BucketSize: 8})
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if len(res.notes) == 0 || !strings.Contains(res.notes[0], "baseline replays differ") {
		t.Fatalf("notes = %v", res.notes)
	}
	if res.sent > 12 {
		t.Fatalf("requests_sent = %d", res.sent)
	}
}

func TestGuessFlappingBaselineStatusesAreNoted(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1)%2 == 0 {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereHeaders, Candidates: names(fillers[:3]...), BucketSize: 8})
	if len(res.notes) == 0 || !strings.Contains(res.notes[0], "status codes 200 and 500") {
		t.Fatalf("notes = %v", res.notes)
	}
}

func TestGuessValueCandidatesInjectTheirValueAndControlsMirrorIt(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Query().Get("debug") == "true" || r.URL.Query().Get("limit") == "0" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := []candidate{{name: "debug", value: "true"}, {name: "limit", value: "0"}, {name: "plain"}}
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 2 || res.discovered[0].Name != "debug" || res.discovered[1].Name != "limit" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	mu.Lock()
	defer mu.Unlock()
	var sawTrue, sawFalse, sawCanaryValue bool
	for _, q := range queries {
		values, _ := url.ParseQuery(q)
		for name, vs := range values {
			if name == "debug" && vs[0] == "true" {
				sawTrue = true
			}
			if name != "debug" && name != "plain" && name != "limit" && !strings.HasPrefix(name, "fas_") && vs[0] == "true" {
				sawFalse = true
			}
			if vs[0] != "true" && vs[0] != "0" && vs[0] != "5" && !strings.HasPrefix(name, "fas_") {
				sawCanaryValue = true
			}
		}
	}
	if !sawTrue || !sawFalse || !sawCanaryValue {
		t.Fatalf("probe/control values wrong: true=%v mirrored=%v canary=%v queries=%v", sawTrue, sawFalse, sawCanaryValue, queries)
	}
}

func TestReplayRequestBuildCarriesBusterHostAndFraming(t *testing.T) {
	target := request.Target{Scheme: "http", Host: "example.com", Port: 8080}
	req := replayReq(t, "GET", "/app?id=5", [][2]string{{"User-Agent", "probe"}, {"Accept-Encoding", "gzip"}, {"Content-Length", "3"}}, nil)
	raw, line := req.build(target, WhereURL, names("debug"), "fas_01234567", "def", "zwrtxqva")
	text := string(raw)
	for _, want := range []string{"GET /app?id=5&fas_01234567=def&debug=zwrtxqva HTTP/1.1\r\n", "Host: example.com:8080\r\n", "User-Agent: probe\r\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("raw request missing %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"Accept-Encoding", "Content-Length"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("raw request must not carry %q:\n%s", unwanted, text)
		}
	}
	if line != "GET /app?id=5&fas_01234567=def&debug=zwrtxqva" {
		t.Fatalf("line = %q", line)
	}
	if !strings.HasSuffix(text, "\r\n\r\n") {
		t.Fatalf("GET without body must end at the blank line: %q", text)
	}

	post := replayReq(t, "POST", "/submit", [][2]string{{"Content-Type", "application/x-www-form-urlencoded"}, {"X-Debug", "old"}}, []byte("a=1"))
	raw, _ = post.build(request.Target{Scheme: "https", Host: "h.example.com", Port: 443}, WhereBody, names("bodykey"), "fas_abc", "def", "zwrtxqva")
	text = string(raw)
	if !strings.Contains(text, "Content-Length: 20\r\n") || !strings.HasSuffix(text, "\r\n\r\na=1&bodykey=zwrtxqva") || !strings.Contains(text, "Host: h.example.com\r\n") {
		t.Fatalf("POST raw request = %q", text)
	}
	raw, _ = post.build(target, WhereHeaders, names("x-debug"), "fas_abc", "def", "zwrtxqva")
	text = string(raw)
	if !strings.Contains(text, "X-Debug: zwrtxqva\r\n") || strings.Contains(text, "X-Debug: old") || !strings.Contains(text, "Host: example.com:8080\r\n") {
		t.Fatalf("header injection must replace the existing header in place: %q", text)
	}
	if strings.Count(text, "Content-Length:") != 1 || strings.Contains(text, "bodykey") {
		t.Fatalf("header probes must not touch the body or its framing: %q", text)
	}
}

func TestReplayRequestFlippedGetMovesFormBodyIntoQuery(t *testing.T) {
	req := replayReq(t, "POST", "/items?limit=5", [][2]string{{"Content-Type", "application/x-www-form-urlencoded"}}, []byte("q=x&sort=asc"))
	raw, line := req.flippedGet().build(request.Target{Scheme: "http", Host: "h", Port: 80}, WhereURL, nil, "fas_abc", "def", "")
	if line != "GET /items?limit=5&q=x&sort=asc&fas_abc=def" {
		t.Fatalf("line = %q", line)
	}
	text := string(raw)
	if strings.Contains(text, "Content-Type") || strings.Contains(text, "Content-Length") || strings.Contains(text, "q=x&sort=asc\r\n\r\n") {
		t.Fatalf("flipped request = %q", text)
	}
	json := replayReq(t, "POST", "/api", [][2]string{{"Content-Type", "application/json"}}, []byte(`{"a":1}`))
	raw, _ = json.flippedGet().build(request.Target{Scheme: "http", Host: "h", Port: 80}, WhereURL, nil, "fas_abc", "def", "")
	if string(raw) != "GET /api?fas_abc=def HTTP/1.1\r\nHost: h\r\n\r\n" {
		t.Fatalf("flipped JSON request = %q", raw)
	}
}

func TestParseReplayRequestFromH1Flow(t *testing.T) {
	request := []byte("GET /app?id=5 HTTP/1.1\r\nHost: example.com\r\nUser-Agent: probe\r\nContent-Type: text/plain\r\n\r\nbody-here")
	req, err := parseReplayRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	if req.method != "GET" || req.target != "/app?id=5" {
		t.Fatalf("method/target = %q %q", req.method, req.target)
	}
	if len(req.headers) != 3 || req.headers[0].Name != "Host" || req.headers[1].Name != "User-Agent" || req.headers[2].Name != "Content-Type" {
		t.Fatalf("headers = %v", req.headers)
	}
	if string(req.body) != "body-here" {
		t.Fatalf("body = %q", req.body)
	}
	if _, err := parseReplayRequest([]byte("garbage\r\n\r\n")); err == nil {
		t.Fatal("expected error for malformed request line")
	}
}

func TestIsH2FromResponseHead(t *testing.T) {
	if isH2([]byte("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n")) {
		t.Fatal("h1 response head must not flag h2")
	}
	if !isH2([]byte("HTTP/2.0 200 OK\r\ncontent-type: text/plain\r\n\r\n")) || !isH2([]byte("HTTP/2 200\r\n\r\n")) {
		t.Fatal("HTTP/2 status line must flag h2")
	}
	if isH2(nil) {
		t.Fatal("empty head must not flag h2")
	}
}

func TestRunGuessReachesTargetThroughTestReplayerWithCaptureShape(t *testing.T) {
	var body bytes.Buffer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body.Reset()
		_, _ = body.ReadFrom(r.Body)
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()
	req := replayReq(t, "POST", "/echo", [][2]string{{"Content-Type", "application/x-www-form-urlencoded"}}, []byte("a=1"))
	runEngine(t, srv, req, RunOptions{Where: WhereURL, Candidates: names("x"), BucketSize: 8})
	if body.String() != "a=1" {
		t.Fatalf("server body = %q", body.String())
	}
}

func TestGuessIgnores501NotImplemented(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Unsupported") != "" {
			w.WriteHeader(http.StatusNotImplemented)
			_, _ = w.Write([]byte("not implemented"))
			return
		}
		if r.Header.Get("X-Real") != "" {
			_, _ = w.Write([]byte("REAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := append(names("X-Unsupported", "X-Real"), names(fillers...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereHeaders, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "X-Real" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
}

func TestGuessSuppressesRepeatedIdentical403WAFBlocks(t *testing.T) {
	blocked := map[string]bool{"conv": true, "contest": true, "contentTitle": true, "convertmode": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.URL.Query() {
			if blocked[name] {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("WAF BLOCKED: " + name))
				return
			}
		}
		if r.URL.Query().Get("debug") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := append(names("conv", "contest", "contentTitle", "convertmode", "debug"), names(fillers...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if len(res.notes) != 1 || !strings.Contains(res.notes[0], "suppressed 4 candidates returning identical 403 rejection") {
		t.Fatalf("notes = %v", res.notes)
	}
}

func TestGuessKeepsSingleGenuine403Discovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("admin") != "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("admin access required"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := append(names("admin"), names(fillers...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "admin" || res.discovered[0].Status != 403 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if len(res.notes) != 0 {
		t.Fatalf("notes = %v", res.notes)
	}
}

func TestGuessSuppressesRepeated429OnNondeterministicTarget(t *testing.T) {
	var n atomic.Int64
	blocked := map[string]bool{"rate1": true, "rate2": true, "rate3": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seq := strconv.FormatInt(n.Add(1), 10)
		for name := range r.URL.Query() {
			if blocked[name] {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("RATE LIMIT " + seq))
				return
			}
		}
		_, _ = w.Write([]byte("REQ-" + seq))
	}))
	defer srv.Close()

	cands := append(names("rate1", "rate2", "rate3"), names(fillers[:4]...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 0 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	found := false
	for _, note := range res.notes {
		if strings.Contains(note, "suppressed 3 candidates returning 429 rejection") {
			found = true
		}
	}
	if !found {
		t.Fatalf("notes = %v", res.notes)
	}
}

func TestGuessSuppressesCaseTriggered403ViaDiverseJunkControl(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.URL.Query() {
			if name != "" && name[0] >= 'A' && name[0] <= 'Z' {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("capitalized param rejected"))
				return
			}
		}
		if r.URL.Query().Get("admin") != "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("admin only"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	cands := append(names("Connection", "Content", "admin"), names(fillers[:4]...)...)
	res := runEngine(t, srv, replayReq(t, "GET", "/app", nil, nil), RunOptions{Where: WhereURL, Candidates: cands, BucketSize: 8})
	if len(res.discovered) != 1 || res.discovered[0].Name != "admin" || res.discovered[0].Status != 403 {
		t.Fatalf("discovered = %+v", res.discovered)
	}
	if len(res.notes) != 1 || !strings.Contains(res.notes[0], "suppressed 2 rejection responses matching diverse junk controls") {
		t.Fatalf("notes = %v", res.notes)
	}
}
