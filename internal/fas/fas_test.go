package fas

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/flowstore"
	"github.com/ounissi-zakaria/odda/internal/request"
)

type flowSpec struct {
	id         string
	method     string
	scheme     string
	host       string
	port       int
	path       string
	status     int
	request    string
	head       string
	body       string
	bodySHA    string
	noBodyFile bool
	err        string
	ws         bool
}

func writeFlow(t *testing.T, dataDir string, fs flowSpec) flowstore.Record {
	t.Helper()
	dir := filepath.Join(dataDir, flowstore.FlowsDirName, fs.id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "request"), []byte(fs.request), 0o444); err != nil {
		t.Fatal(err)
	}
	if fs.head != "" {
		if err := os.WriteFile(filepath.Join(dir, "response_headers"), []byte(fs.head), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if fs.body != "" && !fs.noBodyFile {
		name := "response_body" + flowstore.MimeToExt(contentTypeFrom([]byte(fs.head)))
		if err := os.WriteFile(filepath.Join(dir, name), []byte(fs.body), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	status := fs.status
	rec := flowstore.Record{ID: fs.id, Method: fs.method, Scheme: fs.scheme, Host: fs.host, Port: fs.port, Path: fs.path, StatusCode: &status, WS: fs.ws}
	if fs.err != "" {
		rec.Error = &fs.err
		rec.StatusCode = nil
	} else if fs.body != "" || fs.bodySHA != "" {
		name := "response_body" + flowstore.MimeToExt(contentTypeFrom([]byte(fs.head)))
		file := flowstore.FlowsDirName + "/" + fs.id + "/" + name
		rec.BodyFile = &file
		if fs.bodySHA != "" {
			rec.BodySHA256 = &fs.bodySHA
		}
	}
	line, err := rec.MarshalLine()
	if err != nil {
		t.Fatal(err)
	}
	fh, err := os.OpenFile(filepath.Join(dataDir, flowstore.FlowsDirName, flowstore.IndexName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.Write(line); err != nil {
		t.Fatal(err)
	}
	return rec
}

func newFAS(t *testing.T, dataDir string) *FAS {
	t.Helper()
	f, err := New(dataDir, request.NewReplayClient)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func hostPort(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	target := serverTarget(t, srv)
	return target.Host, target.Port
}

func readJSON(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("bad line in %s: %v", path, err)
		}
		out = append(out, obj)
	}
	return out
}

func waitStore(t *testing.T, f *FAS, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

const (
	htmlHead    = "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nX-Frame-Options: DENY\r\n\r\n"
	plainHead   = "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n"
	jsonHead    = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n"
	goodBody    = `<html><a href="/x?pageSize=2">PaymentStatus</a></html>`
	goodBodySHA = "sha-good"
)

func TestObserveHarvestsWordsCandidatesAndLinks(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), ".odda")
	f := newFAS(t, dataDir)
	if _, err := os.Stat(filepath.Join(dataDir, "fas")); !os.IsNotExist(err) {
		t.Fatalf("New must not create the fas dir: %v", err)
	}
	rec := writeFlow(t, dataDir, flowSpec{id: "00002", method: "GET", scheme: "http", host: "b.example.com", port: 80, path: "/list?sort=asc", status: 200,
		request: "GET /list?sort=asc HTTP/1.1\r\nHost: b.example.com\r\n\r\n", head: htmlHead, body: goodBody, bodySHA: goodBodySHA})
	f.Observe(rec)
	waitStore(t, f, "flow 00002 harvested", func() bool {
		snap := f.st.snapshot("b.example.com")
		return contains(snap.cands, "pageSize") && contains(snap.words, "PaymentStatus") && contains(snap.words, "X-Frame-Options")
	})
	fasDir := filepath.Join(dataDir, "fas")
	if got := readJSON(t, filepath.Join(fasDir, "candidates.jsonl")); len(got) != 2 || got[0]["value"] != "sort" || got[0]["first_seen_flow"] != "00002" || got[0]["host"] != "b.example.com" || got[1]["value"] != "pageSize" {
		t.Fatalf("candidates.jsonl = %v", got)
	}
	if got := readJSON(t, filepath.Join(fasDir, "links.jsonl")); len(got) != 1 || got[0]["value"] != "/x?pageSize=2" {
		t.Fatalf("links.jsonl = %v", got)
	}
	snap := f.st.snapshot("b.example.com")
	for _, noise := range []string{"HTTP", "200", "OK", "DENY", "text"} {
		if contains(snap.words, noise) {
			t.Fatalf("words.jsonl must not harvest status/header value %q: %v", noise, snap.words)
		}
	}
	for _, name := range []string{"words.jsonl", "candidates.jsonl", "links.jsonl"} {
		if _, err := os.Stat(filepath.Join(fasDir, name)); err != nil {
			t.Fatalf("%s not written: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(fasDir, "secrets.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("secrets.jsonl must not exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fasDir, ".lock")); !os.IsNotExist(err) {
		t.Fatalf(".lock must not exist: %v", err)
	}
}

func TestObserveRecordsJSONKeysPerResponseWithFlags(t *testing.T) {
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	f.Observe(writeFlow(t, dataDir, flowSpec{id: "00010", method: "GET", scheme: "http", host: "api.example.com", port: 443, path: "/cfg", status: 200,
		request: "GET /cfg HTTP/1.1\r\nHost: api.example.com\r\n\r\n", head: jsonHead, body: `{"debug": false, "nested": {"limit": 10}}`, bodySHA: "sha-a"}))
	f.Observe(writeFlow(t, dataDir, flowSpec{id: "00011", method: "GET", scheme: "http", host: "api.example.com", port: 443, path: "/other", status: 200,
		request: "GET /other HTTP/1.1\r\nHost: api.example.com\r\n\r\n", head: "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\n", body: `{"page": 1}`, bodySHA: "sha-b"}))
	waitStore(t, f, "both flows harvested", func() bool {
		return len(f.st.snapshot("api.example.com").json) == 2
	})
	snap := f.st.snapshot("api.example.com")
	if !contains(snap.cands, "debug") || snap.flags["debug"] != "false" || len(snap.json) != 2 || keyNames(snap.json[1])[0] != "page" || snap.json[1][0].flag != "1" {
		t.Fatalf("snapshot = cands %v flags %v json %+v", snap.cands, snap.flags, snap.json)
	}
	lines := readJSON(t, filepath.Join(dataDir, "fas", "candidates.jsonl"))
	if len(lines) != 4 || lines[0]["flag"] != "false" || lines[3]["flag"] != "1" {
		t.Fatalf("candidates.jsonl = %v", lines)
	}
}

func TestObserveSkipsErrorAndWSFlows(t *testing.T) {
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	writeFlow(t, dataDir, flowSpec{id: "00002", method: "GET", scheme: "http", host: "err.example.com", port: 80, path: "/e", request: "GET /e HTTP/1.1\r\nHost: err.example.com\r\n\r\n", err: "upstream failed"})
	writeFlow(t, dataDir, flowSpec{id: "00003", method: "GET", scheme: "http", host: "ws.example.com", port: 80, path: "/w", status: 101, request: "GET /w HTTP/1.1\r\nHost: ws.example.com\r\n\r\n", head: "HTTP/1.1 101 Switching Protocols\r\n\r\n", ws: true})
	rec := writeFlow(t, dataDir, flowSpec{id: "00004", method: "GET", scheme: "http", host: "b.example.com", port: 80, path: "/list?sort=asc", status: 200,
		request: goodRequest, head: htmlHead, body: goodBody, bodySHA: goodBodySHA})
	f.Observe(flowstore.Record{ID: "00002", Host: "err.example.com", Error: new("upstream failed")})
	f.Observe(flowstore.Record{ID: "00003", Host: "ws.example.com", WS: true})
	f.Observe(rec)
	waitStore(t, f, "good flow harvested", func() bool { return len(f.st.snapshot("b.example.com").cands) > 0 })
	if snap := f.st.snapshot("err.example.com"); len(snap.cands) != 0 || len(snap.words) != 0 {
		t.Fatalf("error flow was ingested: %+v", snap)
	}
	if snap := f.st.snapshot("ws.example.com"); len(snap.cands) != 0 || len(snap.words) != 0 {
		t.Fatalf("ws flow was ingested: %+v", snap)
	}
}

const goodRequest = "GET /list?sort=asc HTTP/1.1\r\nHost: b.example.com\r\n\r\n"

func TestObserveSkipsBinaryBodies(t *testing.T) {
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	rec := writeFlow(t, dataDir, flowSpec{id: "00009", method: "GET", scheme: "http", host: "bin.example.com", port: 80, path: "/bin?mode=fast", status: 200,
		request: "GET /bin?mode=fast HTTP/1.1\r\nHost: bin.example.com\r\n\r\n", head: "HTTP/1.1 200 OK\r\nContent-Type: image/png\r\n\r\n", body: "\x89PNG\r\n\x1a\nAKIAIOSFODNN7EXAMPLE BinOnlyWord https://cdn.example.com/x.png", bodySHA: "sha-bin"})
	f.Observe(rec)
	waitStore(t, f, "request-side candidates ingested", func() bool { return contains(f.st.snapshot("bin.example.com").cands, "mode") })
	snap := f.st.snapshot("bin.example.com")
	if contains(snap.words, "BinOnlyWord") || contains(snap.words, "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("binary body harvested: %+v", snap)
	}
	if lines := readJSON(t, filepath.Join(dataDir, "fas", "links.jsonl")); len(lines) != 0 {
		t.Fatalf("links harvested from a binary body: %v", lines)
	}
}

func TestObserveSkipsMislabelledBinaryBodies(t *testing.T) {
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	crx := "Cr24\x03\x00\x00\x00fakeCrxWord https://cdn.example.com/crx.bin"
	recHTML := writeFlow(t, dataDir, flowSpec{id: "00010", method: "GET", scheme: "http", host: "crx.example.com", port: 80, path: "/dl?target=embed", status: 200,
		request: "GET /dl?target=embed HTTP/1.1\r\nHost: crx.example.com\r\n\r\n", head: "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=UTF-8\r\n\r\n", body: crx, bodySHA: "sha-crx"})
	recNoCT := writeFlow(t, dataDir, flowSpec{id: "00011", method: "GET", scheme: "http", host: "noct.example.com", port: 80, path: "/raw?fmt=bin", status: 200,
		request: "GET /raw?fmt=bin HTTP/1.1\r\nHost: noct.example.com\r\n\r\n", head: "HTTP/1.1 200 OK\r\n\r\n", body: "PK\x03\x04\x00\x00NoCTWord", bodySHA: "sha-noct"})
	f.Observe(recHTML)
	f.Observe(recNoCT)
	f.drainPending()
	if snap := f.st.snapshot("crx.example.com"); !contains(snap.cands, "target") || contains(snap.words, "fakeCrxWord") {
		t.Fatalf("mislabelled text/html binary harvested: %+v", snap)
	}
	if snap := f.st.snapshot("noct.example.com"); !contains(snap.cands, "fmt") || contains(snap.words, "NoCTWord") {
		t.Fatalf("missing-Content-Type binary harvested: %+v", snap)
	}
	if lines := readJSON(t, filepath.Join(dataDir, "fas", "links.jsonl")); len(lines) != 0 {
		t.Fatalf("links harvested from mislabelled binary body: %v", lines)
	}
}

func TestObserveSkipsRepeatBodiesPerHost(t *testing.T) {
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	f.Observe(writeFlow(t, dataDir, flowSpec{id: "00002", method: "GET", scheme: "http", host: "b.example.com", port: 80, path: "/list?sort=asc", status: 200, request: goodRequest, head: htmlHead, body: goodBody, bodySHA: goodBodySHA}))
	f.Observe(writeFlow(t, dataDir, flowSpec{id: "00003", method: "GET", scheme: "http", host: "b.example.com", port: 80, path: "/rep?fresh=1", status: 200, request: "GET /rep?fresh=1 HTTP/1.1\r\nHost: b.example.com\r\n\r\n", head: htmlHead, body: goodBody, bodySHA: goodBodySHA}))
	f.Observe(writeFlow(t, dataDir, flowSpec{id: "00004", method: "GET", scheme: "http", host: "c.example.com", port: 80, path: "/list?sort=asc", status: 200, request: goodRequest, head: htmlHead, body: goodBody, bodySHA: goodBodySHA}))
	f.Observe(writeFlow(t, dataDir, flowSpec{id: "00005", method: "GET", scheme: "http", host: "d.example.com", port: 80, path: "/list?sort=asc", status: 200, request: goodRequest, head: htmlHead, body: goodBody}))
	f.drainPending()
	if got := f.BodySkips(); got != 1 {
		t.Fatalf("body skips = %d, want 1 (flow 00003 only)", got)
	}
	for host, want := range map[string][]string{"b.example.com": {"fresh", "pageSize", "sort"}, "c.example.com": {"sort", "pageSize"}, "d.example.com": {"sort", "pageSize"}} {
		snap := f.st.snapshot(host)
		for _, name := range want {
			if !contains(snap.cands, name) {
				t.Fatalf("%s candidates = %v, missing %q", host, snap.cands, name)
			}
		}
	}
	if lines := readJSON(t, filepath.Join(dataDir, "fas", "words.jsonl")); countValues(lines, "PaymentStatus", "b.example.com") != 1 {
		t.Fatalf("words.jsonl re-appended a value: %v", lines)
	}
}

func TestObserveMissingBodyFileDoesNotPoisonSeenSet(t *testing.T) {
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	spec := flowSpec{id: "00002", method: "GET", scheme: "http", host: "e.example.com", port: 80, path: "/list?sort=asc", status: 200, request: goodRequest, head: htmlHead, body: goodBody, bodySHA: "sha-e"}
	spec.noBodyFile = true
	f.Observe(writeFlow(t, dataDir, spec))
	spec.id, spec.noBodyFile = "00003", false
	f.Observe(writeFlow(t, dataDir, spec))
	f.drainPending()
	if got := f.BodySkips(); got != 0 {
		t.Fatalf("body skips = %d, want 0", got)
	}
	if snap := f.st.snapshot("e.example.com"); !contains(snap.cands, "pageSize") || !contains(snap.words, "PaymentStatus") {
		t.Fatalf("real body not harvested: %+v", snap)
	}
}

func TestObserveIsConcurrencySafeAndGuessDrainsPendingRecords(t *testing.T) {
	srv := reactingServer(t, "tracked")
	host, port := hostPort(t, srv)
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := writeFlow(t, dataDir, flowSpec{id: fmt.Sprintf("00%03d", 100+i), method: "GET", scheme: "http", host: host, port: port, path: fmt.Sprintf("/other%d?tracked=1", i), status: 200,
				request: fmt.Sprintf("GET /other%d?tracked=1 HTTP/1.1\r\nHost: %s\r\n\r\n", i, host), head: htmlHead, body: goodBody, bodySHA: goodBodySHA})
			f.Observe(rec)
		}(i)
	}
	wg.Wait()
	writeFlow(t, dataDir, flowSpec{id: "00042", method: "GET", scheme: "http", host: host, port: port, path: "/app", status: 200, request: "GET /app HTTP/1.1\r\nHost: " + host + "\r\n\r\n", head: plainHead})
	res, err := f.Guess(context.Background(), GuessInput{FlowID: "00042", Where: "url"})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeResult(t, res)
	if len(r.Discovered) != 1 || r.Discovered[0].Name != "tracked" {
		t.Fatalf("Guess must drain pending observations before building the pool: %+v", r.Discovered)
	}
	if len(f.st.snapshot(host).json) != 0 {
		t.Fatalf("unexpected json groups")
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
	host, port := hostPort(t, srv)
	writeFlow(t, dataDir, flowSpec{id: "00042", method: "GET", scheme: "http", host: host, port: port, path: "/app", status: 200, request: "GET /app HTTP/1.1\r\nHost: " + host + "\r\n\r\n", head: plainHead})
	f := newFAS(t, dataDir)

	res, err := f.Guess(context.Background(), GuessInput{FlowID: "00042", Where: "url", Wordlists: []string{wordlist}, DelayMs: 1, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeResult(t, res)
	if len(r.Discovered) != 1 || r.Discovered[0].Name != "debug" || r.RunID == "" {
		t.Fatalf("result = %+v", res)
	}
	if r.Sent < 3 || r.Notes != nil || r.Cancelled {
		t.Fatalf("result = %+v", res)
	}
	encoded, _ := json.Marshal(res)
	var payload map[string]any
	_ = json.Unmarshal(encoded, &payload)
	for _, key := range []string{"run_id", "requests_sent", "discovered", "notes", "cancelled"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("result JSON missing %q: %s", key, encoded)
		}
	}

	runs := readJSON(t, filepath.Join(fasDir, "runs.jsonl"))
	if len(runs) != 2 {
		t.Fatalf("runs.jsonl lines = %d", len(runs))
	}
	running, manifest := runs[0], runs[1]
	if running["run_id"] != r.RunID || running["status"] != "running" || running["candidates_count"].(float64) < float64(3+len(params())) {
		t.Fatalf("running line = %v", running)
	}
	if manifest["run_id"] != r.RunID || manifest["flow_id"] != "00042" || manifest["host"] != host || manifest["where"] != "url" || manifest["status"] != "ok" {
		t.Fatalf("manifest identity = %v", manifest)
	}
	if manifest["requests_sent"].(float64) < 3 || manifest["requests_sent"] != float64(r.Sent) || manifest["candidates_count"] != running["candidates_count"] {
		t.Fatalf("manifest counts = %v", manifest)
	}
	if manifest["insecure"] != true || manifest["delay_ms"] != float64(1) || manifest["max_candidates"] != float64(0) {
		t.Fatalf("manifest settings = %v", manifest)
	}
	if _, hasProxy := manifest["proxy"]; hasProxy {
		t.Fatalf("manifest must not record proxy: %v", manifest)
	}
	for _, key := range []string{"insecure", "delay_ms", "max_candidates", "wordlists", "duration_ms", "ts"} {
		if _, ok := manifest[key]; !ok {
			t.Fatalf("manifest missing run setting %q: %v", key, manifest)
		}
	}
	if wl, ok := manifest["wordlists"].([]any); !ok || len(wl) != 1 || wl[0] != wordlist {
		t.Fatalf("manifest wordlists = %v", manifest["wordlists"])
	}
	discovered, ok := manifest["discovered"].([]any)
	if !ok || len(discovered) != 1 {
		t.Fatalf("manifest discovered = %v", manifest["discovered"])
	}
	first := discovered[0].(map[string]any)
	ev, ok := first["evidence"].(map[string]any)
	if !ok || ev["request_line"] == nil || ev["body_excerpt"] != "SPECIAL" || first["name"] != "debug" || first["status"] != float64(200) {
		t.Fatalf("discovery evidence missing: %v", first)
	}
	if manifest["notes"] != nil {
		t.Fatalf("manifest notes = %v", manifest["notes"])
	}

	progressBytes, err := os.ReadFile(filepath.Join(fasDir, "progress.json"))
	if err != nil {
		t.Fatal(err)
	}
	var progress map[string]any
	if err := json.Unmarshal(progressBytes, &progress); err != nil {
		t.Fatal(err)
	}
	if progress["run_id"] != r.RunID || progress["status"] != "ok" || progress["sent"].(float64) != float64(r.Sent) {
		t.Fatalf("progress = %v", progress)
	}
}

func TestGuessHeadersPoolIncludesWafNames(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, ".odda")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("nslookup") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	t.Cleanup(srv.Close)
	host, port := hostPort(t, srv)
	writeFlow(t, dataDir, flowSpec{id: "00042", method: "GET", scheme: "http", host: host, port: port, path: "/app", status: 200, request: "GET /app HTTP/1.1\r\nHost: " + host + "\r\n\r\n", head: plainHead})
	f := newFAS(t, dataDir)
	res, err := f.Guess(context.Background(), GuessInput{FlowID: "00042", Where: "headers"})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeResult(t, res)
	if len(r.Discovered) != 1 || r.Discovered[0].Name != "nslookup" || r.Discovered[0].Where != "headers" {
		t.Fatalf("bundled waf names must reach the headers pool: %+v", r.Discovered)
	}
}

func TestGuessRunUnknownFlowID(t *testing.T) {
	f := newFAS(t, t.TempDir())
	_, err := f.Guess(context.Background(), GuessInput{FlowID: "99999", Where: "url"})
	if err == nil || err.Error() != "no flow 99999 in flows.jsonl" {
		t.Fatalf("err = %v", err)
	}
}

func TestGuessRejectsErrorFlowsAndBadWhere(t *testing.T) {
	dataDir := t.TempDir()
	writeFlow(t, dataDir, flowSpec{id: "00007", method: "GET", scheme: "http", host: "x.example.com", port: 80, path: "/", request: "GET / HTTP/1.1\r\nHost: x.example.com\r\n\r\n", err: "boom"})
	writeFlow(t, dataDir, flowSpec{id: "00008", method: "GET", scheme: "http", host: "x.example.com", port: 80, path: "/", status: 200, request: "GET / HTTP/1.1\r\nHost: x.example.com\r\n\r\n", head: plainHead})
	f := newFAS(t, dataDir)
	if _, err := f.Guess(context.Background(), GuessInput{FlowID: "00007", Where: "url"}); err == nil || err.Error() != "flow 00007 recorded a network error, nothing to guess against" {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.Guess(context.Background(), GuessInput{FlowID: "00008", Where: "headers!"}); err == nil || err.Error() != `where must be one of url|body|cookies|headers, got "headers!"` {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.Guess(context.Background(), GuessInput{FlowID: "00008", Where: "url", Wordlists: []string{filepath.Join(t.TempDir(), "missing.txt")}}); err == nil || !strings.HasPrefix(err.Error(), "wordlist ") {
		t.Fatalf("err = %v", err)
	}
	if runs := readJSON(t, filepath.Join(dataDir, "fas", "runs.jsonl")); len(runs) != 0 {
		t.Fatalf("rejected guesses must not record runs: %v", runs)
	}
}

func TestGuessUnreachableTargetRecordsErrorRun(t *testing.T) {
	dataDir := t.TempDir()
	writeFlow(t, dataDir, flowSpec{id: "00042", method: "GET", scheme: "http", host: "127.0.0.1", port: 1, path: "/", status: 200, request: "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n", head: plainHead})
	f := newFAS(t, dataDir)
	res, err := f.Guess(context.Background(), GuessInput{FlowID: "00042", Where: "url", MaxCandidates: 1})
	if err == nil || err.Error() != "target http://127.0.0.1:1/ did not return two baseline responses" {
		t.Fatalf("err = %v", err)
	}
	r := decodeResult(t, res)
	if r.RunID == "" || r.Sent != 4 {
		t.Fatalf("result = %+v", res)
	}
	runs := readJSON(t, filepath.Join(dataDir, "fas", "runs.jsonl"))
	if len(runs) != 2 || runs[0]["status"] != "running" || runs[1]["status"] != "error" || runs[1]["error"] != err.Error() || runs[1]["run_id"] != r.RunID {
		t.Fatalf("runs.jsonl = %v", runs)
	}
}

func TestGuessWordsFromTheTargetResponseEnterThePool(t *testing.T) {
	dataDir := t.TempDir()
	srv := reactingServer(t, "zanzibar")
	host, port := hostPort(t, srv)
	writeFlow(t, dataDir, flowSpec{id: "00042", method: "GET", scheme: "http", host: host, port: port, path: "/app", status: 200,
		request: "GET /app HTTP/1.1\r\nHost: " + host + "\r\n\r\n", head: htmlHead, body: `<html><body>welcome to zanzibar tours</body></html>`})
	f := newFAS(t, dataDir)
	res, err := f.Guess(context.Background(), GuessInput{FlowID: "00042", Where: "url", MaxCandidates: 25})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeResult(t, res)
	if len(r.Discovered) != 1 || r.Discovered[0].Name != "zanzibar" {
		t.Fatalf("words harvested from the target response must reach the pool ahead of the basic list: %+v", r.Discovered)
	}
}

func TestGuessFlagValuedKeyProbedFirstWithInvertedValue(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Query().Get("debug"))
		mu.Unlock()
		if r.URL.Query().Get("debug") == "true" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	t.Cleanup(srv.Close)
	host, port := hostPort(t, srv)
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	rec := writeFlow(t, dataDir, flowSpec{id: "00042", method: "GET", scheme: "http", host: host, port: port, path: "/cfg", status: 200,
		request: "GET /cfg HTTP/1.1\r\nHost: " + host + "\r\n\r\n", head: jsonHead, body: `{"debug": false, "items": []}`, bodySHA: "sha-flag"})
	f.Observe(rec)
	res, err := f.Guess(context.Background(), GuessInput{FlowID: "00042", Where: "url", MaxCandidates: 1})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeResult(t, res)
	if len(r.Discovered) != 1 || r.Discovered[0].Name != "debug" || !strings.HasSuffix(r.Discovered[0].Evidence.RequestLine, "&debug=true") {
		t.Fatalf("discovered = %+v", r.Discovered)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != int(r.Sent) {
		t.Fatalf("server saw %d requests, result says %d", len(seen), r.Sent)
	}
	firstTrue := -1
	for i, v := range seen {
		if v == "true" {
			firstTrue = i
			break
		}
	}
	if firstTrue < 2 {
		t.Fatalf("baselines must be bare before probing the inverted flag: %q", seen)
	}
	for _, v := range seen {
		if v != "" && v != "true" {
			t.Fatalf("debug was probed with %q, want only the inverted flag true", v)
		}
	}
	if lines := readJSON(t, filepath.Join(dataDir, "fas", "candidates.jsonl")); len(lines) != 2 || lines[0]["value"] != "debug" || lines[0]["flag"] != "false" {
		t.Fatalf("candidates.jsonl = %v", lines)
	}
}

func TestGuessMethodFlipHarvestsKeysFromTheGetResponse(t *testing.T) {
	var mu sync.Mutex
	var methods, bodies, contentTypes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := ""
		if r.Body != nil {
			buf := make([]byte, 64)
			n, _ := r.Body.Read(buf)
			body = string(buf[:n])
		}
		mu.Lock()
		methods = append(methods, r.Method)
		bodies = append(bodies, body)
		contentTypes = append(contentTypes, r.Header.Get("Content-Type"))
		mu.Unlock()
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<form><input name="flipped"></form>`))
			return
		}
		if r.URL.Query().Get("flipped") != "" {
			_, _ = w.Write([]byte("SPECIAL"))
			return
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	t.Cleanup(srv.Close)
	host, port := hostPort(t, srv)
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	writeFlow(t, dataDir, flowSpec{id: "00042", method: "POST", scheme: "http", host: host, port: port, path: "/api", status: 200,
		request: "POST /api HTTP/1.1\r\nHost: " + host + "\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 3\r\n\r\na=1", head: plainHead, body: "PLAIN"})
	res, err := f.Guess(context.Background(), GuessInput{FlowID: "00042", Where: "url"})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeResult(t, res)
	if len(r.Discovered) != 1 || r.Discovered[0].Name != "flipped" {
		t.Fatalf("method-flip keys must enter the pool: %+v", r.Discovered)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(methods) != int(r.Sent) || methods[0] != "GET" {
		t.Fatalf("methods = %v, requests_sent = %d", methods, r.Sent)
	}
	for i := 1; i < len(methods); i++ {
		if methods[i] != "POST" || bodies[i] != "a=1" || contentTypes[i] != "application/x-www-form-urlencoded" {
			t.Fatalf("replay %d = %s %q %q", i, methods[i], bodies[i], contentTypes[i])
		}
	}
	if bodies[0] != "" || contentTypes[0] != "" {
		t.Fatalf("flip request body/content-type = %q %q", bodies[0], contentTypes[0])
	}
}

func TestGuessDoesNotReportTheRequestsOwnParams(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := "CANON ID=" + r.URL.Query().Get("id")
		if r.URL.Query().Get("debug") != "" {
			body += " PROCESSED"
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	host, port := hostPort(t, srv)
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	writeFlow(t, dataDir, flowSpec{id: "00042", method: "GET", scheme: "http", host: host, port: port, path: "/app?id=5", status: 200,
		request: "GET /app?id=5 HTTP/1.1\r\nHost: " + host + "\r\n\r\n", head: htmlHead, body: `<html>ID is the record id; debug is hidden</html>`})
	res, err := f.Guess(context.Background(), GuessInput{FlowID: "00042", Where: "url"})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeResult(t, res)
	var names []string
	for _, d := range r.Discovered {
		names = append(names, d.Name)
	}
	if !contains(names, "debug") || contains(names, "id") {
		t.Fatalf("discovered = %v: the request's own id must be blacklisted while debug is found", names)
	}
}

func TestGuessCancelledRunLandsCancelledManifest(t *testing.T) {
	var hits atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 4 {
			cancel()
		}
		_, _ = w.Write([]byte("PLAIN"))
	}))
	t.Cleanup(srv.Close)
	host, port := hostPort(t, srv)
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	writeFlow(t, dataDir, flowSpec{id: "00042", method: "GET", scheme: "http", host: host, port: port, path: "/app", status: 200, request: "GET /app HTTP/1.1\r\nHost: " + host + "\r\n\r\n", head: plainHead})
	res, err := f.Guess(ctx, GuessInput{FlowID: "00042", Where: "url"})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeResult(t, res)
	if !r.Cancelled || r.Sent > 6 || len(r.Discovered) != 0 {
		t.Fatalf("result = %+v", res)
	}
	runs := readJSON(t, filepath.Join(dataDir, "fas", "runs.jsonl"))
	if len(runs) != 2 || runs[1]["status"] != "cancelled" {
		t.Fatalf("runs.jsonl = %v", runs)
	}
	notes, _ := runs[1]["notes"].([]any)
	if len(notes) != 1 || !strings.HasPrefix(notes[0].(string), "cancelled after ") {
		t.Fatalf("notes = %v", notes)
	}
	if progress := readJSON(t, filepath.Join(dataDir, "fas", "progress.json")); len(progress) != 1 || progress[0]["status"] != "cancelled" {
		t.Fatalf("progress.json = %v", progress)
	}
}

func TestGuessReloadKeepsHarvestedCorpus(t *testing.T) {
	dataDir := t.TempDir()
	f := newFAS(t, dataDir)
	f.Observe(writeFlow(t, dataDir, flowSpec{id: "00002", method: "GET", scheme: "http", host: "b.example.com", port: 80, path: "/list?sort=asc", status: 200, request: goodRequest, head: htmlHead, body: goodBody, bodySHA: goodBodySHA}))
	f.drainPending()
	f.Close()
	again := newFAS(t, dataDir)
	snap := again.st.snapshot("b.example.com")
	if !contains(snap.cands, "pageSize") || !contains(snap.words, "PaymentStatus") {
		t.Fatalf("corpus lost on reload: %+v", snap)
	}
	again.Observe(writeFlow(t, dataDir, flowSpec{id: "00003", method: "GET", scheme: "http", host: "b.example.com", port: 80, path: "/rep?fresh=1", status: 200, request: "GET /rep?fresh=1 HTTP/1.1\r\nHost: b.example.com\r\n\r\n", head: htmlHead, body: goodBody, bodySHA: goodBodySHA}))
	again.drainPending()
	if lines := readJSON(t, filepath.Join(dataDir, "fas", "candidates.jsonl")); len(lines) != 3 {
		t.Fatalf("candidates.jsonl = %v", lines)
	}
}

type guessEvidence struct {
	RequestLine string `json:"request_line"`
	BodyExcerpt string `json:"body_excerpt"`
}

type guessDiscovery struct {
	Name     string        `json:"name"`
	Where    string        `json:"where"`
	Status   int           `json:"status"`
	Evidence guessEvidence `json:"evidence"`
}

type guessResult struct {
	RunID      string           `json:"run_id"`
	Sent       int              `json:"requests_sent"`
	Discovered []guessDiscovery `json:"discovered"`
	Notes      []string         `json:"notes"`
	Cancelled  bool             `json:"cancelled"`
}

func decodeResult(t *testing.T, res map[string]any) guessResult {
	t.Helper()
	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var out guessResult
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatalf("result not JSON-shaped: %v: %s", err, encoded)
	}
	return out
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

func countValues(lines []map[string]any, value, host string) int {
	n := 0
	for _, l := range lines {
		if l["value"] == value && l["host"] == host {
			n++
		}
	}
	return n
}
