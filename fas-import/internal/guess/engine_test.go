package guess_test

import (
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"odda-fas/internal/guess"
)

var fillers = []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet"}

func newTarget(t *testing.T, srv *httptest.Server, method, path string, headers [][2]string, body []byte) guess.Target {
	t.Helper()
	host, port := splitHostPort(t, srv.URL)
	return guess.Target{
		Scheme:  "http",
		Host:    host,
		Port:    port,
		Method:  method,
		Path:    path,
		Headers: headers,
		Body:    body,
	}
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

	cands := append([]string{}, fillers[:5]...)
	cands = append(cands, "debug")
	cands = append(cands, fillers[5:]...)

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: cands,
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
	d := res.Discovered[0]
	if !strings.Contains(d.Evidence.RequestLine, "debug") || !strings.HasPrefix(d.Evidence.RequestLine, "GET /app") {
		t.Fatalf("evidence request line = %q", d.Evidence.RequestLine)
	}
	if d.Evidence.BodyExcerpt != "SPECIAL" {
		t.Fatalf("evidence body excerpt = %q", d.Evidence.BodyExcerpt)
	}
	if res.RequestsSent < 5 || res.RequestsSent > 60 {
		t.Fatalf("requests_sent = %d", res.RequestsSent)
	}
}
func TestGuessNoReactionNoDiscovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: fillers,
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 0 {
		t.Fatalf("discovered = %+v", res.Discovered)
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

	cands := append([]string{}, fillers[:5]...)
	cands = append(cands, "debug")
	cands = append(cands, fillers[5:]...)

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: cands,
		BucketSize: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rejected.Load() == 0 {
		t.Fatal("expected at least one rejected oversized bucket")
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", res.Discovered)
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

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereCookies,
		Candidates: append([]string{"tracker"}, fillers...),
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "tracker" {
		t.Fatalf("discovered = %+v", res.Discovered)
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

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereHeaders,
		Candidates: append([]string{"X-Debug"}, fillers...),
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "X-Debug" {
		t.Fatalf("discovered = %+v", res.Discovered)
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

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereHeaders,
		Candidates: append([]string{"X-Scheme-Override"}, fillers...),
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "X-Scheme-Override" {
		t.Fatalf("discovered = %+v", res.Discovered)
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

	target := newTarget(t, srv, "POST", "/submit", [][2]string{{"Content-Type", "application/x-www-form-urlencoded"}}, []byte("a=1"))
	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, target, guess.RunOptions{
		Where:      guess.WhereBody,
		Candidates: append([]string{"bodykey"}, fillers...),
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "bodykey" {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
}

func TestGuessDoesNotReportEchoedQueryParams(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("CANON " + r.URL.RawQuery))
	}))
	defer srv.Close()

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: append([]string{"utm_content"}, fillers...),
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 0 {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
	if res.RequestsSent > 60 {
		t.Fatalf("requests_sent = %d", res.RequestsSent)
	}
}

func TestGuessDoesNotReportNamesOccurringInNaturalText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("CANON " + r.URL.RawQuery +
			" Every page and post lists the time and year of publication in plain text."))
	}))
	defer srv.Close()

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: []string{"page", "post", "time", "year", "text", "list", "debug"},
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 0 {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
	if res.RequestsSent > 20 {
		t.Fatalf("requests_sent = %d", res.RequestsSent)
	}
}

func TestGuessDoesNotReportNamesInsideBusterEcho(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("CANON " + r.URL.RawQuery))
	}))
	defer srv.Close()

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: []string{"c", "s", "f", "a", "e", "utm_content"},
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 0 {
		t.Fatalf("discovered = %+v", res.Discovered)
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

	cands := append([]string{}, fillers[:5]...)
	cands = append(cands, "debug")
	cands = append(cands, fillers[5:]...)

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: cands,
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", res.Discovered)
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

	cands := make([]string, 300)
	for i := range cands {
		cands[i] = "cand" + strconv.Itoa(i)
	}

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(ctx, sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: cands,
		BucketSize: 64,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Cancelled {
		t.Fatal("expected cancelled result")
	}
	if res.RequestsSent > 6 {
		t.Fatalf("requests_sent = %d", res.RequestsSent)
	}
	if len(res.Discovered) != 0 {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "cancelled") {
		t.Fatalf("notes = %v", res.Notes)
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

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: fillers,
		BucketSize: 8,
		Progress:   progress,
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != res.RequestsSent || len(seen) == 0 || seen[len(seen)-1] != res.RequestsSent {
		t.Fatalf("progress = %v, requests_sent = %d", seen, res.RequestsSent)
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

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	target := newTarget(t, srv, "GET", "/app", [][2]string{{"accept-encoding", "gzip, deflate, br, zstd"}}, nil)
	res, err := guess.RunGuess(context.Background(), sender, target, guess.RunOptions{
		Where:      guess.WhereURL,
		Candidates: append([]string{"utm_content"}, fillers...),
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 0 {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
	if res.RequestsSent > 60 {
		t.Fatalf("requests_sent = %d", res.RequestsSent)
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

	cands := append([]string{}, fillers[:5]...)
	cands = append(cands, "boom")
	cands = append(cands, fillers[5:]...)

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "POST", "/api", nil, nil), guess.RunOptions{
		Where:      guess.WhereHeaders,
		Candidates: cands,
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "boom" || res.Discovered[0].Status != 500 {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
	if res.Discovered[0].Evidence.BodyExcerpt != "BOOM-ERROR" {
		t.Fatalf("evidence body excerpt = %q", res.Discovered[0].Evidence.BodyExcerpt)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "baseline replays differ") {
		t.Fatalf("notes = %v", res.Notes)
	}
	if res.RequestsSent < 8 || res.RequestsSent > 30 {
		t.Fatalf("requests_sent = %d", res.RequestsSent)
	}
}

func TestGuessNondeterministicBodyWithoutStatusChangersDiscoversNothing(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("REQ-" + strconv.FormatInt(n.Add(1), 10)))
	}))
	defer srv.Close()

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereHeaders,
		Candidates: fillers,
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 0 {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "baseline replays differ") {
		t.Fatalf("notes = %v", res.Notes)
	}
	if res.RequestsSent > 12 {
		t.Fatalf("requests_sent = %d", res.RequestsSent)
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

	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := guess.RunGuess(context.Background(), sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
		Where:      guess.WhereHeaders,
		Candidates: fillers[:3],
		BucketSize: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "status codes 200 and 500") {
		t.Fatalf("notes = %v", res.Notes)
	}
}
