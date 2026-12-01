package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"odda-fas/internal/fas"
	"odda-fas/internal/store"
)

func TestGuessToolEndToEnd(t *testing.T) {
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	dataDir := filepath.Join(root, ".odda")
	fasDir := filepath.Join(dataDir, "fas")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("debug") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	defer srv.Close()
	host, port := srvHostPort(t, srv.URL)

	writeFlowFixture(t, dataDir, host, port)

	wordlist := filepath.Join(root, "custom.txt")
	if err := os.WriteFile(wordlist, []byte("debug\nalpha\nbravo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.New(fasDir)
	if err != nil {
		t.Fatal(err)
	}
	server := newServer(fas.New(dataDir, st))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(ctx, serverTransport) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "guess",
		Arguments: map[string]any{
			"flow_id":   "00042",
			"where":     "url",
			"wordlists": []string{wordlist},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) == 0 {
		t.Fatalf("no content in result: %+v", res)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content[0] = %T", res.Content[0])
	}
	var payload struct {
		RunID        string `json:"run_id"`
		RequestsSent int    `json:"requests_sent"`
		Discovered   []struct {
			Name string `json:"name"`
		} `json:"discovered"`
	}
	if err := json.Unmarshal([]byte(text.Text), &payload); err != nil {
		t.Fatalf("result text not JSON: %q", text.Text)
	}
	if payload.RunID == "" {
		t.Fatalf("no run id in %q", text.Text)
	}
	if len(payload.Discovered) != 1 || payload.Discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", payload.Discovered)
	}

	manifest, err := os.ReadFile(filepath.Join(fasDir, "runs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), payload.RunID) {
		t.Fatalf("run id missing from runs.jsonl: %q", manifest)
	}
}

func TestGuessToolRejectsBadWhere(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, ".odda")
	writeFlowFixture(t, dataDir, "unused.example.com", 80)

	st, err := store.New(filepath.Join(dataDir, "fas"))
	if err != nil {
		t.Fatal(err)
	}
	server := newServer(fas.New(dataDir, st))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(ctx, serverTransport) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "guess",
		Arguments: map[string]any{"flow_id": "00042", "where": "headers!"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("expected tool error result for invalid where, got %+v", res)
	}
}

func TestParseGuessArgs(t *testing.T) {
	in, err := parseGuessArgs([]string{
		"-flow", "00042", "-where", "url", "-max-candidates", "5",
		"-delay-ms", "10", "-proxy", "http://127.0.0.1:8080", "-insecure",
		"-wordlists", "a.txt,b.txt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if in.FlowID != "00042" || in.Where != "url" || in.MaxCandidates != 5 ||
		in.DelayMs != 10 || in.ProxyURL != "http://127.0.0.1:8080" || !in.Insecure {
		t.Fatalf("input = %+v", in)
	}
	if len(in.Wordlists) != 2 || in.Wordlists[0] != "a.txt" || in.Wordlists[1] != "b.txt" {
		t.Fatalf("wordlists = %v", in.Wordlists)
	}
}

func TestParseGuessArgsRequiresFlowAndWhere(t *testing.T) {
	if _, err := parseGuessArgs([]string{"-where", "url"}); err == nil {
		t.Fatal("expected error for missing -flow")
	}
	if _, err := parseGuessArgs([]string{"-flow", "00042", "-where", "nope"}); err == nil {
		t.Fatal("expected error for invalid -where")
	}
}

func writeFlowFixture(t *testing.T, dataDir, host string, port int) {
	t.Helper()
	flowsDir := filepath.Join(dataDir, "flows")
	if err := os.MkdirAll(filepath.Join(flowsDir, "00042"), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"id":"00042","method":"GET","scheme":"http","host":"` + host + `","port":` +
		strconv.Itoa(port) + `,"path":"/app","browser_id":null,"status_code":200,` +
		`"body_file":null,"body_sha256":null,"error":null}`
	fh, err := os.OpenFile(filepath.Join(flowsDir, "flows.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
	fh.Close()
	request := "GET /app HTTP/1.1\r\nHost: " + host + "\r\n\r\n"
	if err := os.WriteFile(filepath.Join(flowsDir, "00042", "request"), []byte(request), 0o444); err != nil {
		t.Fatal(err)
	}
	headers := "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n"
	if err := os.WriteFile(filepath.Join(flowsDir, "00042", "response_headers"), []byte(headers), 0o444); err != nil {
		t.Fatal(err)
	}
}

func srvHostPort(t *testing.T, raw string) (string, int) {
	t.Helper()
	u, err := http.NewRequest("GET", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	port := 80
	if p := u.URL.Port(); p != "" {
		port, err = strconv.Atoi(p)
		if err != nil {
			t.Fatal(err)
		}
	}
	return u.URL.Hostname(), port
}
