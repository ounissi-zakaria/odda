package fas_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"odda-fas/internal/fas"
	"odda-fas/internal/store"
)

func fixtureFlow(t *testing.T, dataDir, host string, port int) {
	t.Helper()
	flowsDir := filepath.Join(dataDir, "flows")
	if err := os.MkdirAll(filepath.Join(flowsDir, "00042"), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"id":"00042","method":"GET","scheme":"http","host":"` + host + `","port":` +
		strconv.Itoa(port) + `,"path":"/app","browser_id":null,"status_code":200,` +
		`"body_file":null,"body_sha256":null,"error":null}`
	if err := appendLine(filepath.Join(flowsDir, "flows.jsonl"), line+"\n"); err != nil {
		t.Fatal(err)
	}
	request := "GET /app HTTP/1.1\r\nHost: " + host + "\r\n\r\n"
	if err := os.WriteFile(filepath.Join(flowsDir, "00042", "request"), []byte(request), 0o444); err != nil {
		t.Fatal(err)
	}
	headers := "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n"
	if err := os.WriteFile(filepath.Join(flowsDir, "00042", "response_headers"), []byte(headers), 0o444); err != nil {
		t.Fatal(err)
	}
}

func reactingServer(t *testing.T, param string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get(param) != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestGuessRunUsesWordlistFileAndWritesManifest(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, ".odda")
	fasDir := filepath.Join(dataDir, "fas")

	wordlist := filepath.Join(root, "custom.txt")
	if err := os.WriteFile(wordlist, []byte("debug\n\nalpha\nbravo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := reactingServer(t, "debug")
	host, port := srvHostPort(t, srv.URL)
	fixtureFlow(t, dataDir, host, port)

	st, err := store.New(fasDir)
	if err != nil {
		t.Fatal(err)
	}
	orch := fas.New(dataDir, st)

	res, runID, err := orch.Guess(context.Background(), fas.GuessInput{
		FlowID:    "00042",
		Where:     "url",
		Wordlists: []string{wordlist},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "debug" {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
	if runID == "" {
		t.Fatal("empty run id")
	}

	manifestBytes, err := os.ReadFile(filepath.Join(fasDir, "runs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	runLines := strings.Split(strings.TrimSpace(string(manifestBytes)), "\n")
	if len(runLines) != 2 {
		t.Fatalf("runs.jsonl lines = %d", len(runLines))
	}
	var running map[string]any
	if err := json.Unmarshal([]byte(runLines[0]), &running); err != nil {
		t.Fatalf("running line not valid JSON: %v", err)
	}
	if running["run_id"] != runID || running["status"] != "running" {
		t.Fatalf("running line = %v", running)
	}
	var manifest map[string]any
	if err := json.Unmarshal([]byte(runLines[len(runLines)-1]), &manifest); err != nil {
		t.Fatalf("manifest not valid JSON: %v", err)
	}
	if manifest["run_id"] != runID || manifest["flow_id"] != "00042" || manifest["host"] != host {
		t.Fatalf("manifest identity = %v", manifest)
	}
	if manifest["where"] != "url" || manifest["status"] != "ok" {
		t.Fatalf("manifest where/status = %v %v", manifest["where"], manifest["status"])
	}
	if manifest["requests_sent"].(float64) < 3 {
		t.Fatalf("manifest requests_sent = %v", manifest["requests_sent"])
	}
	for _, key := range []string{"insecure", "proxy", "delay_ms", "max_candidates"} {
		if _, ok := manifest[key]; !ok {
			t.Fatalf("manifest missing run setting %q: %v", key, manifest)
		}
	}
	if got, ok := manifest["discovered"].([]any); !ok || len(got) != 1 {
		t.Fatalf("manifest discovered = %v", manifest["discovered"])
	}
	first := manifest["discovered"].([]any)[0].(map[string]any)
	ev, ok := first["evidence"].(map[string]any)
	if !ok || ev["request_line"] == nil || ev["body_excerpt"] == nil {
		t.Fatalf("discovery evidence missing: %v", first)
	}

	progressBytes, err := os.ReadFile(filepath.Join(fasDir, "progress.json"))
	if err != nil {
		t.Fatal(err)
	}
	var progress map[string]any
	if err := json.Unmarshal(progressBytes, &progress); err != nil {
		t.Fatalf("progress not valid JSON: %v", err)
	}
	if progress["run_id"] != runID || progress["status"] != "ok" {
		t.Fatalf("progress = %v", progress)
	}
	if progress["sent"].(float64) < 3 {
		t.Fatalf("progress sent = %v", progress["sent"])
	}
}

func TestGuessHeadersPoolIncludesWafNames(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, ".odda")
	fasDir := filepath.Join(dataDir, "fas")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("nslookup") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	t.Cleanup(srv.Close)
	host, port := srvHostPort(t, srv.URL)
	fixtureFlow(t, dataDir, host, port)

	st, err := store.New(fasDir)
	if err != nil {
		t.Fatal(err)
	}
	orch := fas.New(dataDir, st)
	res, _, err := orch.Guess(context.Background(), fas.GuessInput{FlowID: "00042", Where: "headers"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "nslookup" {
		t.Fatalf("bundled waf names must reach the headers pool: %+v", res.Discovered)
	}
}

func TestGuessRunUsesStoreCandidates(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, ".odda")
	fasDir := filepath.Join(dataDir, "fas")

	srv := reactingServer(t, "tracked")
	host, port := srvHostPort(t, srv.URL)
	fixtureFlow(t, dataDir, host, port)

	st, err := store.New(fasDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendCandidate("tracked", host, "00042"); err != nil {
		t.Fatal(err)
	}
	orch := fas.New(dataDir, st)

	res, _, err := orch.Guess(context.Background(), fas.GuessInput{FlowID: "00042", Where: "url"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Discovered) != 1 || res.Discovered[0].Name != "tracked" {
		t.Fatalf("discovered = %+v", res.Discovered)
	}
}

func TestGuessRunUnknownFlowID(t *testing.T) {
	root := t.TempDir()
	st, err := store.New(filepath.Join(root, ".odda", "fas"))
	if err != nil {
		t.Fatal(err)
	}
	orch := fas.New(filepath.Join(root, ".odda"), st)
	if _, _, err := orch.Guess(context.Background(), fas.GuessInput{FlowID: "99999", Where: "url"}); err == nil {
		t.Fatal("expected error for unknown flow")
	}
}
func appendLine(path, line string) error {
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer fh.Close()
	_, err = fh.WriteString(line)
	return err
}
func srvHostPort(t *testing.T, raw string) (string, int) {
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
