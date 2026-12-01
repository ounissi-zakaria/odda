package fas_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/ounissi-zakaria/odda/internal/fas"
	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/request"
)

func TestPublicSurfaceWiresTheIntegratorContract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-trace") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	t.Cleanup(srv.Close)
	dataDir := t.TempDir()
	host, port := srvHostPort(t, srv)

	f, err := fas.New(dataDir, func(o request.ReplayOptions) *request.ReplayClient { return request.NewReplayClient(o) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	fas.SetJSLinks(nil)

	writeFlow(t, dataDir, host, port)
	res, err := f.Guess(context.Background(), fas.GuessInput{FlowID: "00042", Where: "headers", Wordlists: []string{writeWordlist(t, "x-trace")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"run_id", "requests_sent", "discovered", "notes", "cancelled"} {
		if _, ok := res[key]; !ok {
			t.Fatalf("result missing %q: %v", key, res)
		}
	}
	discovered, _ := res["discovered"].([]map[string]any)
	if len(discovered) != 1 || discovered[0]["name"] != "x-trace" || discovered[0]["where"] != "headers" {
		t.Fatalf("discovered = %v", res["discovered"])
	}
	if res["cancelled"] != false || res["notes"] != nil {
		t.Fatalf("result = %v", res)
	}
	if _, err := f.Guess(context.Background(), fas.GuessInput{FlowID: "00042", Where: "nope"}); err == nil {
		t.Fatal("invalid where must error")
	}
}

func writeFlow(t *testing.T, dataDir, host string, port int) {
	t.Helper()
	dir := filepath.Join(dataDir, "flows", "00042")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	request := "GET /app HTTP/1.1\r\nHost: " + host + "\r\n\r\n"
	if err := os.WriteFile(filepath.Join(dir, "request"), []byte(request), 0o444); err != nil {
		t.Fatal(err)
	}
	head := "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n"
	if err := os.WriteFile(filepath.Join(dir, "response_headers"), []byte(head), 0o444); err != nil {
		t.Fatal(err)
	}
	status := 200
	rec := flowstore.Record{ID: "00042", Method: "GET", Scheme: "http", Host: host, Port: port, Path: "/app", StatusCode: &status}
	line, err := rec.MarshalLine()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "flows", "flows.jsonl"), line, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeWordlist(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "list.txt")
	if err := os.WriteFile(path, []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func srvHostPort(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return u.Hostname(), port
}
