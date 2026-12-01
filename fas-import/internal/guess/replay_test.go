package guess_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"odda-fas/internal/flowstore"
	"odda-fas/internal/guess"
)

func TestParseTargetFromH1Flow(t *testing.T) {
	request := []byte("GET /app?id=5 HTTP/1.1\r\nHost: example.com\r\nUser-Agent: probe\r\nContent-Type: text/plain\r\n\r\nbody-here")
	responseHeaders := []byte("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n")
	rec := flowstore.Record{ID: "00001", Scheme: "https", Host: "example.com", Port: 443}

	target := guess.ParseTarget(rec, request, responseHeaders)

	if target.Method != "GET" || target.Path != "/app?id=5" {
		t.Fatalf("method/path = %q %q", target.Method, target.Path)
	}
	if target.Scheme != "https" || target.Host != "example.com" || target.Port != 443 {
		t.Fatalf("record URL parts = %+v", target)
	}
	if target.IsH2 {
		t.Fatal("h1 response headers must not flag IsH2")
	}
	if len(target.Headers) != 2 {
		t.Fatalf("headers = %v (Host must be excluded)", target.Headers)
	}
	if target.Headers[0][0] != "User-Agent" || target.Headers[1][0] != "Content-Type" {
		t.Fatalf("header order lost: %v", target.Headers)
	}
	if string(target.Body) != "body-here" {
		t.Fatalf("body = %q", target.Body)
	}
}

func TestParseTargetFlagsH2FromResponseHeaders(t *testing.T) {
	request := []byte("GET /app HTTP/1.1\r\nHost: h2.example.com\r\n\r\n")
	responseHeaders := []byte("HTTP/2.0 200 OK\r\ncontent-type: text/plain\r\n\r\n")
	rec := flowstore.Record{ID: "00001", Scheme: "https", Host: "h2.example.com", Port: 443}

	if !guess.ParseTarget(rec, request, responseHeaders).IsH2 {
		t.Fatal("HTTP/2.0 status line must flag IsH2")
	}
}

func TestNewTransportSelectsProtocol(t *testing.T) {
	h1 := guess.NewTransport(false, false, "")
	if got := h1.TLSClientConfig.NextProtos; len(got) != 1 || got[0] != "http/1.1" {
		t.Fatalf("h1 NextProtos = %v", got)
	}
	if h1.ForceAttemptHTTP2 {
		t.Fatal("h1 transport must not force h2")
	}

	h2 := guess.NewTransport(true, false, "")
	if got := h2.TLSClientConfig.NextProtos; len(got) != 1 || got[0] != "h2" {
		t.Fatalf("h2 NextProtos = %v", got)
	}
	if !h2.ForceAttemptHTTP2 {
		t.Fatal("h2 transport must force h2 with a custom TLS config")
	}
}

func TestNewTransportInsecureAndProxy(t *testing.T) {
	plain := guess.NewTransport(false, false, "")
	if plain.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("verify must be the default")
	}
	if plain.Proxy != nil {
		t.Fatal("no proxy by default")
	}

	insecure := guess.NewTransport(false, true, "")
	if !insecure.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("insecure opt-in not honored")
	}

	proxied := guess.NewTransport(false, false, "http://127.0.0.1:9")
	req, _ := http.NewRequest("GET", "http://target.example.com/x", nil)
	proxyURL, err := proxied.Proxy(req)
	if err != nil {
		t.Fatal(err)
	}
	if proxyURL == nil || proxyURL.String() != "http://127.0.0.1:9" {
		t.Fatalf("proxy routing wrong: %v", proxyURL)
	}
}

func TestSendAddsCacheBusterAndInjection(t *testing.T) {
	var mu sync.Mutex
	seenPath, seenBuster, seenDebug := "", "", ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seenPath = r.URL.Path
		for key := range r.URL.Query() {
			if strings.HasPrefix(key, "fas_") {
				seenBuster = key
			}
		}
		seenDebug = r.URL.Query().Get("debug")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok-marker"))
	}))
	defer srv.Close()

	host, port := splitHostPort(t, srv.URL)
	target := guess.Target{
		Scheme: "http", Host: host, Port: port,
		Method: "GET", Path: "/app?id=5",
		Headers: [][2]string{{"User-Agent", "probe"}},
		IsH2:    false,
	}

	sender, err := guess.NewSender(guess.SenderOptions{IsH2: false, Insecure: false})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := sender.Send(context.Background(), target, func(req *http.Request) {
		q := req.URL.Query()
		q.Set("debug", "zwrtxqva")
		req.URL.RawQuery = q.Encode()
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 200 {
		t.Fatalf("status = %d", resp.Status)
	}
	if string(resp.Body) != "ok-marker" {
		t.Fatalf("body = %q", resp.Body)
	}
	if seenPath != "/app" {
		t.Fatalf("path = %q", seenPath)
	}
	if seenBuster == "" {
		t.Fatal("cache-buster param missing from sent request")
	}
	if seenDebug != "zwrtxqva" {
		t.Fatalf("injected param not sent: debug=%q", seenDebug)
	}
}

func TestSendErrorWhenTargetUnreachable(t *testing.T) {
	sender, err := guess.NewSender(guess.SenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	target := guess.Target{Scheme: "http", Host: "127.0.0.1", Port: 1, Method: "GET", Path: "/"}
	if _, err := sender.Send(context.Background(), target, nil); err == nil {
		t.Fatal("expected send error on unreachable target")
	}
}

func splitHostPort(t *testing.T, raw string) (string, int) {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port := 80
	if p := u.Port(); p != "" {
		port, err = strconv.Atoi(p)
		if err != nil {
			t.Fatal(err)
		}
	}
	return u.Hostname(), port
}
