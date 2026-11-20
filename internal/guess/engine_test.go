package guess_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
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
	res, err := guess.RunGuess(sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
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
	res, err := guess.RunGuess(sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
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
	res, err := guess.RunGuess(sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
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
	res, err := guess.RunGuess(sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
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
	res, err := guess.RunGuess(sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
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
	res, err := guess.RunGuess(sender, newTarget(t, srv, "GET", "/app", nil, nil), guess.RunOptions{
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
	res, err := guess.RunGuess(sender, target, guess.RunOptions{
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
